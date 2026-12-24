package tools

import (
	"context"
	"errors"
	"reflect"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// oneShotMock is the gate mock made safe for two runs at once.
type oneShotMock struct {
	*dcaGateMock
	mu sync.Mutex
}

func (m *oneShotMock) FetchTicker(ctx context.Context, symbol string) (ccxt.Ticker, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dcaGateMock.FetchTicker(ctx, symbol)
}

func (m *oneShotMock) CreateOrder(ctx context.Context, symbol, orderType, side string, amount float64, price *float64, params map[string]any) (ccxt.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dcaGateMock.CreateOrder(ctx, symbol, orderType, side, amount, price, params)
}

type oneShotFix struct {
	store *dca.Store
	mock  *oneShotMock
	cron  *cron.CronService
	cfg   *config.Config
	now   time.Time
}

// oneShotStart is one minute after a 15m bar closed.
var oneShotStart = time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)

func newOneShotFix(t *testing.T, provider string) *oneShotFix {
	t.Helper()
	f := &oneShotFix{
		store: newTestDCAStore(t), cron: newTestCronService(t), cfg: config.DefaultConfig(),
		mock: &oneShotMock{dcaGateMock: &dcaGateMock{id: provider, last: 24}},
	}
	broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) { return f.mock, nil })
	t.Cleanup(broker.ResetUSDRateCache)
	f.at(t, oneShotStart)
	f.store.SetClock(func() time.Time { return f.now })
	clear(dcaPreviews.m)
	prevCfg := armedConfig.Load()
	SetProposalConfig(f.cfg)
	t.Cleanup(func() { armedConfig.Store(prevCfg) })
	prev := dcaNow
	dcaNow = func() time.Time { return f.now }
	t.Cleanup(func() { dcaNow = prev })
	return f
}

func noSettleWait(t *testing.T) {
	t.Helper()
	prev := futuresOpenSettle
	futuresOpenSettle = testSettle
	t.Cleanup(func() { futuresOpenSettle = prev })
}

func (f *oneShotFix) at(_ *testing.T, now time.Time) { f.now = now }

// bars15m is 40 bars of 15 minutes, the last one opening at lastOpen. The closes
// before the given tail swing around 20, so RSI sits near 50.
func bars15m(lastOpen time.Time, tail ...float64) []ccxt.OHLCV {
	const n = 40
	out := make([]ccxt.OHLCV, n)
	for i := range out {
		c := 20.0 + float64(i%2)*0.2
		if j := i - (n - len(tail)); j >= 0 {
			c = tail[j]
		}
		open := lastOpen.Add(time.Duration(i-n+1) * 15 * time.Minute)
		out[i] = ccxt.OHLCV{Timestamp: open.UnixMilli(), Open: c, High: c, Low: c, Close: c, Volume: 1}
	}
	return out
}

// closedAt is the candle answer whose last bar closed just before now.
func (f *oneShotFix) closedAt(tail ...float64) {
	f.mock.candles = bars15m(f.now.Truncate(15*time.Minute).Add(-15*time.Minute), tail...)
}

func oneShotArgs(provider string, max int) map[string]any {
	return map[string]any{
		"plan_name": "SUI once " + provider, "provider": provider, "symbol": "SUI/THB", "side": "sell",
		"amount_per_order": float64(300),
		"trigger": map[string]any{
			"timeframe":  "15m",
			"indicators": []any{map[string]any{"alias": "rsi14", "kind": "rsi", "params": map[string]any{"period": float64(14)}}},
			"expression": "rsi14 >= 70",
		},
		"guardrails": map[string]any{"max_total_executions": float64(max)},
	}
}

func (f *oneShotFix) create(t *testing.T, args map[string]any) *ToolResult {
	t.Helper()
	return NewCreateDCAPlanTool(f.cfg, f.store, f.cron).Execute(testCtx(), args)
}

func (f *oneShotFix) confirmed(t *testing.T, provider string, max int) int64 {
	t.Helper()
	args := oneShotArgs(provider, max)
	f.create(t, args)
	args["confirm"] = true
	res := f.create(t, args)
	if res.IsError {
		t.Fatalf("create: %s", res.ForLLM)
	}
	plans, err := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if err != nil || len(plans) != 1 {
		t.Fatalf("plans = %v, %v", plans, err)
	}
	return plans[0].ID
}

func (f *oneShotFix) run(planID int64) *ToolResult {
	return NewExecuteDCAOrderTool(f.cfg, f.store).WithCron(f.cron).Execute(testCtx(), map[string]any{"plan_id": float64(planID)})
}

// nextBar moves to one minute after the next bar closes and runs the plan.
func (f *oneShotFix) nextBar(t *testing.T, planID int64, tail ...float64) *ToolResult {
	t.Helper()
	f.at(t, f.now.Add(15*time.Minute))
	f.closedAt(tail...)
	return f.run(planID)
}

var rsiOver = []float64{21, 22, 23, 24, 25, 26}

func (f *oneShotFix) assertOff(t *testing.T, planID int64) {
	t.Helper()
	p := getDCAPlan(t, f.store, planID)
	if p.Enabled {
		t.Error("the plan is still enabled")
	}
	if job := f.cron.GetJob(p.CronJobID); job == nil || job.Enabled {
		t.Errorf("the cron job is not stopped: %+v", job)
	}
}

func TestOneShot_PreviewThenSellOnce(t *testing.T) {
	f := newOneShotFix(t, "oneshot-e2e")
	f.closedAt()

	preview := f.create(t, oneShotArgs("oneshot-e2e", 1))
	if preview.IsError {
		t.Fatalf("preview: %s", preview.ForLLM)
	}
	for _, want := range []string{"nothing has been created", "WITHOUT asking", "SELL 300 THB", "SUI/THB", "oneshot-e2e",
		"rsi14 >= 70", "15m", "NOT true", "at most 1", "2026-04-10", "confirm=true"} {
		if !strings.Contains(preview.ForUser, want) {
			t.Errorf("preview lacks %q:\n%s", want, preview.ForUser)
		}
	}
	if plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{}); len(plans) != 0 {
		t.Fatalf("the preview created %d plans", len(plans))
	}
	if jobs := f.cron.ListJobs(true); len(jobs) != 0 {
		t.Fatalf("the preview scheduled %d jobs", len(jobs))
	}

	id := f.confirmed(t, "oneshot-e2e", 1)
	p := getDCAPlan(t, f.store, id)
	if p.FrequencyExpr != oneShot15m || p.Timezone != "UTC" {
		t.Errorf("schedule = %q %q", p.FrequencyExpr, p.Timezone)
	}
	if p.EndDate == nil || !p.EndDate.Equal(oneShotStart.AddDate(0, 0, 30)) {
		t.Errorf("end date = %v", p.EndDate)
	}

	if res := f.run(id); res.IsError || f.mock.orders != 0 {
		t.Fatalf("RSI below 70 must do nothing: %d orders, %s", f.mock.orders, res.ForLLM)
	}
	res := f.nextBar(t, id, rsiOver...)
	if res.IsError || f.mock.orders != 1 {
		t.Fatalf("expected one order, got %d: %s", f.mock.orders, res.ForLLM)
	}
	if f.mock.orderSide != "sell" || f.mock.orderType != "market" || f.mock.orderPrice != nil || math.Abs(f.mock.orderAmount*24-300) > 1e-9 {
		t.Errorf("order = %s %s %v %v", f.mock.orderType, f.mock.orderSide, f.mock.orderAmount, f.mock.orderPrice)
	}
	if !strings.Contains(res.ForUser, "1 of 1") || !strings.Contains(res.ForUser, "finished") {
		t.Errorf("result does not say the plan is finished:\n%s", res.ForUser)
	}
	f.assertOff(t, id)
	for range 3 {
		f.nextBar(t, id, rsiOver...)
	}
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d after later closes", f.mock.orders)
	}
}

func TestOneShot_ConcurrentRunsPlaceOneOrder(t *testing.T) {
	f := newOneShotFix(t, "oneshot-race")
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-race", 1)

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f.run(id)
		}()
	}
	close(start)
	wg.Wait()
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, want 1", f.mock.orders)
	}
}

func TestOneShot_UnknownOutcomeKeepsClaim(t *testing.T) {
	f := newOneShotFix(t, "oneshot-unknown")
	noSettleWait(t)
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-unknown", 1)
	f.mock.orderErr = errors.New("connection reset")

	if res := f.run(id); !res.IsError {
		t.Fatalf("expected an unknown outcome, got %s", res.ForUser)
	}
	f.assertOff(t, id)
	f.mock.orderErr = nil
	f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, want 1", f.mock.orders)
	}
}

func TestOneShot_RefusalRetriesAtNextBarAndStopsAfterThree(t *testing.T) {
	f := newOneShotFix(t, "oneshot-refused")
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-refused", 1)
	f.mock.orderErr = &ccxt.Error{Type: "InsufficientFunds", Message: "secret-detail"}

	f.run(id)
	if !getDCAPlan(t, f.store, id).Enabled {
		t.Fatal("a definite refusal must leave the plan on")
	}
	f.run(id) // the same bar: not retried
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, the same bar was retried", f.mock.orders)
	}
	f.nextBar(t, id, rsiOver...)
	res := f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 3 {
		t.Fatalf("orders = %d, want 3 attempts", f.mock.orders)
	}
	if !strings.Contains(res.ForLLM, "turned itself off after 3 failed attempts") || !strings.Contains(res.ForLLM, "not enough balance") {
		t.Errorf("result: %s", res.ForLLM)
	}
	if getDCAPlan(t, f.store, id).Enabled {
		t.Error("the plan is still on after 3 failures")
	}
	f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 3 {
		t.Fatalf("orders = %d after the plan turned off", f.mock.orders)
	}
}

func TestOneShot_EndedOrders(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		filled       *float64
		kept         bool
	}{
		{"partial fill counts", "canceled", dcaF64(5), true},
		{"nothing filled is released", "canceled", dcaF64(0), false},
		{"rejected is released", "rejected", nil, false},
		{"fill not reported is kept", "canceled", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "oneshot-end-" + strings.ReplaceAll(tc.name, " ", "-")
			f := newOneShotFix(t, name)
			noSettleWait(t)
			f.closedAt(rsiOver...)
			id := f.confirmed(t, name, 1)
			oid, st := "o1", tc.status
			f.mock.orderResp = &ccxt.Order{Id: &oid, Status: &st, Filled: tc.filled}
			f.run(id)
			f.mock.orderResp = nil
			f.nextBar(t, id, rsiOver...)
			want := 2
			if tc.kept {
				want = 1
			}
			if f.mock.orders != want {
				t.Fatalf("orders = %d, want %d", f.mock.orders, want)
			}
		})
	}
}

func TestOneShot_CapThreePlacesThree(t *testing.T) {
	f := newOneShotFix(t, "oneshot-three")
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-three", 3)
	f.run(id)
	f.run(id) // the same bar again
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, one bar was sold twice", f.mock.orders)
	}
	for range 5 {
		f.nextBar(t, id, rsiOver...)
	}
	if f.mock.orders != 3 {
		t.Fatalf("orders = %d, want 3", f.mock.orders)
	}
	f.assertOff(t, id)
}

func TestOneShot_ClosedBarsOnly(t *testing.T) {
	f := newOneShotFix(t, "oneshot-closed")
	f.closedAt()
	id := f.confirmed(t, "oneshot-closed", 1)

	// A spike in the forming bar: the last bar opened one minute ago.
	f.mock.candles = bars15m(f.now.Truncate(15*time.Minute), 32)
	f.run(id)
	if f.mock.orders != 0 {
		t.Fatal("an open bar placed an order")
	}
	// The newest closed bar ended three hours ago: not judged.
	f.mock.candles = bars15m(f.now.Truncate(15*time.Minute).Add(-3*time.Hour-15*time.Minute), rsiOver...)
	res := f.run(id)
	if f.mock.orders != 0 || res.IsError {
		t.Fatalf("a stale bar: %d orders, %s", f.mock.orders, res.ForLLM)
	}
	// A quiet pair: no bar after the one that closed 45 minutes ago.
	f.mock.candles = bars15m(f.now.Truncate(15*time.Minute).Add(-time.Hour), rsiOver...)
	f.run(id)
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, want the quiet pair judged", f.mock.orders)
	}
}

func TestOneShot_Paper(t *testing.T) {
	f := newOneShotFix(t, "oneshot-paper")
	f.cfg.TradingRisk.PaperTradingMode = true
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-paper", 1)
	res := f.run(id)
	if !strings.Contains(res.ForUser, "[paper]") || !strings.Contains(res.ForUser, "finished") {
		t.Errorf("result: %s", res.ForUser)
	}
	f.assertOff(t, id)
	f.cfg.TradingRisk.PaperTradingMode = false
	f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 0 {
		t.Fatalf("orders = %d", f.mock.orders)
	}
}

func TestOneShot_PreviewWhenAlreadyTrue(t *testing.T) {
	f := newOneShotFix(t, "oneshot-already")
	f.closedAt(rsiOver...)
	res := f.create(t, oneShotArgs("oneshot-already", 1))
	if !strings.Contains(res.ForUser, "ALREADY TRUE") || !strings.Contains(res.ForUser, "first check after you confirm") {
		t.Errorf("preview:\n%s", res.ForUser)
	}
}

func TestOneShot_CapArgumentRefused(t *testing.T) {
	f := newOneShotFix(t, "oneshot-args")
	f.closedAt()
	for _, v := range []any{float64(1.5), float64(-1), float64(0), float64(1001), math.NaN(), math.Inf(1), "1"} {
		args := oneShotArgs("oneshot-args", 1)
		args["confirm"] = true
		args["guardrails"] = map[string]any{"max_total_executions": v}
		if res := f.create(t, args); !res.IsError || !strings.Contains(res.ForLLM, "max_total_executions") {
			t.Errorf("%v: %+v", v, res)
		}
	}
}

func (f *oneShotFix) update(args map[string]any) *ToolResult {
	return NewUpdateDCAPlanTool(f.store, f.cron).Execute(testCtx(), args)
}

func capArg(n int) map[string]any { return map[string]any{"max_total_executions": float64(n)} }

func TestOneShot_UpdateFinishedPlan(t *testing.T) {
	f := newOneShotFix(t, "oneshot-again")
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-again", 1)
	f.run(id)

	res := f.update(map[string]any{"plan_id": float64(id), "enabled": true})
	if !res.IsError || !strings.Contains(res.ForLLM, "finished") {
		t.Fatalf("turning a finished plan on: %+v", res)
	}
	res = f.update(map[string]any{"plan_id": float64(id), "guardrails": capArg(2)})
	if res.IsError || !strings.Contains(res.ForUser, "still off") || getDCAPlan(t, f.store, id).Enabled {
		t.Fatalf("raising the cap alone: %+v", res)
	}
	res = f.update(map[string]any{"plan_id": float64(id), "enabled": true})
	if res.IsError || !strings.Contains(res.ForUser, "PREVIEW") || getDCAPlan(t, f.store, id).Enabled {
		t.Fatalf("turning it on again without a preview: %+v", res)
	}
	res = f.update(map[string]any{"plan_id": float64(id), "enabled": true, "confirm": true})
	if res.IsError {
		t.Fatalf("enable: %s", res.ForLLM)
	}
	p := getDCAPlan(t, f.store, id)
	if !p.Enabled || !f.cron.GetJob(p.CronJobID).Enabled {
		t.Fatal("the plan or its job is still off")
	}
	f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 2 {
		t.Fatalf("orders = %d, want 2", f.mock.orders)
	}
	f.assertOff(t, id)

	list := NewListDCAPlansTool(f.store).Execute(testCtx(), map[string]any{})
	hist := NewGetDCAHistoryTool(f.store).Execute(testCtx(), map[string]any{"plan_id": float64(id)})
	sum := NewGetDCASummaryTool(f.cfg, f.store).Execute(testCtx(), map[string]any{"plan_id": float64(id)})
	for _, out := range []string{list.ForUser, hist.ForUser, sum.ForUser} {
		if !strings.Contains(out, "2 of 2 done") {
			t.Errorf("no total in:\n%s", out)
		}
	}
}

// A cap added to a plan with history counts that history.
func TestOneShot_CapAddedToAPlanWithHistory(t *testing.T) {
	f := newOneShotFix(t, "oneshot-history")
	f.closedAt()
	args := oneShotArgs("oneshot-history", 1)
	delete(args, "guardrails")
	if res := f.create(t, args); res.IsError {
		t.Fatalf("create: %s", res.ForLLM)
	}
	plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	id := plans[0].ID
	if plans[0].EndDate != nil || plans[0].FrequencyExpr != "*/15 * * * *" {
		t.Fatalf("a plan with no cap changed: %+v", plans[0])
	}
	seedDCARow(t, f.store, id, "completed", "", f.now)
	seedDCARow(t, f.store, id, "unknown", "", f.now)
	seedDCARow(t, f.store, id, "failed", "", f.now)

	res := f.update(map[string]any{"plan_id": float64(id), "guardrails": capArg(2)})
	if !res.IsError || !strings.Contains(res.ForLLM, "max_total_executions=3") {
		t.Fatalf("cap at the history: %+v", res)
	}
	res = f.update(map[string]any{"plan_id": float64(id), "guardrails": capArg(3)})
	if res.IsError || !strings.Contains(res.ForUser, "PREVIEW") || getDCAPlan(t, f.store, id).MaxTotalExec != 0 {
		t.Fatalf("a cap on a triggered plan without a preview: %+v", res)
	}
	res = f.update(map[string]any{"plan_id": float64(id), "guardrails": capArg(3), "confirm": true})
	if res.IsError || !strings.Contains(res.ForUser, "2 of 3 done") || !strings.Contains(res.ForUser, "Expires") {
		t.Fatalf("cap above the history: %+v", res)
	}
	p := getDCAPlan(t, f.store, id)
	if p.FrequencyExpr != oneShot15m || p.EndDate == nil || f.cron.GetJob(p.CronJobID).Schedule.Expr != p.FrequencyExpr {
		t.Fatalf("plan = %+v", p)
	}
}

func TestOneShot_CoarseScheduleWarned(t *testing.T) {
	f := newOneShotFix(t, "oneshot-coarse")
	f.closedAt()
	args := oneShotArgs("oneshot-coarse", 1)
	args["schedule"] = map[string]any{"cron": "0 * * * *"}
	res := f.create(t, args)
	if !strings.Contains(res.ForUser, "a crossing between two checks is missed") || !strings.Contains(res.ForUser, "your schedule '0 * * * *'") {
		t.Errorf("preview:\n%s", res.ForUser)
	}
	args["schedule"] = map[string]any{"cron": "* * * * *"}
	if res = f.create(t, args); strings.Contains(res.ForUser, "is missed") {
		t.Errorf("preview:\n%s", res.ForUser)
	}
}

func TestOneShot_MandateRefused(t *testing.T) {
	e := newMandateE2E(t, false)
	res := e.createPlan(e.ownerCtx(), map[string]any{"guardrails": capArg(1), "mandate_max_per_run": 2000.0})
	if !res.IsError || !strings.Contains(res.ForLLM, "cannot have a mandate") || len(e.plans()) != 0 {
		t.Fatalf("create with both: %+v", res)
	}
	cards := e.tg.count()
	if res = e.createPlan(e.ownerCtx(), map[string]any{"guardrails": capArg(1)}); res.IsError {
		t.Fatalf("create capped: %s", res.ForLLM)
	}
	if e.tg.count() != cards {
		t.Fatal("a mandate card was sent for a capped plan")
	}
	id := e.plans()[0].ID
	up := NewUpdateDCAPlanTool(e.store, e.cron)
	res = up.Execute(e.ownerCtx(), map[string]any{"plan_id": float64(id), "propose_mandate": true})
	if !res.IsError || !strings.Contains(res.ForLLM, "cannot have a mandate") {
		t.Fatalf("asking for a mandate: %+v", res)
	}

	m := newMandateE2E(t, false)
	plan, _ := m.planWithMandate(nil)
	res = NewUpdateDCAPlanTool(m.store, m.cron).Execute(m.ownerCtx(), map[string]any{"plan_id": float64(plan.ID), "guardrails": capArg(1)})
	if !res.IsError || !strings.Contains(res.ForLLM, "cannot have a mandate") {
		t.Fatalf("capping a mandated plan: %+v", res)
	}
}

// An order still on the book may fill: the execution stays used.
func TestOneShot_PendingOrderKeepsClaim(t *testing.T) {
	f := newOneShotFix(t, "oneshot-pending")
	prev := dcaSleep
	dcaSleep = func(context.Context, time.Duration) {}
	t.Cleanup(func() { dcaSleep = prev })
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-pending", 1)
	oid, open := "o1", "open"
	f.mock.orderResp = &ccxt.Order{Id: &oid, Status: &open}
	f.mock.fetchResp = *f.mock.orderResp

	res := f.run(id)
	if res.IsError || !strings.Contains(res.ForUser, "PENDING") || !strings.Contains(res.ForUser, "1 of 1") {
		t.Fatalf("result: %+v", res)
	}
	if n := countRows(dcaRows(t, f.store, id), "pending", ""); n != 1 {
		t.Fatalf("pending rows = %d", n)
	}
	f.assertOff(t, id)
	f.nextBar(t, id, rsiOver...)
	if f.mock.orders != 1 {
		t.Fatalf("orders = %d, want 1", f.mock.orders)
	}
}

// A venue whose daily candles open at 17:00 UTC is checked just after that.
func TestOneShot_ScheduleFollowsTheVenueGrid(t *testing.T) {
	f := newOneShotFix(t, "oneshot-grid")
	f.mock.candles = []ccxt.OHLCV{{Timestamp: time.Date(2026, 3, 10, 17, 0, 0, 0, time.UTC).UnixMilli(), Close: 20}}
	args := oneShotArgs("oneshot-grid", 1)
	args["trigger"].(map[string]any)["timeframe"] = "1d"
	f.create(t, args)
	args["confirm"] = true
	if res := f.create(t, args); res.IsError {
		t.Fatalf("create: %s", res.ForLLM)
	}
	plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{})
	if plans[0].FrequencyExpr != "1,4 17 * * *" || plans[0].Timezone != "UTC" {
		t.Errorf("schedule = %q %q", plans[0].FrequencyExpr, plans[0].Timezone)
	}
}

const oneShot15m = "1,4,16,19,31,34,46,49 * * * *"

func (f *oneShotFix) assertNoPlan(t *testing.T) {
	t.Helper()
	if plans, _ := f.store.ListPlans(context.Background(), dca.QueryFilter{}); len(plans) != 0 {
		t.Fatalf("plans = %d, want none", len(plans))
	}
}

func chatCtx(sender, chat, turn string) context.Context {
	ctx := WithToolSender(WithToolOrigin(context.Background(), OriginRemote), sender)
	return WithTurnID(WithToolContext(ctx, "telegram", chat), turn)
}

func TestOneShot_ConfirmNeedsItsOwnPreview(t *testing.T) {
	f := newOneShotFix(t, "oneshot-confirm")
	f.closedAt()
	tool := NewCreateDCAPlanTool(f.cfg, f.store, f.cron)
	call := func(ctx context.Context, confirm bool, change func(map[string]any)) *ToolResult {
		args := oneShotArgs("oneshot-confirm", 1)
		if confirm {
			args["confirm"] = true
		}
		if change != nil {
			change(args)
		}
		return tool.Execute(ctx, args)
	}
	refused := func(res *ToolResult, why string) {
		t.Helper()
		if res.IsError || !strings.Contains(res.ForUser, "PREVIEW") || !strings.Contains(res.ForUser, why) {
			t.Errorf("want a preview saying %q, got %+v", why, res)
		}
		f.assertNoPlan(t)
	}
	none := "no preview of this exact order"
	refused(call(chatCtx("1", "a", "t1"), true, nil), none)
	// That call showed one. The same turn cannot agree to it.
	refused(call(chatCtx("1", "a", "t1"), true, nil), "same turn")
	refused(call(chatCtx("2", "a", "t2"), true, nil), none)
	refused(call(chatCtx("1", "b", "t2"), true, nil), none)
	refused(call(chatCtx("1", "a", "t2"), true, func(a map[string]any) { a["amount_per_order"] = 400.0 }), none)
	refused(call(chatCtx("1", "a", "t2"), true, func(a map[string]any) { a["end_date"] = "2026-03-20" }), none)
	f.at(t, f.now.Add(61*time.Minute))
	f.closedAt()
	refused(call(chatCtx("1", "a", "t3"), true, nil), none)

	if res := call(chatCtx("1", "a", "t4"), true, nil); res.IsError || !strings.Contains(res.ForUser, "created successfully") {
		t.Fatalf("confirm: %+v", res)
	}
	again := call(chatCtx("1", "a", "t5"), true, func(a map[string]any) { a["plan_name"] = "second" })
	if !strings.Contains(again.ForUser, "PREVIEW") {
		t.Fatalf("one preview confirmed two plans: %+v", again)
	}
}

func TestOneShot_PreviewWarnsWhenTheOrderCouldNotRun(t *testing.T) {
	f := newOneShotFix(t, "oneshot-warn")
	f.closedAt()
	preview := func() string { return f.create(t, oneShotArgs("oneshot-warn", 1)).ForUser }
	if out := preview(); strings.Contains(out, "WARNING") {
		t.Fatalf("unexpected warning:\n%s", out)
	}
	f.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 5
	f.cfg.TradingRisk.MaxOrderValueUSD = 6
	f.cfg.Tools.ExecuteDCAOrder.Enabled = false
	out := preview()
	for _, want := range []string{"max_dca_amount_per_order_usd 5.00", "max_order_value_usd 6.00", "execute_dca_order tool is turned off"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	f.cfg.Tools.ExecuteDCAOrder.Enabled = true
	// SUI/EUR: the mock has no rate for it.
	f.mock.strict = true
	f.mock.tickers = map[string]float64{"SUI/EUR": 2}
	args := oneShotArgs("oneshot-warn", 1)
	args["symbol"] = "SUI/EUR"
	if out := f.create(t, args).ForUser; !strings.Contains(out, "cannot determine the USD conversion rate") {
		t.Errorf("unknown value:\n%s", out)
	}
}

func TestOneShot_PreviewWarnsWithoutTradePermission(t *testing.T) {
	f := newOneShotFix(t, "binanceth")
	f.closedAt()
	f.cfg.Exchanges.BinanceTH = config.BinanceTHExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{
		{Name: "main", Permissions: []config.PermissionScope{config.ScopeMarketData}},
	}}
	args := oneShotArgs("binanceth", 1)
	args["account"] = "main"
	if out := f.create(t, args).ForUser; !strings.Contains(out, "WARNING") || !strings.Contains(out, "permission") {
		t.Errorf("preview:\n%s", out)
	}
}

func TestOneShot_PaperPreviewSaysSimulated(t *testing.T) {
	f := newOneShotFix(t, "oneshot-paper-preview")
	f.cfg.TradingRisk.PaperTradingMode = true
	f.closedAt()
	out := f.create(t, oneShotArgs("oneshot-paper-preview", 1)).ForUser
	if strings.Contains(out, "REAL") || !strings.Contains(out, "only be simulated") {
		t.Errorf("preview:\n%s", out)
	}
}

// An update that changes what an enabled one-shot would do needs the owner's
// agreement; one that only narrows it does not.
func TestOneShot_UpdatePreview(t *testing.T) {
	f := newOneShotFix(t, "oneshot-update")
	f.closedAt()
	id := f.confirmed(t, "oneshot-update", 2)
	before := *getDCAPlan(t, f.store, id)
	trig := func(expr string) map[string]any {
		tr := oneShotArgs("oneshot-update", 1)["trigger"].(map[string]any)
		tr["expression"] = expr
		return tr
	}
	for name, change := range map[string]map[string]any{
		"trigger":         {"trigger": trig("rsi14 >= 60")},
		"trigger removed": {"trigger": map[string]any{}},
		"side":            {"side": "buy"},
		"larger amount":   {"amount_per_order": 400.0},
		"unit":            {"amount_unit": "base"},
		"higher cap":      {"guardrails": capArg(3)},
		"later end":       {"end_date": "2027-01-01"},
		"no end":          {"end_date": "none"},
	} {
		change["plan_id"] = float64(id)
		res := f.update(change)
		if res.IsError || !strings.Contains(res.ForUser, "PREVIEW") || !strings.Contains(res.ForUser, "nothing has been changed") {
			t.Errorf("%s: %+v", name, res)
		}
		after := *getDCAPlan(t, f.store, id)
		after.UpdatedAt = before.UpdatedAt
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("%s changed the plan: %+v", name, after)
		}
	}
	for name, change := range map[string]map[string]any{
		"lower amount": {"amount_per_order": 200.0},
		"lower cap":    {"guardrails": capArg(1)},
		"earlier end":  {"end_date": "2026-03-20"},
		"turn off":     {"enabled": false},
	} {
		change["plan_id"] = float64(id)
		if res := f.update(change); res.IsError || strings.Contains(res.ForUser, "PREVIEW") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	// The plan is off now: editing it needs no preview, turning it on does.
	if res := f.update(map[string]any{"plan_id": float64(id), "trigger": trig("rsi14 >= 65")}); strings.Contains(res.ForUser, "PREVIEW") {
		t.Errorf("editing a plan that is off: %+v", res)
	}
	on := map[string]any{"plan_id": float64(id), "enabled": true, "confirm": true}
	if res := f.update(on); !strings.Contains(res.ForUser, "PREVIEW") || getDCAPlan(t, f.store, id).Enabled {
		t.Fatalf("on without a preview: %+v", res)
	}
	if res := f.update(on); res.IsError || !getDCAPlan(t, f.store, id).Enabled {
		t.Fatalf("confirm: %+v", res)
	}
}

// The model is told the system will report a run only when a receipt was stored.
func TestOneShot_NoReceiptNoteWhenTheRecordFails(t *testing.T) {
	f := newOneShotFix(t, "oneshot-unsaved")
	noSettleWait(t)
	noDCABackoff(t)
	f.closedAt(rsiOver...)
	id := f.confirmed(t, "oneshot-unsaved", 1)
	f.mock.orderErr = errors.New("connection reset")
	prev := dcaSaveExecutionTx
	dcaSaveExecutionTx = func(context.Context, *dca.Store, *dca.Execution, *dca.StatsDelta) (int64, error) {
		return 0, errors.New("disk full")
	}
	t.Cleanup(func() { dcaSaveExecutionTx = prev })
	ctx := WithAutomationScope(WithToolOrigin(context.Background(), OriginCron), AutomationScope{JobName: "dca:1:x", DCAPlanID: id})
	res := NewExecuteDCAOrderTool(f.cfg, f.store).Execute(ctx, map[string]any{"plan_id": float64(id)})
	if f.mock.orders != 1 || strings.Contains(res.ForLLM, receiptNote) {
		t.Fatalf("orders = %d: %s", f.mock.orders, res.ForLLM)
	}
}
