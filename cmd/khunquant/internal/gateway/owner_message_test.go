package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/notify/notifytest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// The Thai paragraph a sweep's model wrote about the same outage: one long line.
const thaiCoverageText = "การติดตามพอร์ตตอนนี้ครอบคลุมได้เพียง Bitkub; บัญชี OKX, SET และ Webull อ่านข้อมูลไม่สำเร็จ " +
	"จึงยังยืนยันภาพรวมสินทรัพย์และความเสี่ยงทั้งพอร์ตไม่ได้ หากกำลังตัดสินใจเรื่องพอร์ตทั้งหมด " +
	"โปรดตรวจสถานะบัญชีเหล่านี้ให้กลับมาอ่านได้ก่อน แล้วค่อยเทียบสัดส่วนสินทรัพย์กับเป้าหมายที่ตั้งไว้อีกครั้ง"

const englishCoverageText = "Portfolio tracking covers only Bitkub right now; the OKX, SET and Webull accounts could not be read, " +
	"so the overall picture of your assets and risk cannot be confirmed yet and any figure for the whole portfolio is partial. " +
	"If you are about to decide something about the whole portfolio, check those accounts first and compare the weights with your targets afterwards."

// threeAccountsOut is the data_stale notice of three accounts that fail for different
// reasons, as the trigger words it.
func threeAccountsOut(t *testing.T, lang string) proactive.Candidate {
	t.Helper()
	ctx := context.Background()
	clk := perceptiontest.NewClock(partialStart)
	store, err := worldmodel.NewStore(ctx, nil, clk)
	if err != nil {
		t.Fatal(err)
	}
	f := triggers.PortfolioFactories(triggers.PortfolioConfig{
		Language: func() string { return lang },
		StaleSources: func() []triggers.StaleSource {
			return []triggers.StaleSource{{Name: "portfolio", ExpectedEvery: 15 * time.Minute}}
		},
	})[triggers.KindDataStale]
	tr, err := f(triggers.Spec{ID: "pf", Kind: triggers.KindDataStale, Mode: triggers.ModeLive, Origin: "test", Params: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.Apply(ctx, events.Event{
		ID: "s1", Kind: events.KindPerceptionPortfolioSnapshot, Time: clk.Now(),
		Source: events.Source{Component: "perception", Name: "portfolio"},
		Payload: sources.PortfolioSnapshotPayload{
			SnapshotID: 1, TakenAt: clk.Now(), Quote: "USDT", TotalValueUSD: 1000,
			ByClass:         map[string]float64{"crypto": 1000},
			Positions:       []sources.PortfolioPosition{{Asset: "BTC", Source: "bitkub", Class: "crypto", Value: 1000, Qty: 0.01}},
			MissingAccounts: []string{"okx/OKX Main", "settrade/SET Main", "webull/main"},
			MissingClasses: map[string]perception.FailureClass{
				"okx/OKX Main": perception.FailKeyRejected, "settrade/SET Main": perception.FailNotPermitted,
				"webull/main": perception.FailNeedsReauth,
			},
			ReadAccounts: []string{"bitkub/1"},
		},
		Trust: events.TrustPtr(proactive.TrustExchange),
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := tr.Evaluate(ctx, store.View(), d, &triggers.State{})
	if err != nil || len(cs) != 1 {
		t.Fatalf("candidates = %+v, %v", cs, err)
	}
	cs[0].TriggerID = "pf"
	return cs[0]
}

// sentTexts delivers items as one group through a real governor, outbox and notify
// service: the text the owner's chat gets and the copy the session keeps.
func sentTexts(t *testing.T, thai bool, comp attention.Composer, items ...attention.Item) (chat, session string) {
	t.Helper()
	ctx := context.Background()
	db := sqlitextest.Open(t)
	cfg := config.DefaultConfig()
	withOwner("1001")(cfg)
	clk := perceptiontest.NewClock(time.Date(2026, 3, 10, 12, 0, 0, 0, sweepBKK))
	profiles, err := intent.NewStore(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	acfg := config.AttentionConfig{Mode: config.ProactiveModeLive, DailyBudget: 50, DedupWindowHours: 24, GroupWindowSeconds: 60}
	gov, err := attention.New(db, profiles, acfg, config.ProactiveModeLive, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	sender, appender := &notifytest.Sender{}, &notifytest.Appender{}
	svc, err := notify.New(cfg, sender, appender, db, "main", clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	ob := attention.NewOutbox(gov, attentionDeliverer{svc: svc}, time.Minute, clk.Now)
	ob.Thai = func() bool { return thai }
	ob.Composer = comp
	for _, it := range items {
		if d, err := ob.Submit(ctx, it); err != nil || d.Disposition != proactive.DispNotify && d.Disposition != proactive.DispEscalate {
			t.Fatalf("submit %s: %+v, %v", it.Candidate.DedupKey, d, err)
		}
	}
	clk.Advance(time.Minute)
	if err := ob.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(ctx); err != nil {
		t.Fatal(err)
	}
	sent, kept := sender.Sent(), appender.Appends()
	if len(sent) != 1 || len(kept) != 1 {
		t.Fatalf("%d messages and %d session copies, want one of each", len(sent), len(kept))
	}
	return sent[0].Content, kept[0].Content
}

func coverageItem(t *testing.T, text string) attention.Item {
	t.Helper()
	it, ok, why := heartbeatItem(proactive.Decision{Kind: proactive.DecideNotify, Severity: proactive.SeverityWarning, DedupKey: "portfolio:coverage", Text: text})
	if !ok {
		t.Fatal(why)
	}
	return it
}

// squash drops the white space a layout adds, so that a text can be looked for whole.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// The message the owner got cut: three accounts that cannot be read, and a long paragraph
// of the sweep's model. All of it arrives, in either language.
func TestOwnerMessage_GroupArrivesWhole(t *testing.T) {
	for name, tc := range map[string]struct {
		lang, text string
	}{"thai": {intent.LanguageThai, thaiCoverageText}, "english": {intent.LanguageEnglish, englishCoverageText}} {
		t.Run(name, func(t *testing.T) {
			acc := threeAccountsOut(t, tc.lang)
			chat, session := sentTexts(t, tc.lang == intent.LanguageThai, nil, attention.Item{Candidate: acc}, coverageItem(t, tc.text))
			t.Logf("chat:\n%s\n\nsession:\n%s", chat, session)
			for _, got := range []string{chat, session} {
				if strings.Contains(got, "…") {
					t.Errorf("something is cut:\n%s", got)
				}
				for _, line := range strings.Split(acc.Detail, "\n") {
					if !strings.Contains(got, line) {
						t.Errorf("lacks the line %q", line)
					}
				}
				if !strings.Contains(squash(got), tc.text) {
					t.Errorf("lacks the whole paragraph")
				}
			}
			// No lead line: the message starts with the first fact.
			if !strings.HasPrefix(chat, "• "+acc.Title+"\n") || strings.Count(chat, acc.Title) != 1 {
				t.Errorf("the message starts with %q", chat[:min(len(chat), 200)])
			}
		})
	}
}

// noteComposer leads every message with one note, as the model's composer does.
type noteComposer string

func (n noteComposer) Compose(_ context.Context, m attention.Message, _ []attention.Item) (attention.Message, error) {
	m.Note = string(n)
	return m, nil
}

// In the agent's voice the same message starts with its words. The accounts' own sentence is
// not repeated under them, but every line that says what to do is, and the heartbeat's text
// stays whole.
func TestOwnerMessage_GroupInTheAgentsVoice(t *testing.T) {
	for name, tc := range map[string]struct{ lang, text, said, facts string }{
		"thai": {
			intent.LanguageThai, thaiCoverageText,
			"เช้านี้มีเรื่องการเชื่อมต่อบัญชีที่อยากให้ดูหน่อยครับ พอร์ตที่ผมเห็นตอนนี้ยังไม่ครบ", "บัญชีที่อ่านไม่ได้: 3",
		},
		"english": {
			intent.LanguageEnglish, englishCoverageText,
			"Three of your accounts have gone dark on me, so what I see of the portfolio is only a part of it.", "Accounts I can't read: 3",
		},
	} {
		t.Run(name, func(t *testing.T) {
			thai := tc.lang == intent.LanguageThai
			acc := threeAccountsOut(t, tc.lang)
			comp, runner := voiceOf(thai, tc.said, nil)
			chat, session := sentTexts(t, thai, comp, attention.Item{Candidate: acc}, coverageItem(t, tc.text))
			t.Logf("chat:\n%s\n\nsession:\n%s", chat, session)
			body := "• " + tc.facts + "\n  " + strings.ReplaceAll(acc.Detail, "\n", "\n  ") + "\n• "
			if !strings.HasPrefix(chat, tc.said+"\n\n──────────\n\n"+body) || !strings.Contains(session, "\n"+attention.SessionNoteMark+tc.said+"\n\n"+body) {
				t.Errorf("want it to start with\n%s", tc.said+"\n\n──────────\n\n"+body)
			}
			if strings.Contains(chat, acc.Title) || !strings.HasSuffix(squash(chat), tc.text) {
				t.Error("the sentence is repeated, or the paragraph is not whole")
			}
			// The heartbeat's own text may come from anywhere: the turn is not given it.
			for _, c := range runner.requests()[0].Candidates {
				if strings.Contains(c.Title, tc.text[:20]) {
					t.Errorf("the turn was given %q", c.Title)
				}
			}
		})
	}
}

// The longest group under the longest note fits what notify accepts, in the chat and in the
// session copy: notify cuts nothing of it.
func TestOwnerMessage_LongestGroupWithTheLongestNoteIsNotCut(t *testing.T) {
	var items []attention.Item
	for i := range 12 {
		c := proactive.Candidate{
			TriggerID: "t", DedupKey: "k" + string(rune('a'+i)), Severity: proactive.SeverityWarning, Compose: proactive.ComposeLLM,
			Title: "Alert " + string(rune('a'+i)), Trust: proactive.TrustExchange,
			Detail: strings.Repeat(strings.Repeat("w ", 40)+"\n", 6), Quote: strings.Repeat("q ", 250),
		}
		items = append(items, attention.Item{Candidate: c})
	}
	note := strings.TrimSpace(strings.Repeat("ก ", attention.MaxNoteRunes/2))
	chat, session := sentTexts(t, true, noteComposer(note), items...)
	for name, got := range map[string]string{"chat": chat, "session": session} {
		if strings.Contains(got, "…") || !strings.Contains(got, note) || !strings.Contains(got, "• Alert l") {
			t.Errorf("%s is cut (%d characters):\n%s", name, len([]rune(got)), got)
		}
	}
	if !strings.HasSuffix(session, attention.SessionWithheld) {
		t.Errorf("the session copy lost its last sentence: %q", session[max(0, len(session)-200):])
	}
}

// A heartbeat line longer than a title is divided, and its question still ends the message.
func TestHeartbeatItem_LongLineIsDividedNotCut(t *testing.T) {
	for name, text := range map[string]string{
		"thai": thaiCoverageText, "english": englishCoverageText, "no space": strings.Repeat("ราคา", 120),
	} {
		t.Run(name, func(t *testing.T) {
			it, ok, why := heartbeatItem(proactive.Decision{
				Kind: proactive.DecideAsk, Severity: proactive.SeverityNotice, Text: text + "\nSecond line.", Question: "Shall I look?",
			})
			if !ok {
				t.Fatal(why)
			}
			if n := len([]rune(it.Candidate.Title)); n > 200 || n == 0 {
				t.Errorf("title is %d characters", n)
			}
			if got := it.Candidate.Title + it.TitleRest; got != text {
				t.Errorf("title and rest = %q", got)
			}
			if it.Prose != "Second line.\nShall I look?" {
				t.Errorf("prose = %q", it.Prose)
			}
			chat, session := sentTexts(t, false, nil, it)
			for _, got := range []string{chat, session} {
				if strings.Contains(got, "…") || !strings.HasSuffix(got, "Shall I look?") ||
					!strings.Contains(strings.Join(strings.Fields(got), ""), strings.Join(strings.Fields(text), "")) {
					t.Errorf("delivered text is not whole:\n%s", got)
				}
			}
		})
	}
}
