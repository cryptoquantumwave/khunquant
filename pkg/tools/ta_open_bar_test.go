package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/ta"
)

// The newest bar an exchange returns is usually still running. Its indicator values are not
// final, so the result says so and gives those of the last closed bar.
func TestCalculateIndicators_OpenBar(t *testing.T) {
	now := time.Date(2026, 12, 25, 14, 7, 0, 0, time.UTC)
	broker.SetClock(func() time.Time { return now })
	t.Cleanup(func() { broker.SetClock(nil) })

	venue := &mockMarketProvider{} // one instance: the broker keeps the first it is given
	broker.RegisterFactory("bar-test-venue", func(*config.Config) (broker.Provider, error) { return venue, nil })

	// run returns the answer for so many bars of 5 minutes, the last of which opened
	// at open.
	run := func(t *testing.T, open time.Time, bars int, args map[string]any) (string, []float64) {
		t.Helper()
		var closes []float64
		candles := make([]ccxt.OHLCV, bars)
		for i := range candles {
			c := 100 + 5*math.Sin(float64(i)/3)
			at := open.Add(-time.Duration(bars-1-i) * 5 * time.Minute)
			candles[i] = ccxt.OHLCV{Timestamp: at.UnixMilli(), Open: c, High: c + 1, Low: c - 1, Close: c, Volume: 10}
			closes = append(closes, c)
		}
		venue.ohlcv = candles
		all := map[string]any{"provider": "bar-test-venue", "symbol": "BTC/USDT", "timeframe": "5m"}
		for k, v := range args {
			all[k] = v
		}
		res := NewCalculateIndicatorsTool(&config.Config{}).Execute(context.Background(), all)
		if res.IsError {
			t.Fatal(res.ForLLM)
		}
		return res.ForLLM, closes
	}

	t.Run("open", func(t *testing.T) {
		out, closes := run(t, now.Add(-2*time.Minute), 60, nil)
		if want := "The last bar opened at 2026-12-25 14:05 UTC and is still open until 14:10 UTC"; !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
		closed := ta.RSI(closes[:len(closes)-1], 14)
		live := ta.RSI(closes, 14)
		want := fmt.Sprintf("%.6g  (last closed bar: %.6g)", live[len(live)-1], closed[len(closed)-1])
		rows := 0
		for _, l := range strings.Split(out, "\n") {
			name, _, ok := strings.Cut(l, ": ")
			if !ok || strings.HasPrefix(l, "Technical") || strings.HasPrefix(l, "The last") {
				continue
			}
			rows++
			if !strings.Contains(l, "(last closed bar: ") {
				t.Errorf("%s has no closed value: %q", name, l)
			}
			if name == "RSI(14)" && !strings.HasSuffix(l, want) {
				t.Errorf("RSI line %q, want it to end with %q", l, want)
			}
		}
		if rows != 15 {
			t.Errorf("%d rows, want 15:\n%s", rows, out)
		}
	})
	t.Run("closed", func(t *testing.T) {
		out, _ := run(t, now.Add(-7*time.Minute), 60, nil) // 14:00 to 14:05
		if strings.Contains(out, "open") || strings.Contains(out, "closed") {
			t.Errorf("a closed bar is called open:\n%s", out)
		}
	})
	t.Run("the only value is the open bar's", func(t *testing.T) {
		out, _ := run(t, now, 20, map[string]any{"indicators": []any{"SMA"}})
		if !strings.Contains(out, "(last closed bar: insufficient data)") || !strings.Contains(out, "SMA(50):  insufficient data\n") {
			t.Errorf("got:\n%s", out)
		}
	})
}

func TestBarLengths_CoverEveryTimeframe(t *testing.T) {
	for tf := range validTimeframes {
		if barLengths[tf] <= 0 {
			t.Errorf("no length for %s", tf)
		}
	}
}
