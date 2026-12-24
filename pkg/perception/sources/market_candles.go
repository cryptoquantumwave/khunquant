package sources

import (
	"context"
	"math"
	"sort"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// maxFetchBars is the most bars one OHLCV read asks for (the broker interface's
// own cap).
const maxFetchBars = 500

// candle reads the latest bars of one series and emits candle_closed when a new
// bar has closed.
//
// A bar is closed once a later one exists, or once its time has been up for
// barConfirm: an exchange may show no bar at all where nothing traded, and a session
// market none until it opens again. A bar whose time is not up is never used. Only a
// closed bar newer than the last one seen drives an event. The first read of a series
// sets the baseline (and seeds the buffer of closes) and emits nothing: that is not a
// close happening. A read that finds several new closed bars (the source was away, or
// backed off) emits one event for the newest, whose Closes include the others and
// whose NewBars says which they are.
//
// A read normally asks for 3 bars. The first read of a series asks for its lookback
// plus the forming bar (and once more for all it can, if that brings too few), and a
// read after a gap asks for enough to reach the last bar it knows.
func (r *providerRun) candle(ctx context.Context, t target) {
	s := r.s
	k := t.key
	tf, _ := timeframeDuration(k.timeframe)
	lookback := min(max(t.w.lookback, 1), MaxLookback)

	now := s.clock.Now()
	limit := 3
	s.mu.Lock()
	st := s.series[k]
	if st == nil {
		s.mu.Unlock()
		return
	}
	st.lookback, st.tf = lookback, tf
	if len(st.closes) > lookback {
		st.closes = append([]float64(nil), st.closes[len(st.closes)-lookback:]...)
	}
	baseline, widened := st.baseline, st.widened
	switch {
	case !baseline && st.widen:
		limit = maxFetchBars
		st.widen, st.widened, widened = false, true, true
	case !baseline:
		limit = lookback + 2
	default:
		if missed := int(now.Sub(time.UnixMilli(st.lastClosed)) / tf); missed+2 > limit {
			limit = missed + 2
		}
	}
	s.mu.Unlock()
	limit = min(max(limit, 3), maxFetchBars)

	if !r.takeForCandle() {
		r.limited = true
		r.skip(1)
		s.warnSeries(k, warnBudget, "the provider's read budget is spent for this poll")
		return
	}
	asked := s.clock.Now()
	bars, err := r.readBars(ctx, t, limit)
	if err != nil {
		r.fail(err)
		s.warnSeries(k, warnReadFailed, errLabel(err))
		return
	}
	r.ok++
	closed, boundary, state := splitBars(bars, tf, asked)

	// A window of time holds fewer bars than were asked for where not every bar
	// traded. If the wider read fails, what the first read gave stands; if the budget
	// has no room for it, the next look makes it the first read.
	if !baseline && !widened && len(closed) < lookback && limit < maxFetchBars {
		if !r.takeForCandle() {
			s.mu.Lock()
			st.widen = true
			s.mu.Unlock()
			s.markFetched(k, s.clock.Now(), time.Time{})
			return
		}
		s.mu.Lock()
		st.widened = true
		s.mu.Unlock()
		at := s.clock.Now()
		wider, err := r.readBars(ctx, t, maxFetchBars)
		switch {
		case err == nil:
			if c, b, is := splitBars(wider, tf, at); len(c) > len(closed) {
				closed, boundary, state = c, b, is
			}
		case isRateLimitErr(err):
			r.fail(err)
		default:
			s.warnSeries(k, warnReadFailed, errLabel(err))
		}
	}
	fetched := s.clock.Now()

	var ev *events.Event
	if len(closed) > 0 {
		ev = s.advance(k, st, closed, fetched)
	}
	s.markFetched(k, fetched, s.barDue(st, boundary, state, ev != nil, tf, asked))
	if ev == nil {
		r.quiet = r.quiet || baseline
		return
	}
	s.noteEvent(fetched)
	s.candlesOut.Add(1)
	r.out.Emit(*ev)
}

// takeForCandle takes a token for a candle read, which leaves the reserve alone.
func (r *providerRun) takeForCandle() bool {
	if left := r.s.limiter.Left(r.provider); r.reserve > 0 && left > 0 && left <= r.reserve {
		return false
	}
	return r.take()
}

// readBars asks for limit bars of t's series and cleans the answer.
func (r *providerRun) readBars(ctx context.Context, t target, limit int) ([]MarketBar, error) {
	r.request(kindOHLCV, t)
	cctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	data, err := t.reader.FetchOHLCV(cctx, t.key.symbol, t.key.timeframe, nil, limit)
	if err != nil {
		return nil, err
	}
	bars, bad := cleanBars(data)
	r.s.droppedBad.Add(uint64(bad))
	return bars, nil
}

// barState is what an answer says about the newest interval.
type barState uint8

const (
	barNone    barState = iota // no bar at all
	barForming                 // the newest bar's time is not up
	barAwaited                 // an interval has just ended and nothing later shows yet
	barFinal                   // every bar in the answer is closed
)

// splitBars returns the bars that are closed at asked, the start of the interval
// then running (on the grid of the newest bar), and what the newest interval is.
func splitBars(bars []MarketBar, tf time.Duration, asked time.Time) ([]MarketBar, time.Time, barState) {
	if len(bars) == 0 {
		return nil, time.Time{}, barNone
	}
	open := time.UnixMilli(bars[len(bars)-1].OpenTime)
	end := open.Add(tf)
	if end.After(asked) {
		return bars[:len(bars)-1], open, barForming
	}
	boundary := open.Add(asked.Sub(open).Truncate(tf))
	if !asked.Before(boundary.Add(confirmAfter(tf))) {
		return bars, boundary, barFinal
	}
	if end.Equal(boundary) {
		bars = bars[:len(bars)-1]
	}
	return bars, boundary, barAwaited
}

func confirmAfter(tf time.Duration) time.Duration { return min(barConfirm, tf/2) }

// barDue is when to read a candle series again, on the grid of its bars: just after
// the running one ends, or once more at barConfirm if the one that ended is not
// settled. Bars of a minute or less, and a series that has had nothing new for
// barQuiet bars (a closed market, a dead pair), are read at barConfirm only.
func (s *MarketSource) barDue(st *seriesState, boundary time.Time, state barState, fresh bool,
	tf time.Duration, asked time.Time,
) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case fresh:
		st.quiet = 0
	case state == barFinal && st.baseline && !boundary.Equal(st.quietAt):
		st.quiet++
		st.quietAt = boundary
	}
	after := barSettle
	// A bar no longer than a look gets one read, not two.
	if st.quiet >= barQuiet || tf <= maxLook {
		after = confirmAfter(tf)
	}
	var due time.Time
	switch state {
	case barNone:
		due = asked.Add(min(s.poll, tf))
	case barAwaited:
		due = boundary.Add(confirmAfter(tf))
	default:
		due = boundary.Add(tf + after)
	}
	// Bars shorter than a look are not read faster than that.
	if look := min(s.poll, maxLook); tf < look && due.Before(asked.Add(look)) {
		due = asked.Add(look)
	}
	return due
}

// advance folds the closed bars into the series and returns the event for the
// newest new one, or nil.
func (s *MarketSource) advance(k seriesKey, st *seriesState, closed []MarketBar, fetched time.Time) *events.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.series[k] != st { // released meanwhile: nothing to keep
		return nil
	}
	newest := closed[len(closed)-1]
	if !st.baseline {
		st.baseline = true
		st.lastClosed = newest.OpenTime
		st.closes = st.closes[:0]
		for _, b := range closed {
			st.closes = append(st.closes, b.Close)
		}
		st.trim()
		return nil
	}
	var fresh []int64
	for _, b := range closed {
		switch {
		case b.OpenTime == st.lastClosed && len(st.closes) > 0:
			// It may have been taken as closed before the exchange had all its trades:
			// the close is corrected, the bar is not judged again.
			st.closes[len(st.closes)-1] = b.Close
		case b.OpenTime > st.lastClosed:
			st.closes = append(st.closes, b.Close)
			fresh = append(fresh, b.OpenTime)
		}
	}
	if len(fresh) == 0 {
		return nil
	}
	st.lastClosed = newest.OpenTime
	// The event carries the lookback behind the first new bar, not only the last, so
	// that each of them can be judged.
	keep := min(len(st.closes), st.lookback+len(fresh)-1, MaxLookback)
	closes := append([]float64(nil), st.closes[len(st.closes)-keep:]...)
	fresh = fresh[max(len(fresh)-keep, 0):]
	st.trim()
	return &events.Event{
		Kind:     events.KindPerceptionMarketCandleClosed,
		Time:     fetched,
		Source:   events.Source{Component: "perception", Name: sourceName},
		Severity: events.SeverityInfo,
		Payload: MarketCandleClosed{
			Provider: k.provider, Symbol: k.symbol, Timeframe: k.timeframe,
			Bar: newest, Closes: closes, At: fetched, NewBars: fresh,
		},
		Attrs: map[string]any{"subject": "candle:" + k.provider + ":" + k.symbol + ":" + k.timeframe},
		Trust: events.TrustPtr(proactive.TrustExchange),
	}
}

// trim keeps the newest lookback closes in a buffer of its own, so that the
// backing array does not grow with the series' age.
func (st *seriesState) trim() {
	if n := len(st.closes) - st.lookback; n > 0 {
		st.closes = append(make([]float64, 0, st.lookback), st.closes[n:]...)
	}
}

// cleanBars drops the bars with a bad number or time, sorts the rest oldest
// first and keeps one bar per open time (the later in the answer). bad counts
// what was dropped.
func cleanBars(data []ccxt.OHLCV) (bars []MarketBar, bad int) {
	for _, b := range data {
		if !finiteNonNeg(b.Open, b.High, b.Low, b.Volume) || !finiteNonNeg(b.Close) || b.Close == 0 || b.Timestamp <= 0 {
			bad++
			continue
		}
		bars = append(bars, MarketBar{
			OpenTime: b.Timestamp, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume,
		})
	}
	sort.SliceStable(bars, func(i, j int) bool { return bars[i].OpenTime < bars[j].OpenTime })
	out := bars[:0]
	for _, b := range bars {
		if n := len(out); n > 0 && out[n-1].OpenTime == b.OpenTime {
			out[n-1] = b
			continue
		}
		out = append(out, b)
	}
	return out, bad
}

func finiteNonNeg(vs ...float64) bool {
	for _, v := range vs {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return false
		}
	}
	return true
}
