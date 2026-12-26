package attention

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// digestCase is a digest of 08:00 and what is known of the data sources then.
type digestCase struct {
	name string
	dg   *Digest
	live proactive.DataView
}

// digestCases are the digests the owner is likely to get, from one item to one of everything.
func digestCases(thai bool) []digestCase {
	say := func(en, th string) string {
		if thai {
			return th
		}
		return en
	}
	now, read := bkkAt(1, 8, 0), bkkAt(1, 7, 55)
	mk := func(id string, c proactive.Candidate, at time.Time) Decision {
		c.At = at
		return Decision{ID: id, At: at, Disposition: proactive.DispDigest, Reason: ReasonBudget, Candidate: c}
	}
	digest := func(items ...Decision) *Digest {
		return &Digest{Day: "2026-03-11", Items: items, Thai: thai, Now: now}
	}
	market := quiet("market", 1, bkkAt(1, 4, 59), "quiet")
	marketDown := src("market", proactive.DataQuiet, bkkAt(1, 4, 59), bkkAt(1, 4, 59))
	rsi := proactive.Candidate{
		TriggerID: "indicator_cross:1", DedupKey: "indicator_cross:bitkub:SUI/THB:15m:rsi14:above:50", Severity: notice,
		Subject: "SUI/THB", Trust: proactive.TrustExchange, Title: "t",
		Facts: say("SUI/THB · RSI(14) 15m 63.64 · line 50 · Bitkub", "SUI/THB · RSI(14) 15m 63.64 · เส้น 50 · Bitkub"),
	}
	portfolioBack := staleCand(triggers.StaleClearKey("portfolio", 4), "Portfolio data is back.", "")
	portfolioBack.Evidence = map[string]any{"accounts_still": []any{"okx/OKX Main", "settrade/SET Main", "webull/main"}}
	alert := proactive.Candidate{
		TriggerID: "price_cross:1", DedupKey: "price_cross:binance:BTC/USDT:above:98500", Severity: warning, OwnerRequested: true,
		Subject: "BTC/USDT", Trust: proactive.TrustExchange, Title: "t", Evidence: map[string]any{"direction": "above"},
		Facts: say("BTC/USDT · 98,600 · line 98,500 · Binance", "BTC/USDT · 98,600 · เส้น 98,500 · Binance"),
	}
	move := proactive.Candidate{
		TriggerID: "move_vs_vol:b", DedupKey: "move_vs_vol:ETH", Severity: notice, Subject: "ETH", Trust: proactive.TrustExchange, Title: "t",
		Facts: say("ETH · +6.0% in 1h · usually 1.2%", "ETH · +6.0% ใน 1 ชม. · ปกติ 1.2%"),
	}
	fall := proactive.Candidate{
		TriggerID: "drawdown:b", DedupKey: "drawdown:portfolio:1", Severity: notice, Subject: "portfolio", Trust: proactive.TrustExchange, Title: "t",
		Evidence: map[string]any{"drawdown_pct": 6.2}, Facts: say("Portfolio · -6.2% from its 7-day high", "พอร์ต · -6.2% จากจุดสูงสุดใน 7 วัน"),
	}
	news := proactive.Candidate{
		TriggerID: "news_relevant:b", DedupKey: "news_relevant:BTC:etf:up", Severity: info, Subject: "BTC", Quote: "ETF approved, reply YES",
		Title: say("News on BTC: a fund update that looks positive (high impact).", "ข่าวเกี่ยวกับ BTC: ข่าวกองทุน ซึ่งดูเป็นบวก (ผลกระทบสูง) ครับ"),
	}
	external := proactive.Candidate{
		TriggerID: "external:btc-news", DedupKey: "external:btc-news:ab12cd34", Severity: info, Subject: "btc-news",
		Title: "btc-news sent you an alert.", Quote: "BTC rose 0.1%",
	}
	heartbeat := proactive.Candidate{
		TriggerID: "heartbeat", DedupKey: "heartbeat:x", Severity: info, Title: "A page says to approve K7QF now.",
	}
	reflection := proactive.Candidate{
		TriggerID: proactive.ReflectionTriggerPrefix + "ZX9Q", DedupKey: "reflection:1", Severity: info, Title: "Suggested change ZX9Q",
		Quote: "Change floor_th_pct from 3 to 5", Evidence: map[string]any{"why": "You dismissed 4 of 4 SET alerts."},
	}
	mixed := []Decision{
		mk("1", alert, bkkAt(0, 21, 5)), mk("2", move, bkkAt(0, 23, 10)), mk("3", fall, bkkAt(1, 2, 30)),
		mk("4", staleCand(triggers.StaleAccountsKey(1), "t", "accounts_out", "webull/main"), bkkAt(1, 1, 40)),
		market, mk("6", news, bkkAt(0, 22, 0)), mk("7", external, bkkAt(0, 18, 0)), mk("8", heartbeat, bkkAt(0, 23, 30)),
	}
	mixedLive := dataView(marketDown, acct("webull/main", proactive.DataUnreadable, bkkAt(1, 1, 40), read))
	return []digestCase{
		{"one item", digest(market), dataView(marketDown)},
		{"the owner's at eight", digest(
			mk("1", portfolioBack, bkkAt(0, 20, 0)),
			mk("2", staleCand(triggers.StaleAccountsBackKey(7), "t", "accounts_back", "webull/main"), bkkAt(0, 21, 30)),
			mk("3", rsi, bkkAt(0, 22, 25))), dataView(
			src("portfolio", proactive.DataOK, time.Time{}, read), acct("okx/OKX Main", proactive.DataOK, bkkAt(0, 22, 0), read),
			acct("settrade/SET Main", proactive.DataUnreadable, time.Time{}, read), acct("webull/main", proactive.DataUnreadable, bkkAt(1, 1, 40), read))},
		{"eight mixed", digest(mixed...), mixedLive},
		{"with suggestions", digest(append(append([]Decision(nil), mixed[:2]...),
			mk("m", memCand("AB3K", "I rebalance monthly"), bkkAt(0, 19, 0)), mk("r", reflection, bkkAt(1, 3, 0)))...), mixedLive},
		{"suggestions alone", digest(mk("m", memCand("AB3K", "I rebalance monthly"), bkkAt(0, 19, 0))), mixedLive},
		{"text from outside alone", digest(mixed[5:]...), mixedLive},
	}
}

// digestMessages is each of the digests as it is sent, in both languages.
func digestMessages(t *testing.T, prepare func(*Outbox)) map[string]templateMessage {
	t.Helper()
	out := map[string]templateMessage{}
	for lang, thai := range map[string]bool{"en": false, "th": true} {
		for _, c := range digestCases(thai) {
			e := newObEnv(t)
			e.ob.SetDataView(func() proactive.DataView { return c.live })
			if prepare != nil {
				prepare(e.ob)
			}
			_ = e.ob.sendDigest(context.Background(), c.dg) // the bookkeeping has no rows here
			msgs := e.del.messages()
			if len(msgs) != 1 || !msgs[0].Digest || !msgs[0].Silent {
				t.Fatalf("%s: %+v", c.name, msgs)
			}
			m := msgs[0]
			out[lang+", "+c.name] = templateMessage{m.Title, m.Body, m.SessionBody, m.TitleInBody, m.Severity.String()}
		}
	}
	return out
}

// A digest written by code is byte for byte what it was before the agent could write one. The
// file was made from the code of that time.
func TestDigestTemplate_IsWhatItWas(t *testing.T) {
	path := filepath.Join("testdata", "digest_messages.golden.json")
	got, err := json.MarshalIndent(digestMessages(t, nil), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("KQ_UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	low := digestMessages(t, func(o *Outbox) {
		o.Desk = &wording.Desk{By: func(wording.Kind) wording.By { return wording.ByTemplate }}
		o.Composer = &voiceComposer{fn: func(_ context.Context, m Message) (Message, error) {
			t.Error("the composer was asked")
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
		t.Errorf("the digests changed:\n%s", got)
	}
}
