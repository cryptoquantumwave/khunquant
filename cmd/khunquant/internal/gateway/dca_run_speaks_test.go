package gateway

import (
	"context"
	"strings"
	"testing"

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

// A receipt that nobody can send must not silence the model.
func TestDCARun_NothingToSendTheReceipt(t *testing.T) {
	for _, max := range []int{1, 0} {
		r := newReceiptRig(t, "speaks-pub", max)
		r.says(t, "Sold 12.5 SUI at 24.")
		_, err := handleDCAAutoJob(context.Background(), r.job, r.cfg, r.store, r.cron, dcaGateDeps{jobs: r.jobs})
		if err != nil || len(r.sink.texts) != 1 {
			t.Fatalf("total cap %d: the owner got %q, %v", max, r.sink.texts, err)
		}
	}
}

// A plan without a total cap is told the same way: one receipt, whatever the model
// says, or when its call fails after the order.
func TestDCARun_UncappedPlan(t *testing.T) {
	want := map[bool]string{
		false: "DCA plan 1: sold 12.5 SUI (SUI/USDT) at 24, order ord-9.",
		true:  "แผน DCA 1: ขายแล้ว 12.5 SUI (SUI/USDT) ที่ราคา 24 หมายเลขคำสั่ง ord-9",
	}
	for _, thai := range []bool{false, true} {
		for _, reply := range []string{"", emptyReply, limitReply, "Sold 12.5 SUI at 24.", "the model dies"} {
			r := newReceiptRig(t, "speaks-uncapped", 0)
			if reply != "the model dies" {
				r.says(t, reply)
			}
			r.tick(thai)
			if r.venue.orders != 1 || len(r.sink.texts) != 1 || r.sink.texts[0] != want[thai] {
				t.Errorf("thai %v, reply %q: orders = %d, the owner got %q", thai, reply, r.venue.orders, r.sink.texts)
			}
			if r.model.result == nil || !strings.Contains(r.model.result.ForLLM, "Do not repeat it") {
				t.Errorf("the model is not told: %+v", r.model.result)
			}
		}
	}
}
