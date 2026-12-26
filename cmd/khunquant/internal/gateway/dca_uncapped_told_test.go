package gateway

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// newUncappedRig is a plan without a total cap or a condition, every five minutes.
func newUncappedRig(t *testing.T, provider string) *quietRig {
	t.Helper()
	r := newQuietRigOf(t, provider, 0)
	r.edit(t, func(p *dca.Plan) { p.FrequencyExpr, p.Trigger = "*/5 * * * *", nil })
	return r
}

func (r *quietRig) answers(venue *loggingVenue) {
	r.venue.ohlcv = risingBars(40)
	venue.receiptVenue = r.venue
	broker.RegisterFactory(r.provider(), func(*config.Config) (broker.Provider, error) { return venue, nil })
}

func (r *quietRig) provider() string {
	p, _ := r.store.GetPlan(context.Background(), 1)
	return p.Provider
}

func TestDCAUncapped_ReceiptOfEachOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		venue loggingVenue
		set   func(*quietRig)
		en    string
		th    string
	}{
		"open": {loggingVenue{create: venueOrder("open", 0), read: venueOrder("open", 5)}, nil,
			"DCA plan 1 (sell SUI/USDT): the order is placed but not finished, 5 SUI filled so far (order ord-9). It is not cancelled automatically; check it on the exchange. The plan stays on its schedule.",
			"แผน DCA 1 (ขาย SUI/USDT): ส่งคำสั่งแล้วแต่ยังไม่เสร็จ จับคู่แล้ว 5 SUI (หมายเลขคำสั่ง ord-9) ระบบจะไม่ยกเลิกคำสั่งเอง กรุณาตรวจที่ exchange แผนยังทำงานตามเวลาเดิม"},
		"ended without a word on what filled": {loggingVenue{create: venueOrder("canceled", -1)}, nil,
			"DCA plan 1 (sell SUI/USDT): the outcome of the order is unknown and it may have filled. Check the exchange's orders and balances (order ord-9). It will not be sent again for this execution. The plan stays on its schedule.",
			"แผน DCA 1 (ขาย SUI/USDT): ยืนยันผลของคำสั่งไม่ได้ อาจจับคู่ไปแล้วก็ได้ กรุณาตรวจคำสั่งและยอดคงเหลือที่ exchange (หมายเลขคำสั่ง ord-9) ระบบจะไม่ส่งซ้ำสำหรับครั้งนี้ แผนยังทำงานตามเวลาเดิม"},
		"paper": {loggingVenue{}, func(r *quietRig) { r.cfg.TradingRisk.PaperTradingMode = true },
			"[paper] DCA plan 1: simulated a sell of 12.5 SUI (SUI/USDT) at 24; no order was sent.",
			"[paper] แผน DCA 1: จำลองการขาย 12.5 SUI (SUI/USDT) ที่ราคา 24 (ไม่มีคำสั่งถูกส่งจริง)"},
	} {
		for _, thai := range []bool{false, true} {
			r := newUncappedRig(t, "told-outcome")
			r.thai = thai
			venue := tc.venue
			r.answers(&venue)
			if tc.set != nil {
				tc.set(r)
			}
			r.check()
			want := tc.en
			if thai {
				want = tc.th
			}
			if got := r.got(); got != want {
				t.Errorf("%s: %q\nwant %q", name, got, want)
			}
		}
	}
}

// severalCalls runs the plan n times in one turn.
type severalCalls struct {
	*dyingModel
	n      int
	before func(call int)
}

func (m severalCalls) ProcessDirectWithChannel(ctx context.Context, _, _, _, _ string, _ bool) (string, error) {
	for i := range m.n {
		m.before(i)
		m.tool.Execute(ctx, map[string]any{"plan_id": float64(m.planID)})
	}
	return "MODEL-SUMMARY", nil
}

func TestDCAUncapped_OneReceiptPerOrder(t *testing.T) {
	r := newUncappedRig(t, "told-two")
	r.uses(t, severalCalls{r.model, 2, func(int) {}})
	r.check()
	if n := len(r.sink.texts); n != 2 || r.venue.orders != 2 {
		t.Errorf("orders = %d, the owner got %q", r.venue.orders, r.sink.texts)
	}
	r.got()

	// A second call that is refused does not take back the first one's order.
	r = newUncappedRig(t, "told-two")
	r.uses(t, severalCalls{r.model, 2, func(call int) {
		if call == 1 {
			r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds"}
		}
	}})
	r.check()
	if got := r.got(); !strings.HasPrefix(got, "DCA plan 1: sold") || strings.Contains(got, "\n") {
		t.Errorf("the owner got %q", got)
	}
}

func TestDCAUncapped_ADueRunWithoutAnOrderIsTold(t *testing.T) {
	for name, tc := range map[string]struct {
		set    func(*testing.T, *quietRig)
		en, th string
	}{
		"the model fails": {func(t *testing.T, r *quietRig) { r.uses(t, deadModel{r.model}) },
			"the assistant's run failed", "การทำงานของผู้ช่วยล้มเหลว"},
		"the model only says so": {func(t *testing.T, r *quietRig) {
			r.uses(t, boastingModel{&talkingModel{r.model, "MODEL-SOLD", r.sink}})
		},
			"ended its run without sending the order", "จบรอบโดยไม่ได้ส่งคำสั่ง"},
		"over the USD limit": {func(_ *testing.T, r *quietRig) { r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1 },
			"more than your USD limit", "เกินเพดาน USD"},
		"no price": {func(_ *testing.T, r *quietRig) { r.venue.tickerErr = errors.New(quietSecret) },
			"prices could not be read", "อ่านราคาจาก exchange ไม่ได้"},
		"exchange refuses": {func(_ *testing.T, r *quietRig) {
			r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds", Message: quietSecret}
		}, "not enough balance", "ยอดคงเหลือไม่พอ"},
		"ended with nothing filled": {func(_ *testing.T, r *quietRig) { r.answers(&loggingVenue{create: venueOrder("canceled", 0)}) },
			"nothing was traded: the order ended with nothing filled", "คำสั่งจบโดยไม่มีการจับคู่เลย"},
		"the tool is off": {func(t *testing.T, r *quietRig) {
			r.cfg.Tools.ExecuteDCAOrder.Enabled = false
			r.uses(t, deadModel{r.model})
		}, "are turned off", "ถูกปิดอยู่"},
		"no cron tool":     {func(_ *testing.T, r *quietRig) { r.cron = nil }, "are turned off", "ถูกปิดอยู่"},
		"a futures market": {func(t *testing.T, r *quietRig) { r.edit(t, func(p *dca.Plan) { p.Symbol = "SUI/USDT:USDT" }) }, "futures market", "ตลาด futures"},
	} {
		for _, condition := range []bool{false, true} {
			for _, thai := range []bool{false, true} {
				r := newUncappedRig(t, "told-none")
				due, want := "it was due", tc.en
				if condition {
					r.edit(t, func(p *dca.Plan) { p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close > 5"} })
					due = "its condition was met"
				}
				if r.thai = thai; thai {
					due, want = "ถึงเวลาแล้ว", tc.th
					if condition {
						due = "เงื่อนไขเป็นจริงแล้ว"
					}
				}
				tc.set(t, r)
				r.check()
				got := r.got()
				assertText(t, name, got, due, want)
				if strings.Contains(got, "\n") || strings.Contains(got, "in a row") || strings.Contains(got, "ติดกัน") || strings.Contains(got, "MODEL") {
					t.Errorf("%s: the owner got %q", name, got)
				}
				for range 3 { // the plan's next runs
					r.now = r.now.Add(5 * time.Minute)
					r.check()
				}
				assertText(t, name+", again", r.got())
				p, err := r.store.GetPlan(context.Background(), 1)
				if err != nil || !p.Enabled {
					t.Errorf("%s: the plan is off: %v", name, err)
				}
			}
		}
	}
}

// A daily plan that is refused every day is told every day, also when the second run
// is a little shorter or the clocks went forward between the two.
func TestDCANotPlaced_ADailyPlanIsToldEveryDay(t *testing.T) {
	for _, total := range []int{0, 2} {
		for _, day := range []time.Duration{24*time.Hour - 5*time.Second, 23*time.Hour - 5*time.Second} {
			r := newQuietRigOf(t, "told-daily", total)
			r.edit(t, func(p *dca.Plan) { p.FrequencyExpr, p.Trigger = "0 10 * * *", nil })
			r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1
			for _, run := range []string{"the first day", "the second day"} {
				r.check()
				assertText(t, run, r.got(), "more than your USD limit")
				r.now = r.now.Add(day)
			}
		}

		// Every five minutes, it is told once in the same time.
		r := newQuietRigOf(t, "told-often", total)
		r.edit(t, func(p *dca.Plan) { p.FrequencyExpr, p.Trigger = "*/5 * * * *", nil })
		r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1
		for range 21 * 12 {
			r.check()
			r.now = r.now.Add(5 * time.Minute)
		}
		if len(r.sink.texts) != 1 {
			t.Errorf("total cap %d: %d notices in 21 hours", total, len(r.sink.texts))
		}
	}
}

func TestDCAUncapped_SilentWhenThereWasNothingToDo(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *quietRig){
		"the condition is not met": func(t *testing.T, r *quietRig) {
			r.edit(t, func(p *dca.Plan) { p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close < 5"} })
		},
		// The gate does not count simulated runs, so the turn starts and the tool stops it.
		"the period's limit is reached": func(t *testing.T, r *quietRig) {
			r.cfg.TradingRisk.PaperTradingMode = true
			r.edit(t, func(p *dca.Plan) { p.ExecPeriod, p.MaxExecPerPeriod = "day", 1 })
			r.check()
			assertText(t, "the first run", r.got(), "simulated a sell")
		},
		"switched off during the run": func(t *testing.T, r *quietRig) {
			r.uses(t, severalCalls{r.model, 1, func(int) { r.edit(t, func(p *dca.Plan) { p.Enabled = false }) }})
		},
	} {
		r := newUncappedRig(t, "told-nothing")
		r.says(t, "MODEL-SKIPPED")
		set(t, r)
		r.check()
		assertText(t, name, r.got())
	}
}

func TestDCAUncapped_ConditionThatCannotBeCheckedIsTold(t *testing.T) {
	r := newUncappedRig(t, "told-unread")
	r.edit(t, func(p *dca.Plan) { p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close > 5"} })
	r.v.bars = func() ([]ccxt.OHLCV, error) { return nil, errors.New(quietSecret) }
	for range 12 { // 12:01 to 12:56
		r.check()
		r.now = r.now.Add(5 * time.Minute)
	}
	assertText(t, "under an hour", r.got())
	r.check()
	assertText(t, "an hour", r.got(), "its condition could not be checked since 2026-03-11 12:01 UTC")
	r.now = r.now.Add(5 * time.Minute)
	r.check()
	assertText(t, "again", r.got())
}

// The exchange has the order and the database refuses the row. The owner is told of
// the order, once, and never that there was none.
func TestDCAUncapped_AnOrderThatCannotBeRecordedIsTold(t *testing.T) {
	r := newUncappedRig(t, "told-norow")
	db, err := sql.Open("sqlite", filepath.Join(r.dir, "memory", "dca", "dca.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TRIGGER no_rows BEFORE INSERT ON dca_executions BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	r.check()
	want := "DCA plan 1: sold 12.5 SUI (SUI/USDT) at 24, order ord-9. It could not be recorded, so the plan's history, totals and limits do not count it."
	if got := r.got(); got != want || r.venue.orders != 1 {
		t.Errorf("orders = %d, the owner got %q", r.venue.orders, got)
	}
}

// panickingVenue takes the order and never answers.
type panickingVenue struct{ *quietVenue }

func (v panickingVenue) CreateOrder(context.Context, string, string, string, float64, *float64, map[string]any) (ccxt.Order, error) {
	v.orders++
	panic("adapter bug")
}

// recoveringModel calls the tool as the registry does, which survives a panic.
type recoveringModel struct{ *dyingModel }

func (m recoveringModel) ProcessDirectWithChannel(ctx context.Context, _, _, _, _ string, _ bool) (string, error) {
	func() {
		defer func() { _ = recover() }()
		m.tool.Execute(ctx, map[string]any{"plan_id": float64(m.planID)})
	}()
	return "", nil
}

func TestDCAUncapped_ACallThatNeverAnswersIsNotCalledNoOrder(t *testing.T) {
	r := newUncappedRig(t, "told-panic")
	broker.RegisterFactory("told-panic", func(*config.Config) (broker.Provider, error) { return panickingVenue{r.v}, nil })
	r.uses(t, recoveringModel{r.model})
	r.check()
	got := r.got()
	assertText(t, "a panic", got, "the outcome of the order is unknown and it may have filled", "could not be recorded")
	if strings.Contains(got, "\n") {
		t.Errorf("the owner got %q", got)
	}
}

// runAndDie runs the plan as its scheduled turn does, in a process that ends before
// the gate can report on it.
func (r *quietRig) runAndDie() {
	ctx := tools.WithAutomationScope(tools.WithToolOrigin(context.Background(), tools.OriginCron),
		tools.AutomationScope{JobName: r.job.Name, DCAPlanID: 1, Quiet: true, Refusal: &tools.DCARefusal{}})
	r.model.tool.Execute(ctx, map[string]any{"plan_id": float64(1)})
}

// restart opens the store again, for a plan with nothing due.
func (r *quietRig) restart(t *testing.T) {
	t.Helper()
	r.store.Close()
	store, err := dca.NewStore(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.SetClock(func() time.Time { return r.now })
	r.receiptRig.store, r.deps.silence = store, newDCASilence()
	r.edit(t, func(p *dca.Plan) { p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "close < 5"} })
}

// closingVenue answers the order when the store is already gone: the process died
// between the two.
type closingVenue struct {
	*quietVenue
	store *dca.Store
}

func (v closingVenue) CreateOrder(ctx context.Context, symbol, typ, side string, amount float64, price *float64, p map[string]any) (ccxt.Order, error) {
	v.store.Close()
	return v.quietVenue.CreateOrder(ctx, symbol, typ, side, amount, price, p)
}

func TestDCAUncapped_Restart(t *testing.T) {
	// After the row: the receipt is sent by the next run, once, and says when it was.
	r := newUncappedRig(t, "told-crash")
	r.runAndDie()
	r.now = r.now.Add(24 * time.Hour)
	r.restart(t)
	r.sink.fail = true
	r.check()
	r.sink.fail = false
	r.check()
	r.check()
	want := "DCA plan 1: sold 12.5 SUI (SUI/USDT) at 24, order ord-9. This was the run of 2026-03-11 12:01 UTC."
	if got := r.got(); got != want || r.venue.orders != 1 {
		t.Errorf("orders = %d, the owner got %q", r.venue.orders, got)
	}

	// Before the row: nothing on this side knows of the order, and nothing is said.
	r = newUncappedRig(t, "told-crash-early")
	broker.RegisterFactory("told-crash-early", func(*config.Config) (broker.Provider, error) { return closingVenue{r.v, r.store}, nil })
	r.runAndDie()
	broker.RegisterFactory("told-crash-early", func(*config.Config) (broker.Provider, error) { return r.v, nil })
	r.now = r.now.Add(24 * time.Hour)
	r.restart(t)
	r.check()
	if got := r.got(); got != "" || r.venue.orders != 1 {
		t.Errorf("orders = %d, the owner got %q", r.venue.orders, got)
	}
}

// While an order's receipt is unsent, no notice says that nothing was ordered.
func TestDCAUncapped_AnUnsentReceiptComesFirst(t *testing.T) {
	r := newUncappedRig(t, "told-order")
	r.sink.fail = true
	r.check()
	r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds"}
	r.now = r.now.Add(5 * time.Minute)
	r.check()
	r.sink.fail = false
	r.now = r.now.Add(5 * time.Minute)
	r.check()
	if len(r.sink.texts) != 2 || !strings.HasPrefix(r.sink.texts[0], "DCA plan 1: sold") || !strings.Contains(r.sink.texts[1], "not enough balance") {
		t.Errorf("the owner got %q", r.sink.texts)
	}
}
