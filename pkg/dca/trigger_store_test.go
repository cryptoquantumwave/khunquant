package dca

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

func rsiTrigger(symbol string) *Trigger {
	return &Trigger{Symbol: symbol, Timeframe: "15m", Lookback: 200, Expression: "rsi14 > 1",
		Indicators: []IndicatorSpec{{Alias: "rsi14", Kind: "rsi", Params: map[string]any{"period": float64(14)}}}}
}

// savedTrigger stores a plan on BTC/THB and returns its trigger as the database
// holds it and as it is read back.
func savedTrigger(t *testing.T, s *Store, name string, trig *Trigger) (string, *Plan) {
	t.Helper()
	now := time.Now()
	id, err := s.SavePlan(context.Background(), &Plan{Name: name, Provider: "x", Symbol: "BTC/THB", AmountPerOrder: 1,
		FrequencyExpr: "* * * * *", Enabled: true, StartDate: now, CreatedAt: now, UpdatedAt: now, Trigger: trig})
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT trigger FROM dca_plans WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	p, err := s.GetPlan(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return raw, p
}

// oldTrigger is what a version without condition markets reads and writes back.
type oldTrigger struct {
	Timeframe  string          `json:"timeframe"`
	Lookback   int             `json:"lookback,omitempty"`
	Indicators []IndicatorSpec `json:"indicators,omitempty"`
	Expression string          `json:"expression"`
}

func risingBars() []ccxt.OHLCV {
	bars := make([]ccxt.OHLCV, 60)
	for i := range bars {
		c := float64(10 + i)
		bars[i] = ccxt.OHLCV{Timestamp: int64(i) * 60_000, Open: c, High: c, Low: c, Close: c, Volume: 1}
	}
	return bars
}

func TestStoredTrigger_OwnMarketIsStoredAsBefore(t *testing.T) {
	const before = `{"timeframe":"15m","lookback":200,"indicators":[{"alias":"rsi14","kind":"rsi","params":{"period":14}}],"expression":"rsi14 \u003e 1"}`
	s := newTestStore(t)
	for name, symbol := range map[string]string{"none": "", "own": "BTC/THB"} {
		raw, p := savedTrigger(t, s, name, rsiTrigger(symbol))
		if raw != before || !reflect.DeepEqual(p.Trigger, rsiTrigger("")) || p.ConditionSymbol() != "BTC/THB" {
			t.Errorf("%s: %s, %+v", name, raw, p.Trigger)
		}
	}
}

func TestStoredTrigger_AnotherMarketComesBackWhole(t *testing.T) {
	s := newTestStore(t)
	_, p := savedTrigger(t, s, "cross", rsiTrigger("SUI/THB"))
	for range 2 { // as created, and after an update that reads and writes it
		if !reflect.DeepEqual(p.Trigger, rsiTrigger("SUI/THB")) || p.ConditionSymbol() != "SUI/THB" || p.Symbol != "BTC/THB" {
			t.Fatalf("plan on %s: %+v", p.Symbol, p.Trigger)
		}
		if err := s.UpdatePlan(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		p, _ = s.GetPlan(context.Background(), p.ID)
	}
}

// A version that knows nothing of condition markets cannot judge such a plan at
// all, whatever the candles it is given, so it never trades on the wrong market.
// What it writes back stays untradable here too.
func TestStoredTrigger_AnOlderVersionCannotJudgeAnotherMarket(t *testing.T) {
	s := newTestStore(t)
	raw, _ := savedTrigger(t, s, "cross", rsiTrigger("SUI/THB"))
	var old oldTrigger
	if err := json.Unmarshal([]byte(raw), &old); err != nil {
		t.Fatalf("an older version drops a trigger it cannot parse and trades without one: %v", err)
	}
	read := &Trigger{Timeframe: old.Timeframe, Lookback: old.Lookback, Indicators: old.Indicators, Expression: old.Expression}
	if met, _, err := evaluateCandles(read, risingBars()); err == nil || met {
		t.Errorf("judged by an older version: met %v, %v", met, err)
	}
	if met, _, err := EvaluateTriggerOnCloses(read, make([]float64, 60)); err == nil || met {
		t.Errorf("judged on closes by an older version: met %v, %v", met, err)
	}
	back, _ := json.Marshal(old)
	p := &Plan{Symbol: "BTC/THB", Trigger: decodeTrigger(string(back))}
	assertNeverJudged(t, p)
}

func TestStoredTrigger_UnreadableNeverTrades(t *testing.T) {
	for _, raw := range []string{"{", `"rsi14 > 1"`, `{"timeframe":"15m","expression":7}`,
		`{"timeframe":"15m","expression":"close > 1","market":{}}`,
		`{"timeframe":"15m","expression":"close > 1","market":{"symbol":"SUI/THB"}}`,
		`{"timeframe":"15m","expression":"close > 1","market":{"expression":"close > 1"}}`,
	} {
		p := &Plan{Symbol: "BTC/THB", Trigger: decodeTrigger(raw)}
		if !p.Trigger.Unreadable() {
			t.Errorf("%s: %+v", raw, p.Trigger)
		}
		assertNeverJudged(t, p)
	}
}

func assertNeverJudged(t *testing.T, p *Plan) {
	t.Helper()
	if p.Trigger == nil {
		t.Fatal("a plan without a condition trades unconditionally")
	}
	for _, p.MaxTotalExec = range []int{0, 1} {
		j, err := EvaluatePlanTrigger(context.Background(), p, &stubMD{candles: risingBars()}, time.UnixMilli(60*60_000))
		if err == nil || j.Met || j.Judged || !strings.Contains(err.Error(), "does not trade") {
			t.Errorf("max %d: %+v, %v", p.MaxTotalExec, j, err)
		}
	}
}
