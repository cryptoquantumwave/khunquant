package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// conditionVenue trades SUI/USDT and has candles by symbol: one that is not listed
// cannot be read.
type conditionVenue struct {
	*receiptVenue
	bars  map[string][]ccxt.OHLCV
	asked []string
}

func (v *conditionVenue) FetchOHLCV(_ context.Context, symbol, _ string, _ *int64, _ int) ([]ccxt.OHLCV, error) {
	v.asked = append(v.asked, symbol)
	if b, ok := v.bars[symbol]; ok {
		return b, nil
	}
	return nil, errors.New("no candles for " + symbol)
}

// minuteBars is 40 one-minute bars that have ended, all closing at price.
func minuteBars(price float64) []ccxt.OHLCV {
	last := time.Now().Truncate(time.Minute).Add(-time.Minute)
	out := make([]ccxt.OHLCV, 40)
	for i := range out {
		out[i] = ccxt.OHLCV{Timestamp: last.Add(time.Duration(i-39) * time.Minute).UnixMilli(),
			Open: price, High: price, Low: price, Close: price}
	}
	return out
}

// The gate wakes the model only on what the condition's own market says, whatever
// the market of the order does, and never when that market cannot be read.
func TestDCAGate_JudgesTheConditionsMarket(t *testing.T) {
	low, high := minuteBars(1), minuteBars(9)
	for _, max := range []int{1, 0} {
		for _, tc := range []struct {
			name   string
			bars   map[string][]ccxt.OHLCV
			orders int
			fails  bool
		}{
			{"only the order's market is over", map[string][]ccxt.OHLCV{"SUI/USDT": high, "BTC/USDT": low}, 0, false},
			{"only the condition's market is over", map[string][]ccxt.OHLCV{"SUI/USDT": low, "BTC/USDT": high}, 1, false},
			{"the condition's market cannot be read", map[string][]ccxt.OHLCV{"SUI/USDT": high}, 0, true},
		} {
			const provider = "condition-gate"
			r := newReceiptRig(t, provider, max)
			v := &conditionVenue{receiptVenue: r.venue, bars: tc.bars}
			broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) { return v, nil })
			p, err := r.store.GetPlan(context.Background(), 1)
			if err != nil {
				t.Fatal(err)
			}
			p.Trigger = &dca.Trigger{Symbol: "BTC/USDT", Timeframe: "1m", Expression: "close > 5"}
			if err := r.store.UpdatePlan(context.Background(), p); err != nil {
				t.Fatal(err)
			}
			_, err = handleDCAAutoJob(context.Background(), r.job, r.cfg, r.store, r.cron, dcaGateDeps{jobs: r.jobs, pub: r.sink})
			if r.venue.orders != tc.orders || (r.model.result != nil) != (tc.orders > 0) {
				t.Errorf("max %d, %s: %d orders, model woken %v", max, tc.name, r.venue.orders, r.model.result != nil)
			}
			if tc.fails && err == nil {
				t.Errorf("max %d, %s: the job does not record it", max, tc.name)
			}
			for _, s := range v.asked {
				if s != "BTC/USDT" {
					t.Errorf("max %d, %s: candles of %s were read", max, tc.name, s)
				}
			}
		}
	}
}

// The due trigger watches the plan's own candles, so it leaves this gate alone.
func TestDCAPlanReader_AnotherMarketIsNotJudgedOnThePlans(t *testing.T) {
	plan := &dca.Plan{Symbol: "BTC/USDT", Trigger: &dca.Trigger{Timeframe: "1h", Expression: "close > 5"}}
	if dcaPerceptionPlan(plan).Gate.Unsupported {
		t.Error("the plan's own market is unsupported")
	}
	plan.Trigger.Symbol = "SUI/USDT"
	if !dcaPerceptionPlan(plan).Gate.Unsupported {
		t.Error("the condition would be judged on the plan's own market")
	}
}
