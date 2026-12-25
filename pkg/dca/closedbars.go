package dca

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// timeframeDurations is the length of one bar of each supported timeframe.
var timeframeDurations = map[string]time.Duration{
	"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute, "30m": 30 * time.Minute,
	"1h": time.Hour, "2h": 2 * time.Hour, "4h": 4 * time.Hour, "6h": 6 * time.Hour, "12h": 12 * time.Hour,
	"1d": 24 * time.Hour, "1w": 7 * 24 * time.Hour,
}

// TimeframeDuration is the length of one bar, 0 for an unsupported timeframe.
func TimeframeDuration(tf string) time.Duration { return timeframeDurations[tf] }

// TimeframeToCloseCron is the schedule, in UTC, that fires about one and about
// four minutes after each bar closes (one and three for 5m, once for 1m). The
// second check is there for a run that died before it could act; a plan acts on a
// bar once.
func TimeframeToCloseCron(tf string) (string, error) { return CloseCron(tf, time.Time{}) }

// CloseCron is TimeframeToCloseCron on the bar grid that barOpen, the open time of
// any bar of the venue, lies on: not every venue's 4h or daily bars start at
// midnight UTC. A zero barOpen is the UTC grid.
func CloseCron(tf string, barOpen time.Time) (string, error) {
	bar := TimeframeDuration(tf)
	if bar == 0 {
		return "", fmt.Errorf("unsupported timeframe %q", tf)
	}
	if bar == time.Minute {
		return "* * * * *", nil
	}
	ref := time.Unix(0, 0).UTC()
	if tf == "1w" {
		ref = time.Date(1970, 1, 5, 0, 0, 0, 0, time.UTC) // a Monday
	}
	var off time.Duration
	if !barOpen.IsZero() {
		if off = barOpen.Sub(ref) % bar; off < 0 {
			off += bar
		}
	}
	// Minutes into the grid's period of the first check, and how long until the second.
	at := int(off/time.Minute) + 1
	gap := 3
	if tf == "5m" {
		gap = 2
	}
	list := func(keep func(int) bool, end int) string {
		var out []string
		for v := 0; v < end; v++ {
			if keep(v) {
				out = append(out, strconv.Itoa(v))
			}
		}
		return strings.Join(out, ",")
	}
	if bar < time.Hour {
		m := int(bar / time.Minute)
		return list(func(v int) bool { d := (v - at%m + m) % m; return d == 0 || d == gap }, 60) + " * * * *", nil
	}
	day, weekday := at/(24*60), "*"
	if tf == "1w" {
		weekday = strconv.Itoa((1 + day%7) % 7)
	}
	minute := strconv.Itoa(at % 60)
	// One expression cannot name both checks when they fall in different hours.
	if at%60+gap < 60 {
		minute += "," + strconv.Itoa(at%60+gap)
	}
	hour := strconv.Itoa(at / 60 % 24)
	if bar < 24*time.Hour {
		n := int(bar / time.Hour)
		switch first := at / 60 % n; {
		case n == 1:
			hour = "*"
		case first == 0:
			hour = "*/" + strconv.Itoa(n)
		default:
			hour = list(func(v int) bool { return v%n == first }, 24)
		}
	}
	return fmt.Sprintf("%s %s * * %s", minute, hour, weekday), nil
}

// VenueCloseCron is CloseCron on the grid of the symbol's newest candle. known is
// false when no candle could be read and the UTC grid is assumed.
func VenueCloseCron(ctx context.Context, md broker.MarketDataProvider, symbol, tf string) (cron string, known bool, err error) {
	var open time.Time
	if md != nil {
		if candles, ferr := md.FetchOHLCV(ctx, symbol, tf, nil, 2); ferr == nil && len(candles) > 0 {
			open = time.UnixMilli(candles[len(candles)-1].Timestamp).UTC()
		}
	}
	cron, err = CloseCron(tf, open)
	return cron, !open.IsZero(), err
}

// Judgement is what a plan's condition says at one moment.
type Judgement struct {
	// Judged is false when there is no closed bar recent enough to decide on.
	Judged bool
	Met    bool
	// BarMS is the open time of the judged bar; 0 for a plan judged on the
	// newest bar of the answer, open or not.
	BarMS    int64
	BarEnd   time.Time
	Snapshot Snapshot
}

// EvaluatePlanTrigger judges a plan's condition, on the candles of its
// ConditionSymbol and no other market's. A plan with no total cap is
// judged by EvaluateTrigger. A capped one is judged only on bars that have ended
// by now, and not at all when the newest of them ended longer ago than two bars
// or an hour, whichever is more. It does not wait for a later bar to appear: an
// exchange may leave out every bar without a trade.
func EvaluatePlanTrigger(ctx context.Context, p *Plan, md broker.MarketDataProvider, now time.Time) (Judgement, error) {
	t, symbol := p.Trigger, p.ConditionSymbol()
	if t.Unreadable() {
		return Judgement{}, errUnreadable
	}
	if !p.ClosedBarsOnly() {
		met, snap, err := EvaluateTrigger(ctx, t, md, symbol)
		return Judgement{Judged: err == nil, Met: met, Snapshot: snap}, err
	}
	bar := TimeframeDuration(t.Timeframe)
	if bar == 0 {
		return Judgement{}, fmt.Errorf("unsupported timeframe %q", t.Timeframe)
	}
	lookback := GateLookback(t)
	// One more than the lookback, to make up for the bar still forming.
	candles, err := md.FetchOHLCV(ctx, symbol, t.Timeframe, nil, lookback+1)
	if err != nil {
		return Judgement{}, fmt.Errorf("candles of %s: %w", symbol, err)
	}
	closed := make([]ccxt.OHLCV, 0, len(candles))
	for _, c := range candles {
		if !time.UnixMilli(c.Timestamp).Add(bar).After(now) {
			closed = append(closed, c)
		}
	}
	none := Judgement{Snapshot: Snapshot{Bars: len(closed), Expression: t.Expression}}
	if len(closed) == 0 {
		return none, nil
	}
	if len(closed) > lookback {
		closed = closed[len(closed)-lookback:]
	}
	last := closed[len(closed)-1].Timestamp
	end := time.UnixMilli(last).Add(bar)
	if now.Sub(end) > max(2*bar, time.Hour) {
		none.BarEnd = end
		return none, nil
	}
	met, snap, err := evaluateCandles(t, closed)
	if err != nil {
		return Judgement{Snapshot: snap}, err
	}
	return Judgement{Judged: true, Met: met, BarMS: last, BarEnd: end, Snapshot: snap}, nil
}
