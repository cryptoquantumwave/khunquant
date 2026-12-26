package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// marketsMock answers candles by symbol: one that is not listed cannot be read.
type marketsMock struct {
	*oneShotMock
	bars    map[string][]ccxt.OHLCV
	markets map[string]ccxt.MarketInterface
	asked   []string
	symbols []string // of the orders
}

func (m *marketsMock) FetchOHLCV(_ context.Context, symbol, _ string, _ *int64, _ int) ([]ccxt.OHLCV, error) {
	m.asked = append(m.asked, symbol)
	b, ok := m.bars[symbol]
	if !ok {
		return nil, errors.New("no candles for " + symbol)
	}
	return b, nil
}

func (m *marketsMock) LoadMarkets(context.Context) (map[string]ccxt.MarketInterface, error) {
	if m.markets == nil {
		return nil, errors.New("not supported")
	}
	return m.markets, nil
}

func (m *marketsMock) CreateOrder(ctx context.Context, symbol, orderType, side string, amount float64, price *float64, params map[string]any) (ccxt.Order, error) {
	m.symbols = append(m.symbols, symbol)
	return m.oneShotMock.CreateOrder(ctx, symbol, orderType, side, amount, price, params)
}

type conditionFix struct {
	*oneShotFix
	md *marketsMock
}

// newConditionFix is an exchange with BTC/THB and SUI/THB, both with RSI near 50.
func newConditionFix(t *testing.T, provider string) *conditionFix {
	t.Helper()
	f := &conditionFix{oneShotFix: newOneShotFix(t, provider)}
	f.md = &marketsMock{oneShotMock: f.mock, bars: map[string][]ccxt.OHLCV{},
		markets: map[string]ccxt.MarketInterface{"BTC/THB": {}, "SUI/THB": {}}}
	broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) { return f.md, nil })
	t.Cleanup(func() { broker.RegisterFactory(provider, nil) })
	f.close("BTC/THB")
	f.close("SUI/THB")
	return f
}

// close gives symbol candles whose last bar closed just before now.
func (f *conditionFix) close(symbol string, tail ...float64) {
	f.md.bars[symbol] = bars15m(f.now.Truncate(15*time.Minute).Add(-15*time.Minute), tail...)
}

// nextBarOf moves on one bar, closing BTC and SUI with the given tails.
func (f *conditionFix) nextBarOf(btc, sui []float64) {
	f.now = f.now.Add(15 * time.Minute)
	f.close("BTC/THB", btc...)
	f.close("SUI/THB", sui...)
}

// btcOnSUI is "when SUI's RSI is 70 or more, sell 300 THB of BTC", max times (0: no cap).
func btcOnSUI(provider string, max int) map[string]any {
	args := oneShotArgs(provider, max)
	args["symbol"] = "BTC/THB"
	args["trigger"].(map[string]any)["symbol"] = "SUI/THB"
	if max == 0 {
		delete(args, "guardrails")
	}
	return args
}

func (f *conditionFix) made(t *testing.T, args map[string]any) *dca.Plan {
	t.Helper()
	f.create(t, args)
	args["confirm"] = true
	res := f.create(t, args)
	plans, err := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans = %v, %v: %s", plans, err, res.ForLLM)
	}
	delete(args, "confirm")
	return &plans[0]
}

func (f *conditionFix) update(args map[string]any) *ToolResult {
	return NewUpdateDCAPlanTool(f.store, f.cron).Execute(testCtx(), args)
}

func TestConditionMarket_JudgedOnTheNamedMarketAndOrderedOnThePlans(t *testing.T) {
	for _, max := range []int{1, 0} {
		f := newConditionFix(t, "cond-named")
		id := f.made(t, btcOnSUI("cond-named", max)).ID

		f.nextBarOf(rsiOver, nil)
		f.md.asked = nil
		if res := f.run(id); res.IsError || f.mock.orders != 0 {
			t.Fatalf("max %d: BTC over the line and SUI not: %d orders, %s", max, f.mock.orders, res.ForLLM)
		}
		for _, s := range f.md.asked {
			if s != "SUI/THB" {
				t.Errorf("max %d: candles of %s were read", max, s)
			}
		}
		f.nextBarOf(nil, rsiOver)
		if res := f.run(id); res.IsError || f.mock.orders != 1 || f.md.symbols[0] != "BTC/THB" {
			t.Fatalf("max %d: SUI over the line: orders on %v, %s", max, f.md.symbols, res.ForLLM)
		}
		if max == 1 {
			f.assertOff(t, id)
		}
	}
}

// One execution for one candle of the condition's market.
func TestConditionMarket_OncePerCandle(t *testing.T) {
	f := newConditionFix(t, "cond-once")
	f.close("SUI/THB", rsiOver...)
	id := f.made(t, btcOnSUI("cond-once", 3)).ID
	f.run(id)
	f.now = f.now.Add(3 * time.Minute)
	f.run(id)
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d", f.mock.orders)
	}
}

func TestConditionMarket_UnreadableMarketNeverTrades(t *testing.T) {
	for _, max := range []int{1, 0} {
		f := newConditionFix(t, "cond-unreadable")
		id := f.made(t, btcOnSUI("cond-unreadable", max)).ID
		f.nextBarOf(rsiOver, rsiOver)
		delete(f.md.bars, "SUI/THB")
		f.md.asked = nil
		if res := f.run(id); !res.IsError || f.mock.orders != 0 {
			t.Fatalf("max %d: %d orders, %s", max, f.mock.orders, res.ForLLM)
		}
		if strings.Contains(strings.Join(f.md.asked, " "), "BTC/THB") {
			t.Errorf("max %d: fell back to the order's market: %v", max, f.md.asked)
		}
	}
}

func TestConditionMarket_RefusedWhenThePlanIsMade(t *testing.T) {
	for _, max := range []int{1, 0} {
		for name, tc := range map[string]struct {
			edit func(*conditionFix, map[string]any)
			want string
		}{
			"not listed": {func(f *conditionFix, tr map[string]any) {
				tr["symbol"] = "SUI"
				f.close("SUI")
			}, "not a market of"},
			"not listed as active": {func(f *conditionFix, _ map[string]any) {
				off := false
				f.md.markets["SUI/THB"] = ccxt.MarketInterface{Active: &off}
			}, "not trading"},
			"no candles": {func(f *conditionFix, _ map[string]any) { delete(f.md.bars, "SUI/THB") }, "no candles for SUI/THB"},
			"no market list and no candles": {func(f *conditionFix, _ map[string]any) {
				f.md.markets = nil
				delete(f.md.bars, "SUI/THB")
			}, "no candles for SUI/THB"},
			"too few candles": {func(f *conditionFix, _ map[string]any) {
				f.md.bars["SUI/THB"] = f.md.bars["SUI/THB"][30:]
			}, "insufficient candle data"},
			"a contract":   {func(_ *conditionFix, tr map[string]any) { tr["symbol"] = "SUI/USDT:USDT" }, "contract"},
			"not a string": {func(_ *conditionFix, tr map[string]any) { tr["symbol"] = []any{"SUI/THB"} }, "trigger.symbol"},
			"on an indicator": {func(_ *conditionFix, tr map[string]any) {
				delete(tr, "symbol")
				tr["indicators"].([]any)[0].(map[string]any)["symbol"] = "SUI/THB"
			}, "trigger.symbol"},
		} {
			f := newConditionFix(t, "cond-refused")
			args := btcOnSUI("cond-refused", max)
			tc.edit(f, args["trigger"].(map[string]any))
			res := f.create(t, args)
			if !res.IsError || !strings.Contains(res.ForLLM, tc.want) {
				t.Errorf("max %d, %s: %s", max, name, res.ForLLM)
			}
			f.assertNoPlan(t)
		}
	}
	// An exchange that lists no markets is asked for candles only.
	f := newConditionFix(t, "cond-unlisted")
	f.md.markets = nil
	f.made(t, btcOnSUI("cond-unlisted", 1))
}

func TestConditionMarket_ThePlansOwnMarketIsTheDefault(t *testing.T) {
	f := newConditionFix(t, "cond-own")
	args := btcOnSUI("cond-own", 1)
	args["trigger"].(map[string]any)["symbol"] = "BTC/THB"
	p := f.made(t, args)
	if p.Trigger.Symbol != "" || p.ConditionSymbol() != "BTC/THB" {
		t.Errorf("trigger = %+v", p.Trigger)
	}
}

func TestConditionMarket_ScheduleFollowsItsCandles(t *testing.T) {
	f := newConditionFix(t, "cond-grid")
	daily := func(hour int) []ccxt.OHLCV {
		out := bars15m(f.now)
		for i := range out {
			out[i].Timestamp = time.Date(2026, 3, 10, hour, 0, 0, 0, time.UTC).AddDate(0, 0, i-len(out)+1).UnixMilli()
		}
		return out
	}
	f.md.bars["BTC/THB"], f.md.bars["SUI/THB"] = daily(5), daily(17)
	args := btcOnSUI("cond-grid", 1)
	args["trigger"].(map[string]any)["timeframe"] = "1d"
	p := f.made(t, args)
	if p.FrequencyExpr != "1,4 17 * * *" {
		t.Fatalf("schedule = %q", p.FrequencyExpr)
	}
	// Changing only the market moves the schedule with it.
	args["trigger"].(map[string]any)["symbol"] = "BTC/THB"
	up := map[string]any{"plan_id": float64(p.ID), "trigger": args["trigger"]}
	if res := f.update(up); !strings.Contains(res.ForUser, "PREVIEW") || !strings.Contains(res.ForUser, "of BTC/THB on 1d candles") {
		t.Fatalf("a change of market needs the owner's yes: %s", res.ForLLM)
	}
	up["confirm"] = true
	res := f.update(up)
	if got := getDCAPlan(t, f.store, p.ID); res.IsError || got.FrequencyExpr != "1,4 5 * * *" || got.ConditionSymbol() != "BTC/THB" {
		t.Errorf("schedule = %q, trigger %+v: %s", got.FrequencyExpr, got.Trigger, res.ForLLM)
	}
}

// A yes to one market is not a yes to another.
func TestConditionMarket_ConfirmIsForTheMarketShown(t *testing.T) {
	f := newConditionFix(t, "cond-confirm")
	args := btcOnSUI("cond-confirm", 1)
	f.create(t, args)
	delete(args["trigger"].(map[string]any), "symbol")
	args["confirm"] = true
	if res := f.create(t, args); !strings.Contains(res.ForUser, "not accepted") {
		t.Fatalf("result: %s", res.ForLLM)
	}
	f.assertNoPlan(t)
}

// A new trigger replaces all of the old one: leaving the market out must not move
// the condition to the order's market unnoticed.
func TestConditionMarket_UpdateMustSayTheMarket(t *testing.T) {
	f := newConditionFix(t, "cond-update")
	p := f.made(t, btcOnSUI("cond-update", 0))
	trig := btcOnSUI("cond-update", 0)["trigger"].(map[string]any)
	trig["expression"] = "rsi14 >= 80"
	delete(trig, "symbol")
	res := f.update(map[string]any{"plan_id": float64(p.ID), "trigger": trig})
	if got := getDCAPlan(t, f.store, p.ID); !res.IsError || !strings.Contains(res.ForLLM, "SUI/THB") || got.Trigger.Expression != "rsi14 >= 70" {
		t.Fatalf("trigger %+v: %s", got.Trigger, res.ForLLM)
	}
	trig["symbol"] = "SUI"
	if res := f.update(map[string]any{"plan_id": float64(p.ID), "trigger": trig}); !res.IsError {
		t.Fatalf("an unknown market was accepted: %s", res.ForLLM)
	}
	trig["symbol"] = "SUI/THB"
	res = f.update(map[string]any{"plan_id": float64(p.ID), "trigger": trig})
	if got := getDCAPlan(t, f.store, p.ID); res.IsError || got.Trigger.Expression != "rsi14 >= 80" || got.ConditionSymbol() != "SUI/THB" {
		t.Fatalf("trigger %+v: %s", got.Trigger, res.ForLLM)
	}
	if !strings.Contains(res.ForUser, "RSI(14) of SUI/THB on 15m candles") {
		t.Errorf("result: %s", res.ForUser)
	}
}

func TestConditionMarket_EveryViewNamesIt(t *testing.T) {
	const want = "rsi14 >= 70, where rsi14 = RSI(14) of SUI/THB on 15m candles"
	f := newConditionFix(t, "cond-views")
	args := btcOnSUI("cond-views", 1)
	preview := f.create(t, args)
	if !strings.Contains(preview.ForUser, "Condition:  "+want) || !strings.Contains(preview.ForUser, "NOT true (SUI/THB candle closed") {
		t.Errorf("preview:\n%s", preview.ForUser)
	}
	args["confirm"] = true
	views := map[string]string{"create": f.create(t, args).ForUser}
	views["list"] = NewListDCAPlansTool(f.store).Execute(testCtx(), nil).ForUser
	views["summary"] = NewGetDCASummaryTool(f.cfg, f.store).Execute(testCtx(), map[string]any{"plan_id": float64(1)}).ForUser
	for name, got := range views {
		if !strings.Contains(got, want) {
			t.Errorf("%s:\n%s", name, got)
		}
	}
	f.run(1)
	history := NewGetDCAHistoryTool(f.store).Execute(testCtx(), map[string]any{"plan_id": float64(1)}).ForUser
	if !strings.Contains(history, "trigger condition not met: "+want) {
		t.Errorf("history:\n%s", history)
	}
}

func TestConditionText(t *testing.T) {
	rsi := dca.IndicatorSpec{Alias: "rsi14", Kind: "rsi", Params: map[string]any{"period": float64(14)}}
	bb := dca.IndicatorSpec{Alias: "bb", Kind: "bb"}
	for _, tc := range []struct {
		trig   dca.Trigger
		en, th string
	}{
		{dca.Trigger{Timeframe: "15m", Expression: "rsi14 > 1", Indicators: []dca.IndicatorSpec{rsi}},
			"rsi14 > 1, where rsi14 = RSI(14) of BTC/THB on 15m candles",
			"rsi14 > 1 โดย rsi14 = RSI(14) ของ BTC/THB บนแท่ง 15m"},
		{dca.Trigger{Symbol: "SUI/THB", Timeframe: "1h", Expression: "close > 5"},
			"close > 5, all values of SUI/THB on 1h candles",
			"close > 5 ทุกค่าของ SUI/THB บนแท่ง 1h"},
		{dca.Trigger{Symbol: "SUI/THB", Timeframe: "1h", Expression: "close < bb.lower and rsi14 < 40", Indicators: []dca.IndicatorSpec{bb, rsi}},
			"close < bb.lower and rsi14 < 40, where bb = BB, rsi14 = RSI(14), all values of SUI/THB on 1h candles",
			"close < bb.lower and rsi14 < 40 โดย bb = BB, rsi14 = RSI(14) ทุกค่าของ SUI/THB บนแท่ง 1h"},
	} {
		p := &dca.Plan{Symbol: "BTC/THB", Trigger: &tc.trig}
		if got := dcaConditionText(p, false); got != tc.en {
			t.Errorf("en: %s", got)
		}
		if got := dcaConditionText(p, true); got != tc.th {
			t.Errorf("th: %s", got)
		}
	}
}
