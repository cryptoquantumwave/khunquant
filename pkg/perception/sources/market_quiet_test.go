package sources_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// tradedReader answers like the Bitkub adapter: a bar exists only where something
// traded, limit is a window of time, and a window with no bar is an error.
type tradedReader struct {
	mu     sync.Mutex
	clock  perception.Clock
	tf     time.Duration
	traded func(open time.Time) bool
	close  func(open time.Time) float64 // nil: 100
	limits []int
	at     []time.Time
}

func (r *tradedReader) FetchTicker(context.Context, string) (ccxt.Ticker, error) {
	return tk(100, time.Time{}), nil
}

func (r *tradedReader) FetchTickers(context.Context, []string) (map[string]ccxt.Ticker, error) {
	return nil, ccxt.NotSupported("fetchTickers() is not supported")
}

func (r *tradedReader) FetchOHLCV(_ context.Context, _, _ string, _ *int64, limit int) ([]ccxt.OHLCV, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	r.limits, r.at = append(r.limits, limit), append(r.at, now)
	var out []ccxt.OHLCV
	for open := now.Add(-time.Duration(limit) * r.tf).Truncate(r.tf).Add(r.tf); !open.After(now); open = open.Add(r.tf) {
		if !r.traded(open) {
			continue
		}
		px := 100.0
		if r.close != nil {
			px = r.close(open)
		}
		out = append(out, bar(open, px))
	}
	if len(out) == 0 {
		return nil, errors.New("bitkub: FetchOHLCV: no data returned")
	}
	return out, nil
}

func (r *tradedReader) reads() ([]int, []time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.limits...), append([]time.Time(nil), r.at...)
}

func newTradedRig(t *testing.T, start time.Time, tfName string, lookback int, opts sources.MarketOptions,
	rd *tradedReader,
) *schedRig {
	t.Helper()
	clk := perceptiontest.NewClock(start)
	rd.clock, rd.tf = clk, timeframes[tfName]
	rs := &fakeReaders{byAcct: map[string]sources.MarketReader{"a": rd}, errs: map[string]error{}}
	r := newRigWith(t, clk, nil, rs, opts, ohlcvDemand("SUI/THB", tfName, lookback))
	return &schedRig{rig: r, start0: start}
}

// judgedBars are the open times of the bars that were new in some event, each with how
// long after its end it came.
func (r *schedRig) judgedBars(tf time.Duration) map[time.Time]time.Duration {
	r.t.Helper()
	out := map[time.Time]time.Duration{}
	for _, c := range r.out.of(events.KindPerceptionMarketCandleClosed) {
		p := c.ev.Payload.(sources.MarketCandleClosed)
		for _, ms := range p.NewBars {
			open := time.UnixMilli(ms).UTC()
			if _, twice := out[open]; twice {
				r.t.Errorf("bar %s was judged twice", open)
			}
			if p.At.Before(open.Add(tf)) {
				r.t.Errorf("bar %s was judged before it ended, at %s", open, p.At)
			}
			out[open] = p.At.Sub(open.Add(tf))
		}
	}
	return out
}

func noon10(min int) time.Time { return time.Date(2026, 3, 10, 12, min, 20, 0, time.UTC) }

func hm(h, m int) time.Time { return time.Date(2026, 3, 10, h, m, 0, 0, time.UTC) }

func TestMarketSource_BarBeforeAGapIsJudgedWhenItEnds(t *testing.T) {
	for _, poll := range []time.Duration{time.Minute, 2 * time.Hour} {
		// trades up to the 13:00 bar, nothing for two hours, then one at 15:00.
		rd := &tradedReader{traded: func(open time.Time) bool { return !open.After(hm(13, 0)) || open.Equal(hm(15, 0)) }}
		r := newTradedRig(t, noon10(0), "15m", 15, sources.MarketOptions{PollInterval: poll}, rd)
		r.start()
		r.run(4 * time.Hour)
		judged := r.judgedBars(15 * time.Minute)
		for _, open := range []time.Time{hm(13, 0), hm(15, 0)} {
			if late, ok := judged[open]; !ok || late > 90*time.Second {
				t.Errorf("poll %s: bar %s judged %v, %s after its end", poll, open.Format("15:04"), ok, late)
			}
		}
		if st := r.src.Stats(); st.Errors != 0 {
			t.Errorf("poll %s: %d failed reads of a quiet pair", poll, st.Errors)
		}
		r.stop()
	}
}

// A pair that stops trading is read once a bar, and never as often as once a minute.
func TestMarketSource_SilentSeriesIsReadOnceABar(t *testing.T) {
	rd := &tradedReader{traded: func(open time.Time) bool { return !open.After(hm(12, 0)) }}
	r := newTradedRig(t, noon10(0), "15m", 15, sources.MarketOptions{}, rd)
	r.start()
	r.run(8 * time.Hour)
	_, at := rd.reads()
	late := 0
	for _, a := range at {
		if a.After(hm(16, 0)) {
			late++
		}
	}
	if late > 17 { // 16:00 to 20:00 is 16 bars
		t.Errorf("%d reads in the last 4 h of a silent pair", late)
	}
}

func TestMarketSource_LastBarOfASessionIsJudgedWhenItEnds(t *testing.T) {
	// hourly bars from 03:00 to 09:00 UTC, weekdays.
	rd := &tradedReader{traded: func(o time.Time) bool {
		return o.Hour() >= 3 && o.Hour() <= 9 && o.Weekday() >= time.Monday && o.Weekday() <= time.Friday
	}}
	r := newTradedRig(t, hm(8, 30), "1h", 15, sources.MarketOptions{PollInterval: 2 * time.Hour}, rd)
	r.start()
	r.run(3 * time.Hour)
	if late, ok := r.judgedBars(time.Hour)[hm(9, 0)]; !ok || late > 90*time.Second {
		t.Errorf("the session's last bar: judged %v, %s after its end", ok, late)
	}
}

func TestMarketSource_FridayDailyBarIsJudgedWhenItEnds(t *testing.T) {
	friday := time.Date(2026, 3, 13, 0, 0, 0, 0, time.UTC)
	rd := &tradedReader{traded: func(o time.Time) bool { return o.Weekday() >= time.Monday && o.Weekday() <= time.Friday }}
	r := newTradedRig(t, friday.Add(23*time.Hour), "1d", 15, sources.MarketOptions{PollInterval: 2 * time.Hour}, rd)
	r.start()
	r.run(3 * time.Hour)
	if late, ok := r.judgedBars(24 * time.Hour)[friday]; !ok || late > 90*time.Second {
		t.Errorf("Friday's bar: judged %v, %s after its end", ok, late)
	}
}

// A bar judged by the clock that the exchange later shows with another close is
// corrected, not judged again.
func TestMarketSource_CorrectsABarJudgedByTheClock(t *testing.T) {
	var revised sync.Map
	rd := &tradedReader{traded: func(o time.Time) bool { return !o.After(hm(12, 15)) || o.Equal(hm(12, 45)) }}
	rd.close = func(o time.Time) float64 {
		if v, ok := revised.Load(o); ok {
			return v.(float64)
		}
		return 100
	}
	r := newTradedRig(t, noon10(1), "15m", 5, sources.MarketOptions{}, rd)
	r.start()
	r.run(30 * time.Minute) // past 12:30: the 12:15 bar was judged at 100
	revised.Store(hm(12, 15), 111.0)
	r.run(30 * time.Minute)
	r.judgedBars(15 * time.Minute) // nothing twice
	cs := r.out.of(events.KindPerceptionMarketCandleClosed)
	p := cs[len(cs)-1].ev.Payload.(sources.MarketCandleClosed)
	if n := len(p.Closes); n < 2 || p.Closes[n-2] != 111 {
		t.Errorf("closes after the correction = %v", p.Closes)
	}
}

// A first read that brings less than the lookback is followed by one of the widest.
func TestMarketSource_ShortFirstReadIsWidenedOnce(t *testing.T) {
	// one bar in four traded, so a window of 17 bars holds about 4.
	rd := &tradedReader{traded: func(o time.Time) bool { return o.Minute() == 0 }}
	r := newTradedRig(t, noon10(1), "15m", 15, sources.MarketOptions{}, rd)
	r.start()
	if st := r.src.Stats(); st.BufferedCloses != 15 {
		t.Errorf("%d closes after the first read, want the lookback of 15", st.BufferedCloses)
	}
	r.run(2 * time.Hour)
	limits, _ := rd.reads()
	wide := 0
	for _, l := range limits {
		if l == 500 {
			wide++
		}
	}
	if len(limits) < 2 || limits[0] != 17 || limits[1] != 500 || wide != 1 {
		t.Errorf("limits = %v, want 17 then 500 once", limits)
	}
}

// After a long quiet spell the read reaches back to the last bar it knows.
func TestMarketSource_QuietSpellIsNotAFailedRead(t *testing.T) {
	rd := &tradedReader{traded: func(o time.Time) bool { return !o.After(hm(12, 0)) || o.Equal(hm(16, 0)) }}
	r := newTradedRig(t, noon10(1), "15m", 5, sources.MarketOptions{}, rd)
	r.start()
	r.run(5 * time.Hour)
	if st := r.src.Stats(); st.Errors != 0 {
		t.Errorf("%d failed reads", st.Errors)
	}
	if _, ok := r.judgedBars(15 * time.Minute)[hm(16, 0)]; !ok {
		t.Error("the bar after the spell was not judged")
	}
}

// A read that finds nothing new says the source works: the world model hears it, with
// no change to show for it.
func TestMarketSource_QuietReadCountsAsTheSourceWorking(t *testing.T) {
	rd := &tradedReader{traded: func(o time.Time) bool { return !o.After(hm(12, 0)) }}
	r := newTradedRig(t, noon10(1), "15m", 5, sources.MarketOptions{}, rd)
	store, err := worldmodel.NewStore(context.Background(), nil, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	r.start()
	r.run(2 * time.Hour)

	health := r.out.of(events.KindPerceptionSourceHealth)
	if len(health) == 0 {
		t.Fatal("nothing was said")
	}
	_, reads := rd.reads()
	if len(health) > len(reads) {
		t.Errorf("%d reports for %d reads", len(health), len(reads))
	}
	for _, h := range health {
		p := h.ev.Payload.(sources.MarketHealth)
		if !p.Healthy || h.mode != "latest" {
			t.Fatalf("report %+v sent %q", p, h.mode)
		}
		diff, err := store.Apply(context.Background(), h.ev)
		if err != nil {
			t.Fatal(err)
		}
		if len(diff.Changes) != 0 || len(diff.Signals) != 0 {
			t.Fatalf("a healthy report changed something: %+v", diff)
		}
	}
	sv, ok := store.View().SourceState("market")
	last := health[len(health)-1].ev.Time
	if !ok || sv.Degraded || !sv.LastOKAt.Equal(last) || last.Before(hm(13, 45)) {
		t.Errorf("source state = %+v, last report %s", sv, last)
	}
}

// A provider whose failures are still being counted is not vouched for by a quiet
// series of the same provider.
func TestMarketSource_QuietReadDoesNotVouchForAFailingProvider(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: time.Minute},
		ohlcvDemand("BTC/USDT", "15m", 5), ohlcvDemand("BAD/USDT", "15m", 5))
	r.grid.frozen = r.clock.Now()
	r.grid.fail["BAD/USDT"] = errors.New("HTTP 429 too many requests")
	r.start()
	r.run(10 * time.Minute)
	for _, h := range r.out.of(events.KindPerceptionSourceHealth) {
		if h.ev.Payload.(sources.MarketHealth).Healthy {
			t.Fatalf("reported healthy while being pushed back: %+v", h.ev.Payload)
		}
	}
}

// A widest first read the budget refuses is made later, and is then the only one.
func TestMarketSource_WideFirstReadWaitsForTheBudget(t *testing.T) {
	for _, tc := range []struct{ series, perMinute int }{{1, 1}, {6, 4}} {
		rd := &tradedReader{traded: func(o time.Time) bool { return o.Minute() == 0 }}
		rd.clock, rd.tf = perceptiontest.NewClock(noon10(1)), 15*time.Minute
		rs := &fakeReaders{byAcct: map[string]sources.MarketReader{"a": rd}, errs: map[string]error{}}
		var ds []perception.Demand
		for i := range tc.series {
			ds = append(ds, ohlcvDemand(fmt.Sprintf("S%d/THB", i), "15m", 15))
		}
		r := &schedRig{rig: newRigWith(t, rd.clock.(*perceptiontest.Clock), nil, rs,
			sources.MarketOptions{PollInterval: 2 * time.Hour, ReadsPerMinute: tc.perMinute}, ds...)}
		r.start()
		r.run(10 * time.Minute)
		if st := r.src.Stats(); st.BufferedCloses != 15*tc.series {
			t.Errorf("%d series at %d reads a minute: %d closes, want %d",
				tc.series, tc.perMinute, st.BufferedCloses, 15*tc.series)
		}
		if limits, _ := rd.reads(); len(limits) > 3*tc.series {
			t.Errorf("%d series at %d reads a minute: %d reads", tc.series, tc.perMinute, len(limits))
		}
		r.stop()
	}
}

// One read a bar is enough for a bar no longer than a look.
func TestMarketSource_QuietMinutePairIsReadOnceAMinute(t *testing.T) {
	// two minutes in three have a trade.
	rd := &tradedReader{traded: func(o time.Time) bool { return o.Minute()%3 != 0 }}
	r := newTradedRig(t, noon10(1), "1m", 5, sources.MarketOptions{}, rd)
	r.start()
	r.run(time.Hour)
	_, at := rd.reads()
	if len(at) > 62 { // the first read and one a minute
		t.Errorf("%d reads in an hour", len(at))
	}
	for open, late := range r.judgedBars(time.Minute) {
		if late > 90*time.Second {
			t.Errorf("bar %s judged %s after its end", open.Format("15:04"), late)
		}
	}
}

// An ordinary failure leaves the other series readable. A success resets the
// provider's streak, as it always has; a quiet read says "ok" only when no failure
// was being counted, and never over a provider reported unhealthy.
func TestMarketSource_QuietReadBesideAFailingSymbol(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: time.Minute},
		ohlcvDemand("BTC/USDT", "15m", 5), ohlcvDemand("BAD/USDT", "15m", 5))
	r.grid.frozen = r.clock.Now()
	r.grid.fail["BAD/USDT"] = errors.New("boom")
	r.start()
	r.run(time.Hour)
	var got []string
	for _, h := range r.out.of(events.KindPerceptionSourceHealth) {
		p := h.ev.Payload.(sources.MarketHealth)
		got = append(got, h.ev.Time.Format("15:04")+" "+p.Reason)
	}
	for i, g := range got {
		if strings.HasSuffix(g, " ok") {
			t.Errorf("report %d vouched for a provider with a failing symbol: %v", i, got)
		}
	}
	// the streak reaches three between two bars, and the next bar clears it.
	if len(got) < 2 || !strings.HasSuffix(got[0], " error") || !strings.HasSuffix(got[1], " recovered") {
		t.Errorf("reports = %v", got)
	}
}
