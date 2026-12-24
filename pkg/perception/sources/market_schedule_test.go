package sources_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
)

// gridReader serves bars made from the clock: a continuous market, the bar holding
// now still forming.
type gridReader struct {
	mu    sync.Mutex
	clock perception.Clock
	// frozen, when set, is the time the market stopped: no bar opens after it.
	frozen time.Time
	fail   map[string]error // by symbol
	// at lists when each request was made, by "symbol|timeframe" or "tick:symbol".
	at map[string][]time.Time
}

var timeframes = map[string]time.Duration{"1m": time.Minute, "15m": 15 * time.Minute, "1h": time.Hour, "1d": 24 * time.Hour}

func (g *gridReader) seen(key, symbol string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at == nil {
		g.at = map[string][]time.Time{}
	}
	g.at[key] = append(g.at[key], g.clock.Now())
	return g.fail[symbol]
}

func (g *gridReader) FetchTicker(_ context.Context, symbol string) (ccxt.Ticker, error) {
	if err := g.seen("tick:"+symbol, symbol); err != nil {
		return ccxt.Ticker{}, err
	}
	return tk(100, time.Time{}), nil
}

func (g *gridReader) FetchTickers(context.Context, []string) (map[string]ccxt.Ticker, error) {
	return nil, ccxt.NotSupported("fetchTickers() is not supported")
}

func (g *gridReader) FetchOHLCV(_ context.Context, symbol, tf string, _ *int64, limit int) ([]ccxt.OHLCV, error) {
	if err := g.seen(symbol+"|"+tf, symbol); err != nil {
		return nil, err
	}
	d := timeframes[tf]
	now := g.clock.Now()
	if !g.frozen.IsZero() && now.After(g.frozen) {
		now = g.frozen
	}
	last := now.Truncate(d)
	var out []ccxt.OHLCV
	for i := limit - 1; i >= 0; i-- {
		out = append(out, bar(last.Add(-time.Duration(i)*d), 100))
	}
	return out, nil
}

func (g *gridReader) times(key string) []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Time(nil), g.at[key]...)
}

// schedRig is a running source over a gridReader, stepped in small increments so that
// every timer fires close to its own time.
type schedRig struct {
	*rig
	grid  *gridReader
	start0 time.Time
}

func newSchedRig(t *testing.T, opts sources.MarketOptions, ds ...perception.Demand) *schedRig {
	t.Helper()
	// Not on a bar boundary, as a gateway starts.
	clk := perceptiontest.NewClock(time.Date(2026, 3, 10, 12, 0, 20, 0, time.UTC))
	g := &gridReader{clock: clk, fail: map[string]error{}}
	rs := &fakeReaders{byAcct: map[string]sources.MarketReader{"a": g}, errs: map[string]error{}}
	r := newRigWith(t, clk, nil, rs, opts, ds...)
	return &schedRig{rig: r, grid: g, start0: clk.Now()}
}

func (r *schedRig) run(total time.Duration) {
	r.t.Helper()
	const inc = 5 * time.Second
	for d := time.Duration(0); d < total; d += inc {
		r.clock.Advance(inc)
		deadline := time.Now().Add(5 * time.Second)
		for r.clock.Pending() == 0 {
			if time.Now().After(deadline) {
				r.t.Fatal("the source did not come back to its wait")
			}
			time.Sleep(10 * time.Microsecond)
		}
	}
}

// checkJudged fails unless every candle event came within limit of its bar's close.
func (r *schedRig) checkJudged(limit time.Duration) int {
	r.t.Helper()
	cs := r.out.of(events.KindPerceptionMarketCandleClosed)
	for _, c := range cs {
		p := c.ev.Payload.(sources.MarketCandleClosed)
		closed := time.UnixMilli(p.Bar.OpenTime).Add(timeframes[p.Timeframe])
		if late := p.At.Sub(closed); late < 0 || late > limit {
			r.t.Errorf("%s %s bar closed %s was judged %s later", p.Symbol, p.Timeframe, closed.UTC().Format("15:04"), late)
		}
	}
	return len(cs)
}

func every(times []time.Time, d time.Duration) error {
	for i := 1; i < len(times); i++ {
		if got := times[i].Sub(times[i-1]); got != d {
			return fmt.Errorf("read %d came %s after the one before, want %s", i, got, d)
		}
	}
	return nil
}

func TestMarketSource_LongPollReadsEachBarAtItsClose(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour},
		ohlcvDemand("BTC/USDT", "15m", 15), tickDemand("binance", "a", "ETH/USDT", 0))
	r.start()
	r.run(24 * time.Hour)

	if n := r.checkJudged(90 * time.Second); n != 96 {
		t.Errorf("%d bars judged in 24 h, want 96", n)
	}
	if n := len(r.grid.times("BTC/USDT|15m")); n != 97 { // the baseline and one per bar
		t.Errorf("%d OHLCV requests in 24 h, want 97", n)
	}
	ticks := r.grid.times("tick:ETH/USDT")
	if err := every(ticks, 2*time.Hour); err != nil || len(ticks) != 13 {
		t.Errorf("%d ticker requests, want 13 every 2 h: %v", len(ticks), err)
	}
}

func TestMarketSource_DefaultPollKeepsTickerCadence(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{},
		ohlcvDemand("BTC/USDT", "1m", 5), ohlcvDemand("BTC/USDT", "15m", 5), tickDemand("binance", "a", "ETH/USDT", 0))
	r.start()
	r.run(2 * time.Hour)

	ticks := r.grid.times("tick:ETH/USDT")
	if err := every(ticks, time.Minute); err != nil || len(ticks) != 121 {
		t.Errorf("%d ticker requests, want 121 every minute: %v", len(ticks), err)
	}
	if n := len(r.grid.times("BTC/USDT|1m")); n > 121 {
		t.Errorf("%d reads of the 1m series in 2 h", n)
	}
	if n := len(r.grid.times("BTC/USDT|15m")); n != 9 {
		t.Errorf("%d reads of the 15m series in 2 h, want the baseline and 8", n)
	}
	r.checkJudged(90 * time.Second)
}

func TestMarketSource_NewDemandIsReadWithinAMinute(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour})
	r.start()
	r.run(10 * time.Minute)
	added := r.clock.Now()
	r.dem.Set([]perception.Demand{ohlcvDemand("BTC/USDT", "1h", 5), tickDemand("binance", "a", "ETH/USDT", 0)})
	r.run(5 * time.Hour)

	for _, key := range []string{"BTC/USDT|1h", "tick:ETH/USDT"} {
		times := r.grid.times(key)
		if len(times) == 0 || times[0].Sub(added) > time.Minute {
			t.Fatalf("%s first read at %v, demanded at %v", key, times, added)
		}
	}
	// after its first read a price goes back to the poll's own times.
	ticks := r.grid.times("tick:ETH/USDT")
	want := []time.Time{r.start0.Add(2 * time.Hour), r.start0.Add(4 * time.Hour)}
	if len(ticks) != 3 || !ticks[1].Equal(want[0]) || !ticks[2].Equal(want[1]) {
		t.Errorf("ticker reads at %v, want the first and then %v", ticks, want)
	}
}

func TestMarketSource_FailedCandleReadIsRetriedAtTheNextLook(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour},
		ohlcvDemand("BAD/USDT", "15m", 5), ohlcvDemand("BTC/USDT", "1h", 5))
	r.grid.fail["BAD/USDT"] = errors.New("boom")
	r.start()
	r.run(10 * time.Minute)

	times := r.grid.times("BAD/USDT|15m")
	if err := every(times, time.Minute); err != nil || len(times) != 11 {
		t.Errorf("%d reads of a failing series in 10 min, want one a minute: %v", len(times), err)
	}
	// the streak counts polls, not looks: three minutes of one bad symbol is no outage.
	if h := r.out.of(events.KindPerceptionSourceHealth); len(h) != 0 {
		t.Errorf("provider reported unhealthy within 10 minutes: %+v", h[0].ev.Payload)
	}
}

func TestMarketSource_DeadProviderIsStillReportedAfterThreePolls(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour}, ohlcvDemand("BAD/USDT", "15m", 5))
	r.grid.fail["BAD/USDT"] = errors.New("boom")
	r.start()
	r.run(3*time.Hour + 55*time.Minute)
	if h := r.out.of(events.KindPerceptionSourceHealth); len(h) != 0 {
		t.Fatalf("reported before the third poll: %+v", h[0].ev.Payload)
	}
	r.run(10 * time.Minute)
	if h := r.out.of(events.KindPerceptionSourceHealth); len(h) != 1 {
		t.Fatalf("%d health reports after three polls of failures, want 1", len(h))
	}
}

func TestMarketSource_ClosedMarketIsNotReadEveryMinute(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour}, ohlcvDemand("BTC/USDT", "15m", 5))
	r.grid.frozen = r.clock.Now().Add(time.Hour)
	r.start()
	r.run(9 * time.Hour)
	if n := len(r.grid.times("BTC/USDT|15m")); n > 50 {
		t.Errorf("%d reads of a market that closed 8 h ago", n)
	}
}

func TestMarketSource_TwentySeriesOnFourReadsAMinute(t *testing.T) {
	var ds []perception.Demand
	for i := 0; i < 20; i++ {
		ds = append(ds, ohlcvDemand(fmt.Sprintf("S%02d/USDT", i), "15m", 5))
	}
	for i := 0; i < 4; i++ {
		ds = append(ds, tickDemand("binance", "a", fmt.Sprintf("P%d/USDT", i), 0))
	}
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour, ReadsPerMinute: 4}, ds...)
	// three symbols that always fail must not starve the other seventeen, nor must the
	// prices read one by one beside them.
	for i := 0; i < 3; i++ {
		r.grid.fail[fmt.Sprintf("S%02d/USDT", i)] = errors.New("boom")
	}
	r.start()
	r.run(2 * time.Hour)

	total := 0
	for i := 0; i < 20; i++ {
		total += len(r.grid.times(fmt.Sprintf("S%02d/USDT|15m", i)))
	}
	if max := 4 * 121; total > max {
		t.Errorf("%d requests in 2 h, budget allows %d", total, max)
	}
	judged := map[string]int{}
	for _, c := range r.out.of(events.KindPerceptionMarketCandleClosed) {
		judged[c.ev.Payload.(sources.MarketCandleClosed).Symbol]++
	}
	for i := 3; i < 20; i++ {
		s := fmt.Sprintf("S%02d/USDT", i)
		if judged[s] < 7 {
			t.Errorf("%s judged %d times in 2 h (8 bars)", s, judged[s])
		}
	}
}

// An event carries the bars that are new in it and enough closes behind the first.
func TestMarketSource_CatchUpEventNamesTheNewBars(t *testing.T) {
	r := newRig(t, sources.MarketOptions{}, ohlcvDemand("BTC/USDT", "1m", 3))
	t0 := r.clock.Now()
	m := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	r.reader.setBars("BTC/USDT|1m", bar(m(-3), 1), bar(m(-2), 2), bar(m(-1), 3), bar(m(0), 4))
	r.start()
	// bars 0, 1 and 3 close; there was no trading in bar 2.
	r.reader.setBars("BTC/USDT|1m", bar(m(0), 10), bar(m(1), 11), bar(m(3), 13), bar(m(4), 14))
	r.clock.Advance(4*time.Minute + 30*time.Second)
	if !r.clock.WaitForTimers(1, 5*time.Second) {
		t.Fatal("the source did not come back to its wait")
	}
	cs := r.out.of(events.KindPerceptionMarketCandleClosed)
	if len(cs) != 1 {
		t.Fatalf("%d events, want 1", len(cs))
	}
	p := cs[0].ev.Payload.(sources.MarketCandleClosed)
	if want := []float64{2, 3, 10, 11, 13}; !reflect.DeepEqual(p.Closes, want) {
		t.Errorf("closes = %v, want %v", p.Closes, want)
	}
	c := p.CandleClose()
	want := []time.Time{m(1), m(2), m(4)}
	if c.BarLength != time.Minute || len(c.ClosedAt) != len(want) {
		t.Fatalf("candle close = %+v", c)
	}
	for i := range want {
		if !c.ClosedAt[i].Equal(want[i]) {
			t.Errorf("bar %d closed at %s, want %s", i, c.ClosedAt[i], want[i])
		}
	}
	if st := r.src.Stats(); st.BufferedCloses != 3 {
		t.Errorf("%d closes kept, want the lookback of 3", st.BufferedCloses)
	}
}

// A recording made before the field existed still reads as one new bar.
func TestMarketCandleClosed_WithoutNewBars(t *testing.T) {
	var p sources.MarketCandleClosed
	old := `{"provider":"okx","symbol":"BTC/USDT","timeframe":"1h","bar":{"open_time":1000},"closes":[1,2],"at":"2026-03-10T12:00:00Z"}`
	if err := json.Unmarshal([]byte(old), &p); err != nil {
		t.Fatal(err)
	}
	if c := p.CandleClose(); len(c.ClosedAt) != 0 || len(c.Closes) != 2 {
		t.Fatalf("candle close = %+v", c)
	}
}

func TestMarketSource_FailingPriceKeepsThePollsCadence(t *testing.T) {
	r := newSchedRig(t, sources.MarketOptions{PollInterval: 2 * time.Hour}, tickDemand("binance", "a", "BAD/USDT", 0))
	r.grid.fail["BAD/USDT"] = errors.New("boom")
	r.start()
	r.run(24 * time.Hour)
	times := r.grid.times("tick:BAD/USDT")
	if err := every(times, 2*time.Hour); err != nil || len(times) != 13 {
		t.Errorf("%d reads of a failing price in 24 h, want 13: %v", len(times), err)
	}
}
