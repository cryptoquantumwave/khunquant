package gateway

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// staleRun drives the real world model and data_stale trigger, with the gateway's
// config, over simulated time.
type staleRun struct {
	t       *testing.T
	clock   *perceptiontest.Clock
	store   *worldmodel.Store
	tr      triggers.Trigger
	state   []byte
	demands *perception.StaticDemands
	keys    []string
}

func newStaleRun(t *testing.T, ds ...perception.Demand) *staleRun {
	t.Helper()
	r := &staleRun{
		t:       t,
		clock:   perceptiontest.NewClock(time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)),
		demands: perception.NewStaticDemands(ds...),
	}
	var err error
	if r.store, err = worldmodel.NewStore(context.Background(), nil, r.clock); err != nil {
		t.Fatal(err)
	}
	pc := portfolioConfig(assemblyDeps{Cfg: config.DefaultConfig(), Demands: r.demands})
	r.tr, err = triggers.PortfolioFactories(pc)[triggers.KindDataStale](triggers.Spec{
		ID: "pf", Kind: triggers.KindDataStale, Mode: triggers.ModeLive, Origin: "test", Params: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// deliver applies an event and, as the registry does, evaluates the trigger only
// for the kinds it lists.
func (r *staleRun) deliver(kind events.Kind, source string, payload ...any) {
	r.t.Helper()
	d, err := r.store.Apply(context.Background(), events.Event{
		ID: "e", Kind: kind, Time: r.clock.Now(),
		Source:  events.Source{Component: "perception", Name: source},
		Payload: append(payload, map[string]any{})[0],
		Trust:   events.TrustPtr(proactive.TrustExchange),
	})
	if err != nil && kind == events.KindPerceptionSourceHealth {
		r.t.Fatal(err)
	}
	if !slices.Contains(r.tr.Kinds(), kind) {
		return
	}
	st := &triggers.State{Raw: r.state}
	cs, err := r.tr.Evaluate(context.Background(), r.store.View(), d, st)
	if err != nil {
		r.t.Fatal(err)
	}
	if st.Dirty {
		r.state = st.Raw
	}
	for _, c := range cs {
		r.keys = append(r.keys, c.DedupKey)
	}
}

// run advances minute by minute. Other events arrive every 15 minutes, and a candle
// closes every bar (0 for none).
func (r *staleRun) run(d, bar time.Duration) {
	r.t.Helper()
	for range int(d / time.Minute) {
		r.clock.Advance(time.Minute)
		now := r.clock.Now()
		if bar > 0 && now.Truncate(bar).Equal(now) {
			r.deliver(events.KindPerceptionMarketCandleClosed, "market")
		}
		if now.Truncate(15 * time.Minute).Equal(now) {
			r.deliver(events.KindPerceptionClockSession, "clock")
		}
	}
}

func candles(timeframe string) perception.Demand {
	return perception.Demand{Provider: "okx", Symbol: "BTC/USDT", Kind: perception.DemandOHLCV, Timeframe: timeframe}
}

func TestDataStale_CandlesOnlyAreHeard(t *testing.T) {
	for tf, bar := range map[string]time.Duration{"15m": 15 * time.Minute, "1d": 24 * time.Hour} {
		t.Run(tf, func(t *testing.T) {
			r := newStaleRun(t, candles(tf))
			r.run(96*time.Hour, bar)
			if len(r.keys) != 0 {
				t.Fatalf("notices: %q", r.keys)
			}
		})
	}
}

func TestDataStale_CandlesStopAndReturn(t *testing.T) {
	for tf, bar := range map[string]time.Duration{"15m": 15 * time.Minute, "1d": 24 * time.Hour} {
		t.Run(tf, func(t *testing.T) {
			r := newStaleRun(t, candles(tf))
			r.run(48*time.Hour, bar)
			r.run(3*bar-time.Minute, 0)
			if len(r.keys) != 0 {
				t.Fatalf("notices before the limit: %q", r.keys)
			}
			r.run(3*bar, 0)
			if !slices.Equal(r.keys, []string{triggers.StaleKey("market", 1)}) {
				t.Fatalf("notices = %q, want one outage", r.keys)
			}
			r.run(2*bar, bar)
			if !slices.Equal(r.keys, []string{triggers.StaleKey("market", 1), triggers.StaleClearKey("market", 1)}) {
				t.Fatalf("notices = %q, want the outage and its end", r.keys)
			}
		})
	}
}

// With nothing but candles arriving, the candle itself ends the outage.
func TestDataStale_CandleAloneEndsAnOutage(t *testing.T) {
	r := newStaleRun(t, candles("15m"))
	r.run(time.Hour, 15*time.Minute)
	r.run(2*time.Hour, 0)
	r.clock.Advance(15 * time.Minute)
	r.deliver(events.KindPerceptionMarketCandleClosed, "market")
	want := []string{triggers.StaleKey("market", 1), triggers.StaleClearKey("market", 1)}
	if !slices.Equal(r.keys, want) {
		t.Fatalf("notices = %q, want %q", r.keys, want)
	}
}

// A long bar must not hold back a failure reported after the host wakes: the
// source says it once.
func TestDataStale_FailureAfterResumeIsNotHeldForABar(t *testing.T) {
	r := newStaleRun(t, candles("1d"))
	r.deliver(events.KindPerceptionClockSession, "clock")
	r.clock.Advance(73 * time.Hour)
	r.deliver(events.KindPerceptionClockSession, "clock")
	r.clock.Advance(time.Minute)
	r.deliver(events.KindPerceptionSourceHealth, "market",
		worldmodel.HealthPayload{Source: "market", Provider: "okx", Healthy: new(bool), Reason: "error"})
	r.run(30*time.Minute, 0)
	if want := []string{triggers.StaleKey("market", 1)}; !slices.Equal(r.keys, want) {
		t.Fatalf("notices = %q, want %q", r.keys, want)
	}
}

// A shorter demand added to a slow one counts silence from then, not from the last
// daily bar.
func TestDataStale_ShorterDemandStartsANewCount(t *testing.T) {
	r := newStaleRun(t, candles("1d"))
	r.run(44*time.Hour, 24*time.Hour)
	r.demands.Add(candles("15m"))
	r.run(30*time.Minute, 15*time.Minute)
	if len(r.keys) != 0 {
		t.Fatalf("notices: %q", r.keys)
	}
	// and the shorter one is still watched
	r.run(2*time.Hour, 0)
	if len(r.keys) != 1 {
		t.Fatalf("notices = %q", r.keys)
	}
}

// Dropping the short demand during an outage is not the source coming back.
func TestDataStale_LongerDemandDoesNotEndAnOutage(t *testing.T) {
	r := newStaleRun(t, candles("15m"), candles("1d"))
	r.run(time.Hour, 15*time.Minute)
	r.run(2*time.Hour, 0)
	r.demands.Set([]perception.Demand{candles("1d")})
	r.run(time.Hour, 0)
	if len(r.keys) != 1 {
		t.Fatalf("notices = %q, want the outage only", r.keys)
	}
}

func TestMarketExpectedEvery_FollowsTheShortestDemand(t *testing.T) {
	ticker := func(provider string) perception.Demand {
		return perception.Demand{Provider: provider, Symbol: "X", Kind: perception.DemandTicker, MinInterval: triggers.PriceCrossPollInterval}
	}
	cfg := config.DefaultConfig()
	demands := perception.NewStaticDemands()
	pc := portfolioConfig(assemblyDeps{Cfg: cfg, Demands: demands})
	base := marketExpectedEvery(cfg, nil)
	for name, tc := range map[string]struct {
		ds   []perception.Demand
		want time.Duration
	}{
		"nothing":             {nil, base},
		"4h":                  {[]perception.Demand{candles("4h")}, 4 * time.Hour},
		"shortest candle":     {[]perception.Demand{candles("1d"), candles("15m")}, 15 * time.Minute},
		"price alert":         {[]perception.Demand{candles("1d"), ticker("okx")}, base},
		"equity does not":     {[]perception.Demand{candles("1d"), ticker("settrade")}, 24 * time.Hour},
		"unparseable ignored": {[]perception.Demand{candles("x")}, base},
	} {
		demands.Set(tc.ds)
		if got := pc.StaleSources()[0].ExpectedEvery; got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
