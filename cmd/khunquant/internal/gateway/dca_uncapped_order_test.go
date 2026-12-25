package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// loggingVenue writes down every call that reaches the exchange. create and read
// are its answers to a placement and to reading that order back.
type loggingVenue struct {
	*receiptVenue
	calls        []string
	create, read ccxt.Order
}

func (v *loggingVenue) logf(format string, args ...any) {
	v.calls = append(v.calls, fmt.Sprintf(format, args...))
}

func (v *loggingVenue) FetchTicker(ctx context.Context, symbol string) (ccxt.Ticker, error) {
	v.logf("ticker %s", symbol)
	return v.receiptVenue.FetchTicker(ctx, symbol)
}

func (v *loggingVenue) FetchOHLCV(ctx context.Context, symbol, tf string, since *int64, limit int) ([]ccxt.OHLCV, error) {
	v.logf("candles %s %s", symbol, tf)
	return v.receiptVenue.FetchOHLCV(ctx, symbol, tf, since, limit)
}

func (v *loggingVenue) CreateOrder(_ context.Context, symbol, typ, side string, amount float64, price *float64, _ map[string]any) (ccxt.Order, error) {
	v.logf("create %s %s %s %g %v", symbol, typ, side, amount, price)
	return v.create, v.orderErr
}

func (v *loggingVenue) CancelOrder(_ context.Context, id, _ string) (ccxt.Order, error) {
	v.logf("cancel %s", id)
	return ccxt.Order{}, nil
}

func (v *loggingVenue) FetchOrder(_ context.Context, id, _ string) (ccxt.Order, error) {
	v.logf("read %s", id)
	return v.read, nil
}

func venueOrder(status string, filled float64) ccxt.Order {
	id := "ord-9"
	o := ccxt.Order{Id: &id, Status: &status}
	if filled >= 0 {
		o.Filled = &filled
	}
	return o
}

// What a plan without a total cap asks of the exchange, and what it writes down, in
// two scheduled runs. It holds when, whether, how much and how such a plan orders,
// whoever words the result; and it takes no claim.
func TestDCAUncapped_WhatItOrders(t *testing.T) {
	const sell = "ticker SUI/USDT, ticker SUI/USDT, create SUI/USDT market sell 12.5 <nil>"
	const readBack = ", read ord-9, read ord-9, read ord-9"
	twice := func(s string) string { return s + ", " + s }
	for name, tc := range map[string]struct {
		create, read ccxt.Order
		set          func(*receiptRig)
		plan         func(*dca.Plan)
		calls, rows  string
		counted      int
	}{
		"filled":                   {create: venueOrder("closed", 12.5), calls: twice(sell), rows: "completed completed", counted: 2},
		"filled on read-back":      {create: venueOrder("open", -1), read: venueOrder("closed", 12.5), calls: twice(sell + ", read ord-9"), rows: "completed completed", counted: 2},
		"stays open":               {create: venueOrder("open", 0), read: venueOrder("open", 0), calls: twice(sell + readBack), rows: "pending pending", counted: 2},
		"ended empty":              {create: venueOrder("canceled", 0), calls: twice(sell), rows: "failed failed"},
		"ended, fill not reported": {create: venueOrder("canceled", -1), calls: twice(sell), rows: "failed failed"},
		"refused": {set: func(r *receiptRig) { r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds"} },
			calls: twice(sell), rows: "failed failed"},
		"over the USD limit": {set: func(r *receiptRig) { r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1 },
			calls: twice("ticker SUI/USDT, ticker SUI/USDT"), rows: "skipped skipped"},
		"paper": {set: func(r *receiptRig) { r.cfg.TradingRisk.PaperTradingMode = true },
			calls: twice("ticker SUI/USDT, ticker SUI/USDT"), rows: "skipped skipped"},
		"once a day": {create: venueOrder("closed", 12.5), plan: func(p *dca.Plan) { p.ExecPeriod, p.MaxExecPerPeriod = "day", 1 },
			calls: sell, rows: "completed", counted: 1},
		"condition met": {create: venueOrder("closed", 12.5), plan: func(p *dca.Plan) {
			p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close > 5"}
		}, calls: twice("candles SUI/USDT 15m, candles SUI/USDT 15m, " + sell), rows: "completed completed", counted: 2},
		"condition not met": {plan: func(p *dca.Plan) {
			p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close < 5"}
		}, calls: "candles SUI/USDT 15m, candles SUI/USDT 15m"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			r := newReceiptRig(t, "uncapped-orders", 0)
			r.venue.ohlcv = risingBars(40)
			v := &loggingVenue{receiptVenue: r.venue, create: tc.create, read: tc.read}
			broker.RegisterFactory("uncapped-orders", func(*config.Config) (broker.Provider, error) { return v, nil })
			if tc.set != nil {
				tc.set(r)
			}
			if tc.plan != nil {
				p, err := r.store.GetPlan(ctx, 1)
				if err != nil {
					t.Fatal(err)
				}
				tc.plan(p)
				if err := r.store.UpdatePlan(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			r.says(t, "done")
			r.tick(false)
			r.tick(false)
			if got := strings.Join(v.calls, ", "); got != tc.calls {
				t.Errorf("calls = %s\nwant    %s", got, tc.calls)
			}
			id := int64(1)
			execs, err := r.store.GetExecutions(ctx, dca.QueryFilter{PlanID: &id})
			if err != nil {
				t.Fatal(err)
			}
			var rows []string
			for _, e := range execs {
				rows = append(rows, e.Status)
			}
			if got := strings.Join(rows, " "); got != tc.rows {
				t.Errorf("rows = %q, want %q", got, tc.rows)
			}
			if n, err := r.store.CountExecutionsInPeriod(ctx, 1, "day"); err != nil || n != tc.counted {
				t.Errorf("counted toward the period limit = %d, %v, want %d", n, err, tc.counted)
			}
			if p, err := r.store.GetPlan(ctx, 1); err != nil || !p.Enabled || p.Done != 0 || p.FailStreak != 0 {
				t.Errorf("plan = %+v, %v", p, err)
			}
			if id, err := r.store.LastKeptClaim(ctx, 1); err != nil || id != 0 {
				t.Errorf("claim = %d, %v", id, err)
			}
		})
	}
}

// A lost answer is looked for, and never answered by a second order.
func TestDCAUncapped_ALostAnswerOrdersOnce(t *testing.T) {
	r := newReceiptRig(t, "uncapped-lost", 0)
	r.venue.orderErr = errors.New("connection reset")
	r.says(t, "done")
	r.tick(false)
	id := int64(1)
	execs, err := r.store.GetExecutions(context.Background(), dca.QueryFilter{PlanID: &id})
	if err != nil || r.venue.orders != 1 || len(execs) != 1 || execs[0].Status != "unknown" {
		t.Fatalf("orders = %d, rows = %+v, %v", r.venue.orders, execs, err)
	}
}
