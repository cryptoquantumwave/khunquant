package dca

import (
	"context"
	"testing"
	"time"

	"github.com/adhocore/gronx"
	ccxt "github.com/ccxt/ccxt/go/v4"
)

func barsEnding(tf time.Duration, lastOpen time.Time, n int, last float64) []ccxt.OHLCV {
	out := make([]ccxt.OHLCV, n)
	for i := range out {
		c := 10.0
		if i == n-1 {
			c = last
		}
		out[i] = ccxt.OHLCV{Timestamp: lastOpen.Add(time.Duration(i-n+1) * tf).UnixMilli(), Open: c, High: c, Low: c, Close: c}
	}
	return out
}

func TestEvaluatePlanTrigger(t *testing.T) {
	now := time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)
	quarter := 15 * time.Minute
	open := now.Truncate(quarter)
	p := &Plan{Symbol: "SUI/THB", MaxTotalExec: 1, Trigger: &Trigger{Timeframe: "15m", Expression: "close > 50"}}
	for _, tc := range []struct {
		name        string
		lastOpen    time.Time
		judged, met bool
	}{
		{"forming bar is left out", open, true, false},
		{"just closed", open.Add(-quarter), true, true},
		{"an hour since it ended", open.Add(-quarter - 45*time.Minute), true, true},
		{"older than two bars and an hour", open.Add(-quarter - time.Hour), false, false},
	} {
		md := &stubMD{candles: barsEnding(quarter, tc.lastOpen, 40, 100)}
		j, err := EvaluatePlanTrigger(context.Background(), p, md, now)
		if err != nil || j.Judged != tc.judged || j.Met != tc.met {
			t.Errorf("%s: %+v, %v", tc.name, j, err)
		}
		if tc.met && j.BarMS != tc.lastOpen.UnixMilli() {
			t.Errorf("%s: bar %d", tc.name, j.BarMS)
		}
		// Without a total cap the newest bar of the answer is judged, open or not.
		plain := *p
		plain.MaxTotalExec = 0
		j, err = EvaluatePlanTrigger(context.Background(), &plain, md, now)
		if err != nil || !j.Met || j.BarMS != 0 {
			t.Errorf("%s uncapped: %+v, %v", tc.name, j, err)
		}
	}
}

// Every derived schedule is a valid one that first fires one minute after a bar of
// the venue's grid closes.
func TestCloseCron_FollowsTheVenueGrid(t *testing.T) {
	g := gronx.New()
	for tf := range ValidTimeframes {
		bar := TimeframeDuration(tf)
		ref := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC) // a Monday
		for _, off := range []time.Duration{0, 30 * time.Minute, 17 * time.Hour, 13*time.Hour + 30*time.Minute, 4*time.Minute + 24*time.Hour} {
			open := ref.Add(off)
			expr, err := CloseCron(tf, open)
			if err != nil || !g.IsValid(expr) {
				t.Fatalf("%s +%s: %q, %v", tf, off, expr, err)
			}
			for i := range 3 {
				closed := open.Add(time.Duration(i+1) * bar)
				// Twice after each close; a candle of a minute only once.
				after := []time.Duration{time.Minute, 4 * time.Minute}
				switch bar {
				case time.Minute:
					after = []time.Duration{0}
				case 5 * time.Minute:
					after[1] = 3 * time.Minute
				}
				ref := closed
				for _, d := range after {
					next, err := gronx.NextTickAfter(expr, ref, ref.Equal(closed))
					if err != nil || !next.Equal(closed.Add(d)) {
						t.Errorf("%s +%s: %q after %s = %s, want %s (%v)", tf, off, expr, ref, next, closed.Add(d), err)
					}
					ref = next
				}
			}
		}
	}
	if got, _ := CloseCron("1d", time.Date(2026, 3, 2, 17, 0, 0, 0, time.UTC)); got != "1,4 17 * * *" {
		t.Errorf("1d bars opening at 17:00 UTC: %q", got)
	}
}
