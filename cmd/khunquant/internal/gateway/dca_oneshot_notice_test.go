package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

type receiptVenue struct {
	alertTestProvider
	orders   int
	orderErr error
}

func (v *receiptVenue) CreateOrder(_ context.Context, _, _, _ string, amount float64, _ *float64, _ map[string]any) (ccxt.Order, error) {
	v.orders++
	if v.orderErr != nil {
		return ccxt.Order{}, v.orderErr
	}
	id, status := "ord-9", "closed"
	return ccxt.Order{Id: &id, Status: &status, Filled: &amount}, nil
}

func (v *receiptVenue) CancelOrder(context.Context, string, string) (ccxt.Order, error) {
	return ccxt.Order{}, nil
}
func (v *receiptVenue) FetchOrder(context.Context, string, string) (ccxt.Order, error) {
	return ccxt.Order{}, nil
}
func (v *receiptVenue) FetchOpenOrders(context.Context, string) ([]ccxt.Order, error) {
	return nil, nil
}
func (v *receiptVenue) FetchClosedOrders(context.Context, string, *int64, int) ([]ccxt.Order, error) {
	return nil, nil
}
func (v *receiptVenue) FetchMyTrades(context.Context, string, *int64, int) ([]ccxt.Trade, error) {
	return nil, nil
}

// dyingModel runs the plan and then fails, as a model call that dies after the
// tool placed the order does.
type dyingModel struct {
	tool   *tools.ExecuteDCAOrderTool
	planID int64
	result *tools.ToolResult
}

func (m *dyingModel) ProcessDirectWithChannel(ctx context.Context, _, _, _, _ string, _ bool) (string, error) {
	m.result = m.tool.Execute(ctx, map[string]any{"plan_id": float64(m.planID)})
	return "", errors.New("model unreachable")
}

func (m *dyingModel) PublishResponseIfNeeded(context.Context, string, string, string, string) {}

type receiptRig struct {
	cfg   *config.Config
	store *dca.Store
	jobs  *cron.CronService
	job   *cron.CronJob
	venue *receiptVenue
	model *dyingModel
	cron  *tools.CronTool
	dir   string // the workspace
	sink  *noticeSink

	copies *sentCopies
}

func newReceiptRig(t *testing.T, provider string, max int) *receiptRig {
	t.Helper()
	ownOrderLimiter(t)
	tools.SetKillFlag(nil) // an earlier test's gateway may have left its own armed
	ctx := context.Background()
	ws := t.TempDir()
	r := &receiptRig{cfg: config.DefaultConfig(), sink: &noticeSink{}, venue: &receiptVenue{}, dir: ws}
	r.venue.tickerPrice = 24
	broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) { return r.venue, nil })
	t.Cleanup(func() { broker.RegisterFactory(provider, nil) })
	store, err := dca.NewStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	r.store = store
	r.jobs = cron.NewCronService(filepath.Join(ws, "jobs.json"), nil)
	r.job, err = r.jobs.AddJob("dca:1:once", cron.CronSchedule{Kind: "cron", Expr: "1 * * * *", TZ: "UTC"}, "run", false, "telegram", "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	id, err := store.SavePlan(ctx, &dca.Plan{Name: "once", Provider: provider, Symbol: "SUI/USDT", Side: "sell", AmountPerOrder: 300,
		FrequencyExpr: "1 * * * *", Timezone: "UTC", CronJobID: r.job.ID, Enabled: true, MaxTotalExec: max,
		StartDate: now, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	r.model = &dyingModel{tool: tools.NewExecuteDCAOrderTool(r.cfg, store).WithCron(r.jobs), planID: id}
	r.cron, err = tools.NewCronTool(r.jobs, r.model, bus.NewMessageBus(), ws, true, 0, r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *receiptRig) tick(thai bool) {
	// The model's error is the job's; the notices are what is under test.
	_, _ = handleDCAAutoJob(context.Background(), r.job, r.cfg, r.store, r.cron,
		dcaGateDeps{jobs: r.jobs, pub: r.sink, thai: func() bool { return thai }, copies: r.copies})
}

func (r *receiptRig) enabled() bool { return r.jobs.GetJob(r.job.ID).Enabled }

func TestDCAReceipt_ReachesTheOwnerWhenTheModelDies(t *testing.T) {
	r := newReceiptRig(t, "receipt-dies", 1)
	r.tick(false)
	want := "DCA plan 1: sold 12.5 SUI (SUI/USDT) at 24, order ord-9. Execution 1 of 1. The plan is finished and has turned itself off."
	if r.venue.orders != 1 || len(r.sink.texts) != 1 || r.sink.texts[0] != want {
		t.Fatalf("orders = %d, notices = %q", r.venue.orders, r.sink.texts)
	}
	if !strings.Contains(r.model.result.ForLLM, "Do not repeat it") {
		t.Errorf("the model is not told: %s", r.model.result.ForLLM)
	}
	r.tick(false)
	if len(r.sink.texts) != 1 || r.enabled() {
		t.Errorf("notices = %q, job on = %v", r.sink.texts, r.enabled())
	}
}

func TestDCAReceipt_RetriedUntilPublished(t *testing.T) {
	r := newReceiptRig(t, "receipt-retry", 1)
	r.sink.fail = true
	r.tick(false)
	r.tick(false)
	if len(r.sink.texts) != 0 || !r.enabled() {
		t.Fatalf("notices = %q, job on = %v", r.sink.texts, r.enabled())
	}
	r.sink.fail = false
	r.tick(false)
	r.tick(false)
	if len(r.sink.texts) != 1 || r.enabled() || r.venue.orders != 1 {
		t.Fatalf("notices = %q, job on = %v, orders = %d", r.sink.texts, r.enabled(), r.venue.orders)
	}
}

// The process dies after the order was recorded and before anything was sent.
func TestDCAReceipt_SurvivesACrash(t *testing.T) {
	r := newReceiptRig(t, "receipt-crash", 2)
	ctx := tools.WithAutomationScope(tools.WithToolOrigin(context.Background(), tools.OriginCron),
		tools.AutomationScope{JobName: r.job.Name, DCAPlanID: 1})
	r.model.tool.Execute(ctx, map[string]any{"plan_id": float64(1)})
	r.cron = nil // the next tick must report before it reaches a model
	r.venue.tickerErr = errors.New("unused")
	p, _ := r.store.GetPlan(context.Background(), 1)
	p.ExecPeriod, p.MaxExecPerPeriod = "day", 1 // the tick itself goes no further
	if err := r.store.UpdatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	r.tick(false)
	r.tick(false)
	want := "DCA plan 1: sold 12.5 SUI (SUI/USDT) at 24, order ord-9. Execution 1 of 2. 1 left."
	if len(r.sink.texts) != 1 || r.sink.texts[0] != want {
		t.Fatalf("notices = %q", r.sink.texts)
	}
}

func TestDCAReceipt_UnknownOutcomeThaiAndPaper(t *testing.T) {
	r := newReceiptRig(t, "receipt-unknown", 1)
	r.venue.orderErr = errors.New("connection reset")
	r.tick(true)
	want := "แผน DCA 1 (ขาย SUI/USDT): ยืนยันผลของคำสั่งไม่ได้ อาจจับคู่ไปแล้วก็ได้ กรุณาตรวจคำสั่งและยอดคงเหลือที่ exchange (ไม่มีหมายเลขคำสั่ง) ระบบจะไม่ส่งซ้ำสำหรับครั้งนี้ ครั้งที่ 1 จาก 1 แผนนี้ครบแล้วและปิดตัวเองแล้ว"
	if len(r.sink.texts) != 1 || r.sink.texts[0] != want {
		t.Fatalf("notices = %q", r.sink.texts)
	}

	p := newReceiptRig(t, "receipt-paper", 1)
	p.cfg.TradingRisk.PaperTradingMode = true
	p.tick(false)
	want = "[paper] DCA plan 1: simulated a sell of 12.5 SUI (SUI/USDT) at 24; no order was sent. Execution 1 of 1. The plan is finished and has turned itself off."
	if p.venue.orders != 0 || len(p.sink.texts) != 1 || p.sink.texts[0] != want {
		t.Fatalf("orders = %d, notices = %q", p.venue.orders, p.sink.texts)
	}
}

// The owner who runs a plan in chat has the result as the reply.
func TestDCAReceipt_NoneForTheOwnersOwnRun(t *testing.T) {
	r := newReceiptRig(t, "receipt-owner", 1)
	tools.SetProposalConfig(r.cfg) // no owner configured, whatever ran before
	t.Cleanup(func() { tools.SetProposalConfig(nil) })
	res := r.model.tool.Execute(tools.WithToolOrigin(context.Background(), tools.OriginRemote), map[string]any{"plan_id": float64(1)})
	if res.IsError || strings.Contains(res.ForLLM, "Do not repeat it") {
		t.Fatalf("result: %s", res.ForLLM)
	}
	r.tick(false)
	if len(r.sink.texts) != 0 || r.enabled() {
		t.Fatalf("notices = %q, job on = %v", r.sink.texts, r.enabled())
	}
}
