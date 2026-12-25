package gateway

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
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// quietRig is a capped plan "sell SUI/USDT when BTC/USDT closes over 5", checked
// about a minute after each 15m candle, with its own clock.
type quietRig struct {
	*receiptRig
	v    *quietVenue
	now  time.Time
	thai bool
	deps dcaGateDeps
}

type quietVenue struct {
	*receiptVenue
	bars     func() ([]ccxt.OHLCV, error)
	category broker.AssetCategory
}

func (v *quietVenue) FetchOHLCV(context.Context, string, string, *int64, int) ([]ccxt.OHLCV, error) {
	return v.bars()
}
func (v *quietVenue) Category() broker.AssetCategory { return v.category }

const quietSecret = "https://api.example/v1?key=SECRET-9f3"

func newQuietRig(t *testing.T, provider string) *quietRig {
	t.Helper()
	return newQuietRigOf(t, provider, 2)
}

func newQuietRigOf(t *testing.T, provider string, max int) *quietRig {
	t.Helper()
	r := &quietRig{receiptRig: newReceiptRig(t, provider, max), now: time.Date(2026, 3, 11, 12, 1, 0, 0, time.UTC)}
	r.v = &quietVenue{receiptVenue: r.venue, category: broker.CategoryCrypto}
	r.closes(9)
	broker.RegisterFactory(provider, func(*config.Config) (broker.Provider, error) { return r.v, nil })
	clock := func() time.Time { return r.now }
	prev := processNow
	processNow = clock
	tools.SetClock(clock)
	r.store.SetClock(clock)
	t.Cleanup(func() { processNow = prev; tools.SetClock(nil) })
	r.edit(t, func(p *dca.Plan) {
		p.FrequencyExpr = "1,4,16,19,31,34,46,49 * * * *"
		p.Trigger = &dca.Trigger{Symbol: "BTC/USDT", Timeframe: "15m", Expression: "close > 5"}
	})
	r.deps = dcaGateDeps{jobs: r.jobs, pub: r.sink, thai: func() bool { return r.thai }, silence: newDCASilence()}
	return r
}

func (r *quietRig) edit(t *testing.T, f func(*dca.Plan)) {
	t.Helper()
	p, err := r.store.GetPlan(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	f(p)
	if err := r.store.UpdatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// closes makes every closed candle, up to the last one before now, close at price.
func (r *quietRig) closes(price float64) {
	r.v.bars = func() ([]ccxt.OHLCV, error) { return barsUntil(r.now, price), nil }
}

func barsUntil(now time.Time, price float64) []ccxt.OHLCV {
	last := now.Truncate(15 * time.Minute).Add(-15 * time.Minute)
	out := make([]ccxt.OHLCV, 40)
	for i := range out {
		out[i] = ccxt.OHLCV{Timestamp: last.Add(time.Duration(i-39) * 15 * time.Minute).UnixMilli(),
			Open: price, High: price, Low: price, Close: price}
	}
	return out
}

func (r *quietRig) check() {
	_, _ = handleDCAAutoJob(context.Background(), r.job, r.cfg, r.store, r.cron, r.deps)
}

// got returns what the owner was sent since the last call.
func (r *quietRig) got() string {
	out := strings.Join(r.sink.texts, "\n")
	r.sink.texts = nil
	return out
}

func assertText(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: no %q in %q", what, w, got)
		}
	}
	if strings.Contains(got, "SECRET") || strings.Contains(got, "http") || len(want) == 0 && got != "" {
		t.Errorf("%s: %q", what, got)
	}
}

// deadModel fails before it calls any tool.
type deadModel struct{ *dyingModel }

func (deadModel) ProcessDirectWithChannel(context.Context, string, string, string, string, bool) (string, error) {
	return "", errors.New("503 from " + quietSecret)
}

func TestDCANotPlaced_ASilentRunIsTold(t *testing.T) {
	const next = "The plan stays on and is checked again when the next 15m candle closes."
	for name, tc := range map[string]struct {
		set    func(*testing.T, *quietRig)
		reply  string
		en, th []string
	}{
		"the model fails": {func(t *testing.T, r *quietRig) { r.uses(t, deadModel{r.model}) }, "",
			[]string{"DCA plan 1 (sell SUI/USDT): its condition was met, but no order was placed: the assistant's run failed", next},
			[]string{"แผน DCA 1 (ขาย SUI/USDT): เงื่อนไขเป็นจริงแล้ว แต่ไม่มีคำสั่งซื้อขายเกิดขึ้น เพราะการทำงานของผู้ช่วยล้มเหลวก่อนส่งคำสั่ง", "จะตรวจอีกครั้งเมื่อแท่ง 15m ถัดไปปิด"}},
		"over the USD limit": {func(_ *testing.T, r *quietRig) { r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1 }, emptyReply,
			[]string{"more than your USD limit", "will not pass by itself: make the order smaller"}, []string{"เกินเพดาน USD", "จะไม่หายเอง"}},
		"no price": {func(_ *testing.T, r *quietRig) { r.venue.tickerErr = errors.New(quietSecret) }, emptyReply,
			[]string{"prices could not be read", next}, []string{"อ่านราคาจาก exchange ไม่ได้"}},
		"exchange refuses": {func(_ *testing.T, r *quietRig) {
			r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds", Message: quietSecret}
		}, limitReply, []string{"no order was placed: not enough balance", "add funds"}, []string{"ยอดคงเหลือไม่พอ", "เติมเงิน"}},
		"the tool is off": {func(t *testing.T, r *quietRig) {
			r.cfg.Tools.ExecuteDCAOrder.Enabled = false
			r.uses(t, deadModel{r.model})
		}, "", []string{"are turned off", "turn on"}, []string{"ถูกปิดอยู่"}},
	} {
		for _, thai := range []bool{false, true} {
			r := newQuietRig(t, "quiet-run")
			r.thai = thai
			r.says(t, tc.reply)
			tc.set(t, r)
			r.check()
			want := tc.en
			if thai {
				want = tc.th
			}
			assertText(t, name, r.got(), want...)
			// The same candle and the next ones: once a day for one reason.
			r.now = r.now.Add(15 * time.Minute)
			r.check()
			if got := r.got(); strings.Contains(got, want[0]) {
				t.Errorf("%s: told again: %q", name, got)
			}
		}
	}
}

func TestDCANotPlaced_OncePerReasonInADay(t *testing.T) {
	r := newQuietRig(t, "quiet-day")
	r.says(t, emptyReply)
	r.venue.tickerErr = errors.New("down")
	r.check()
	assertText(t, "first", r.got(), "prices could not be read")
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	assertText(t, "same reason", r.got())
	r.venue.tickerErr = nil
	r.cfg.TradingRisk.MaxDCAAmountPerOrderUSD = 1
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	assertText(t, "another reason", r.got(), "USD limit")
	r.now = r.now.Add(24 * time.Hour)
	r.sink.fail = true
	r.check()
	r.sink.fail = false
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	assertText(t, "a day later, after one that could not be sent", r.got(), "USD limit")
}

func TestDCANotPlaced_SilentWhenItIsNotSoOrNotNews(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *quietRig){
		"the condition is not met":  func(_ *testing.T, r *quietRig) { r.closes(1) },
		"the plan is off":           func(t *testing.T, r *quietRig) { r.edit(t, func(p *dca.Plan) { p.Enabled = false }) },
		"the plan has expired":      func(t *testing.T, r *quietRig) { r.edit(t, func(p *dca.Plan) { e := r.now.Add(-time.Hour); p.EndDate = &e }) },
		"an earlier run is unknown": func(t *testing.T, r *quietRig) { r.claim(t) },
	} {
		r := newQuietRig(t, "quiet-not")
		r.uses(t, deadModel{r.model})
		set(t, r)
		r.check()
		assertText(t, name, r.got())
	}

	// The run took an execution and died: its order may exist.
	r := newQuietRig(t, "quiet-open")
	r.uses(t, claimingModel{r.model, r, t})
	r.check()
	assertText(t, "an open claim", r.got())

	// The receipt speaks.
	r = newQuietRig(t, "quiet-receipt")
	r.check() // places the order, then the model fails
	if got := r.got(); !strings.HasPrefix(got, "DCA plan 1: sold") || strings.Contains(got, "\n") {
		t.Errorf("the receipt: %q", got)
	}
}

// boastingModel ends its turn normally, says that it sold, and called no tool.
type boastingModel struct{ *talkingModel }

func (m boastingModel) ProcessDirectWithChannel(context.Context, string, string, string, string, bool) (string, error) {
	return m.reply, nil
}

func TestDCANotPlaced_AClaimWithoutAnOrderIsNotSent(t *testing.T) {
	for _, thai := range []bool{false, true} {
		for _, reply := range []string{"SOLD 300 USDT of SUI, done.", emptyReply, limitReply} {
			r := newQuietRig(t, "quiet-boast")
			r.thai = thai
			r.uses(t, boastingModel{&talkingModel{r.model, reply, r.sink}})
			r.check()
			got, want := r.got(), []string{"no order was placed: the assistant ended its run without sending the order", "The plan stays on"}
			if thai {
				want = []string{"ไม่มีคำสั่งซื้อขายเกิดขึ้น เพราะผู้ช่วยจบรอบโดยไม่ได้ส่งคำสั่ง", "แผนยังเปิดอยู่"}
			}
			assertText(t, reply, got, want...)
			if strings.Contains(got, reply) || strings.Contains(got, "\n") {
				t.Errorf("the owner got %q", got)
			}
			r.now = r.now.Add(15 * time.Minute)
			r.check()
			assertText(t, "the next candle", r.got())
		}
	}
}

// Why an order was refused is said by code, once, whatever the model makes of it.
func TestDCANotPlaced_TheModelsReasonIsNotSent(t *testing.T) {
	r := newQuietRig(t, "quiet-reason")
	r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds", Message: quietSecret}
	r.says(t, "I could not sell: MODEL-REASON.")
	r.check()
	got := r.got()
	assertText(t, "first refusal", got, "no order was placed: not enough balance")
	if strings.Contains(got, "MODEL-REASON") || strings.Contains(got, "\n") {
		t.Errorf("the owner got %q", got)
	}
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	assertText(t, "second refusal", r.got())
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	got = r.got()
	assertText(t, "third refusal", got, "turned itself off after 3 failed attempts")
	if strings.Contains(got, "MODEL-REASON") || strings.Contains(got, "\n") {
		t.Errorf("the owner got %q", got)
	}
}

type claimingModel struct {
	*dyingModel
	r *quietRig
	t *testing.T
}

func (m claimingModel) ProcessDirectWithChannel(context.Context, string, string, string, string, bool) (string, error) {
	m.r.claim(m.t)
	return "", errors.New("killed")
}

func (r *quietRig) claim(t *testing.T) {
	t.Helper()
	if id, err := r.store.Claim(context.Background(), 1, 1); err != nil || id == 0 {
		t.Fatalf("claim = %d, %v", id, err)
	}
}

// One missed read is not news: an hour of them, over three checks, is.
func TestDCANotChecked_ToldAfterAnHourOfFailedChecks(t *testing.T) {
	fail := func() ([]ccxt.OHLCV, error) { return nil, errors.New(quietSecret) }
	r := newQuietRig(t, "quiet-unread")
	r.v.bars = fail
	for range 4 { // 12:01 to 12:46
		r.check()
		r.now = r.now.Add(15 * time.Minute)
	}
	assertText(t, "under an hour", r.got())
	r.check()
	assertText(t, "an hour", r.got(), "DCA plan 1 (sell SUI/USDT): its condition could not be checked since 2026-03-11 12:01 UTC",
		"the candles of BTC/USDT on quiet-unread could not be read", "No order was placed", "stays on")
	r.now = r.now.Add(15 * time.Minute)
	r.check()
	assertText(t, "again", r.got())

	// A read in between starts the count again.
	r = newQuietRig(t, "quiet-unread-2")
	for i := range 8 {
		r.v.bars = fail
		if i == 4 {
			r.closes(1)
		}
		r.check()
		r.now = r.now.Add(15 * time.Minute)
	}
	assertText(t, "interrupted", r.got())
}

func TestDCANotChecked_UnreadableConditionIsToldAtOnce(t *testing.T) {
	for _, thai := range []bool{false, true} {
		r := newQuietRig(t, "quiet-condition")
		r.thai = thai
		r.edit(t, func(p *dca.Plan) { p.Trigger = &dca.Trigger{Timeframe: "15m", Expression: "condition_needs_a_newer_version"} })
		r.check()
		want := "cannot read its stored condition"
		if thai {
			want = "อ่านเงื่อนไขที่บันทึกไว้ไม่ได้"
		}
		assertText(t, "unreadable", r.got(), want)
		r.check()
		assertText(t, "again", r.got())
	}
}

// A market that has stopped has old candles. A stock exchange is closed at night and
// over holidays, so there it takes a week.
func TestDCANotChecked_NoNewCandles(t *testing.T) {
	for _, tc := range []struct {
		category broker.AssetCategory
		quiet    time.Duration
		told     bool
	}{
		{broker.CategoryCrypto, 23 * time.Hour, false}, {broker.CategoryCrypto, 25 * time.Hour, true},
		{broker.CategoryStock, 5 * 24 * time.Hour, false}, {broker.CategoryStock, 8 * 24 * time.Hour, true},
	} {
		r := newQuietRig(t, "quiet-stale")
		r.v.category = tc.category
		old := barsUntil(r.now.Add(-tc.quiet), 9)
		r.v.bars = func() ([]ccxt.OHLCV, error) { return old, nil }
		r.check()
		if got := r.got(); (got != "") != tc.told || tc.told && !strings.Contains(got, "no new candle of BTC/USDT since") {
			t.Errorf("%s after %v: %q", tc.category, tc.quiet, got)
		}
	}
}
