package gateway

import (
	"context"
	"strings"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

const (
	emptyReply = "The model returned an empty response. This may indicate a provider error or token limit."
	limitReply = "I've reached `max_tool_iterations` without a final response. Increase `max_tool_iterations` in config.json if this task needs more tool steps."
)

// talkingModel runs the plan and ends its turn with reply, which goes to the chat
// as the agent loop would send it.
type talkingModel struct {
	*dyingModel
	reply string
	sink  *noticeSink
}

func (m *talkingModel) ProcessDirectWithChannel(ctx context.Context, _, _, _, _ string, _ bool) (string, error) {
	m.result = m.tool.Execute(ctx, map[string]any{"plan_id": float64(m.planID)})
	return m.reply, nil
}

func (m *talkingModel) PublishResponseIfNeeded(ctx context.Context, channel, chatID, _, response string) {
	_ = m.sink.PublishOutbound(ctx, bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: response})
}

func (r *receiptRig) says(t *testing.T, reply string) {
	t.Helper()
	r.uses(t, &talkingModel{r.model, reply, r.sink})
}

func (r *receiptRig) uses(t *testing.T, model tools.JobExecutor) {
	t.Helper()
	cronTool, err := tools.NewCronTool(r.jobs, model, bus.NewMessageBus(), t.TempDir(), true, 0, r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.cron = cronTool
}

// Whatever the model ends its turn with, a run that used an execution is told by
// its receipt alone.
func TestDCARun_OnlyTheReceiptSpeaks(t *testing.T) {
	for _, reply := range []string{"", emptyReply, limitReply, "SOLD 300 THB OF SUI"} {
		r := newReceiptRig(t, "speaks-receipt", 1)
		r.says(t, reply)
		r.tick(false)
		if r.venue.orders != 1 || len(r.sink.texts) != 1 || !strings.HasPrefix(r.sink.texts[0], "DCA plan 1: sold 12.5 SUI") {
			t.Errorf("reply %q: orders = %d, the owner got %q", reply, r.venue.orders, r.sink.texts)
		}
	}
}

// A refused order leaves no receipt: the model's own answer is then what tells the
// owner. Text the agent loop puts in place of an answer never does.
func TestDCARun_RefusedOrderIsToldByTheModelUntilThePlanTurnsOff(t *testing.T) {
	r := newReceiptRig(t, "speaks-refused", 1)
	r.venue.orderErr = &ccxt.Error{Type: "InsufficientFunds", Message: "no balance"}
	r.says(t, "The order was refused: not enough SUI.")
	r.tick(false)
	if len(r.sink.texts) != 1 || r.sink.texts[0] != "The order was refused: not enough SUI." {
		t.Fatalf("the owner got %q (%s)", r.sink.texts, r.model.result.ForLLM)
	}
	for _, reply := range []string{emptyReply, limitReply} {
		r.sink.texts = nil
		c := newReceiptRig(t, "speaks-refused-empty", 1)
		c.venue.orderErr = r.venue.orderErr
		c.says(t, reply)
		c.tick(false)
		if len(c.sink.texts) != 0 {
			t.Errorf("reply %q: the owner got %q", reply, c.sink.texts)
		}
	}
	r.tick(false)
	r.sink.texts = nil
	r.tick(false)
	if len(r.sink.texts) != 1 || !strings.Contains(r.sink.texts[0], "turned itself off after 3 failed attempts") {
		t.Errorf("after the third refusal the owner got %q", r.sink.texts)
	}
}

// A receipt that nobody can send must not silence the model.
func TestDCARun_NothingToSendTheReceipt(t *testing.T) {
	r := newReceiptRig(t, "speaks-pub", 1)
	r.says(t, "Sold 12.5 SUI at 24.")
	_, err := handleDCAAutoJob(context.Background(), r.job, r.cfg, r.store, r.cron, dcaGateDeps{jobs: r.jobs})
	if err != nil || len(r.sink.texts) != 1 {
		t.Fatalf("the owner got %q, %v", r.sink.texts, err)
	}
}

// A plan without a total cap has no receipt: the model's answer is its result, and
// a run without one says so in the owner's language and what to check.
func TestDCARun_UncappedPlan(t *testing.T) {
	r := newReceiptRig(t, "speaks-uncapped", 0)
	r.says(t, "Sold 12.5 SUI at 24.")
	r.tick(false)
	if len(r.sink.texts) != 1 || r.sink.texts[0] != "Sold 12.5 SUI at 24." {
		t.Fatalf("the owner got %q", r.sink.texts)
	}
	for _, thai := range []bool{false, true} {
		r := newReceiptRig(t, "speaks-uncapped", 0)
		r.says(t, emptyReply)
		r.cron.WithThai(func() bool { return thai })
		r.tick(thai)
		want := map[bool]string{false: "An order may have been placed", true: "อาจมีคำสั่งถูกส่งไปแล้ว"}[thai]
		if len(r.sink.texts) != 1 || !strings.Contains(r.sink.texts[0], want) || !strings.Contains(r.sink.texts[0], "'once'") {
			t.Errorf("thai %v: the owner got %q", thai, r.sink.texts)
		}
	}
}
