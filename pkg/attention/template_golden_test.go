package attention

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// templateMessage is what a message written by code puts in front of the owner and in the
// session.
type templateMessage struct {
	Title, Body, SessionBody string
	TitleInBody              bool
	Severity                 string
}

// goldenCandidates has one candidate of every kind of trigger that reaches the outbox, with
// everything the template can show of it.
func goldenCandidates() []proactive.Candidate {
	var out []proactive.Candidate
	for _, k := range []struct{ trigger, title, detail, facts, quote string }{
		{"price_cross:a1", "BTC/USDT just crossed above your 98,500 line on Binance — it's at 98,600 now.", "Your note:", "BTC/USDT · 98,600 · line 98,500 · Binance", "sell half"},
		{"indicator_cross:a2", "RSI(14) 15m ของ SUI/THB ขึ้นทะลุระดับ 70 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ 70.3845", "", "SUI/THB · RSI(14) 15m 70.38 · เส้น 70 · Bitkub", ""},
		{"time_at:a3", "Here is the reminder you set for 09:00.", "", "Reminder · 09:00", "rebalance"},
		{"move_vs_vol:builtin", "ETH rose 6.0% in the last hour.", "Usually it moves 1.2% an hour.", "ETH · +6.0% · 1h", ""},
		{"drawdown:builtin", "Your portfolio is down 11.2% from its high.", "High 10,000 USD\nNow 8,880 USD", "Portfolio · -11.2% · 8,880 USD", ""},
		{"allocation_drift:builtin", "BTC is 62% of your portfolio, over the 50% you aim for.", "", "BTC · 62% · target 50%", ""},
		{"liquidation_distance:builtin", "Your BTC/USDT:USDT long is 14% from liquidation.", "Margin ratio 40%", "BTC/USDT:USDT · 14%", ""},
		{"goal_discrepancy:builtin", "Your holdings have moved away from your goal.", "", "", ""},
		{"news_relevant:builtin", "There is news about BTC, which you hold.", "Read at two sites.", "BTC · news", "ETF approved"},
		{"data_stale:builtin", "I can't read your Bitkub account.", "Since 09:10", "Bitkub · no data · since 09:10", ""},
	} {
		out = append(out, proactive.Candidate{
			TriggerID: k.trigger, DedupKey: strings.Replace(k.trigger, ":", ":x:", 1), Severity: proactive.SeverityWarning,
			Subject: "BTC/USDT", Title: k.title, Detail: k.detail, Facts: k.facts, Quote: k.quote, Trust: proactive.TrustExchange,
		})
	}
	return out
}

// templateMessages is each of those candidates sent alone, then all of them as one message.
func templateMessages(t *testing.T, prepare func(*Outbox)) map[string]templateMessage {
	t.Helper()
	out := map[string]templateMessage{}
	send := func(name string, thai bool, cands ...proactive.Candidate) {
		e := newObEnv(t)
		e.prof.set(func(p *intent.Profile) { p.NotificationBudgetPerDay = 50 })
		e.ob.Thai = func() bool { return thai }
		if prepare != nil {
			prepare(e.ob)
		}
		for _, c := range cands {
			e.submit(c)
		}
		e.tickAt(e.clock.Now().Add(time.Minute))
		msgs := e.del.messages()
		if len(msgs) != 1 {
			t.Fatalf("%s: %d messages", name, len(msgs))
		}
		m := msgs[0]
		out[name] = templateMessage{m.Title, m.Body, m.SessionBody, m.TitleInBody, m.Severity.String()}
	}
	cands := goldenCandidates()
	for _, c := range cands {
		kind, _, _ := strings.Cut(c.TriggerID, ":")
		send(kind, false, c)
	}
	send("group", false, cands...)
	send("group, thai", true, cands...)
	return out
}

// TestTemplate_IsWhatItWas: a message written by code is byte for byte what it was before
// there was a choice of who writes it. The file was made from the code of that time.
func TestTemplate_IsWhatItWas(t *testing.T) {
	path := filepath.Join("testdata", "template_messages.golden.json")
	got, err := json.MarshalIndent(templateMessages(t, nil), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("KQ_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The owner's choice of the template gives the same, and asks no model.
	low := templateMessages(t, func(o *Outbox) {
		o.Desk = &wording.Desk{By: func(wording.Kind) wording.By { return wording.ByTemplate }}
		o.Composer = &voiceComposer{fn: func(_ context.Context, m Message) (Message, error) {
			t.Error("the composer was asked")
			m.Note = "Hello."
			return m, nil
		}}
	})
	if b, _ := json.MarshalIndent(low, "", "  "); string(b) != string(got) {
		t.Errorf("with the template chosen:\n%s", b)
	}
	want, err := os.ReadFile(path)
	if err != nil || len(want) < 1000 {
		t.Fatalf("golden file: %d bytes, %v", len(want), err)
	}
	if string(want) != string(got)+"\n" {
		t.Errorf("the template messages changed:\n%s", got)
	}
}
