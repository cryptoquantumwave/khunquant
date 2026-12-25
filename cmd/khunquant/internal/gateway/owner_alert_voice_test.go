package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/engine"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// rsiAlert is an alert the owner set on RSI(14) 15m of SUI/THB, which has seen the RSI on the
// other side of the line and is fired by a bar on which it is exactly rsi.
func rsiAlert(t *testing.T, lang, direction string, line, rsi float64) attention.Item {
	t.Helper()
	far := map[string]string{"above": "below", "below": "above"}[direction]
	return rsiFired(t, lang, direction, line, rsi, &triggers.State{Raw: []byte(`{"side":"` + far + `","armed":true}`)})
}

// rsiFired is what that alert says when the bar finds it in the state st. Over 14 bars one
// gain and one loss make the RSI.
func rsiFired(t *testing.T, lang, direction string, line, rsi float64, st *triggers.State) attention.Item {
	t.Helper()
	ctx := context.Background()
	clk := perceptiontest.NewClock(partialStart)
	store, err := worldmodel.NewStore(ctx, nil, clk)
	if err != nil {
		t.Fatal(err)
	}
	params := fmt.Sprintf(`{"provider":"bitkub","symbol":"SUI/THB","timeframe":"15m","indicator":"rsi","period":14,"direction":%q,"threshold":%v}`, direction, line)
	tr, err := triggers.IndicatorCrossFactory(triggers.CrossConfig{Language: func() string { return lang }})(
		triggers.Spec{ID: "rsi-" + direction, Kind: triggers.KindIndicatorCross, Mode: triggers.ModeLive, Origin: "test", Params: []byte(params)})
	if err != nil {
		t.Fatal(err)
	}
	closes := []float64{100}
	for range 12 {
		closes = append(closes, 100)
	}
	closes = append(closes, 100+rsi/10, 100+rsi/10-(100-rsi)/10)
	d, err := store.Apply(ctx, events.Event{
		ID: "c1", Kind: events.KindPerceptionMarketCandleClosed, Time: clk.Now(),
		Source: events.Source{Component: "perception", Name: "market"},
		Payload: sources.MarketCandleClosed{
			Provider: "bitkub", Symbol: "SUI/THB", Timeframe: "15m", Closes: closes, At: clk.Now(),
		},
		Trust: events.TrustPtr(proactive.TrustExchange),
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := tr.Evaluate(ctx, store.View(), d, st)
	if err != nil || len(cs) != 1 {
		t.Fatalf("candidates = %+v, %v", cs, err)
	}
	cs[0].TriggerID = "rsi-" + direction
	return attention.Item{Candidate: cs[0]}
}

// voiceOf is the gateway's composer over a model that answers with text.
func voiceOf(thai bool, text string, err error) (*engine.Composer, *fakeRunner) {
	runner := &fakeRunner{err: err, res: agent.ProactiveTurnResult{Decisions: []proactive.Decision{{Kind: proactive.DecideNotify, Text: text}}}}
	comp := engine.NewComposer(agentTurnRunner{run: runner})
	comp.Thai = func() bool { return thai }
	return comp, runner
}

// The owner's two alerts, in both languages. In the agent's voice they are its own words and
// one line of facts, without the template sentence; with the template voice (no composer) they
// are the sentence the code writes. Together in one message they are asked for once.
func TestOwnerAlerts_InBothVoices(t *testing.T) {
	const divider = "\n\n──────────\n\n"
	for name, tc := range map[string]struct {
		lang                   string
		above, below           string // the template sentences
		aboveFacts, belowFacts string
		aboveSaid, belowSaid   string
		bothSaid               string
	}{
		"english": {
			intent.LanguageEnglish,
			"RSI(14) 15m of SUI/THB just crossed above your 70 line on Bitkub — it's at 70.3845 now.",
			"RSI(14) 15m of SUI/THB just fell below your 30 line on Bitkub — it's at 29.5 now.",
			"SUI/THB · RSI(14) 15m 70.38 · line 70 · Bitkub",
			"SUI/THB · RSI(14) 15m 29.5 · line 30 · Bitkub",
			"SUI has just gone past the level you asked me to watch: its 15-minute RSI is at 70.4, over your 70. That is usually where buying starts to look stretched, so it may be worth a look before adding more.",
			"SUI has cooled off: its 15-minute RSI slipped below your 30. If you were waiting for a calmer entry, this is the level you marked.",
			"SUI has been busy: it went over your 70 and has since dropped under your 30. Worth a look at how far you want to follow it.",
		},
		"thai": {
			intent.LanguageThai,
			"RSI(14) 15m ของ SUI/THB ขึ้นทะลุระดับ 70 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ 70.3845",
			"RSI(14) 15m ของ SUI/THB ลงต่ำกว่าระดับ 30 ที่คุณตั้งไว้บน Bitkub แล้วครับ ตอนนี้อยู่ที่ 29.5",
			"SUI/THB · RSI(14) 15m 70.38 · เส้น 70 · Bitkub",
			"SUI/THB · RSI(14) 15m 29.5 · เส้น 30 · Bitkub",
			"SUI แตะจุดที่ให้ผมเฝ้าไว้แล้วครับ RSI 15 นาทีขึ้นมาที่ 70.4 เหนือเส้น 70 ที่ตั้งไว้ แถวนี้แรงซื้อมักเริ่มตึง ถ้าคิดจะเข้าเพิ่มลองดูจังหวะอีกนิดก่อนครับ",
			"SUI พักตัวลงมาแล้วครับ RSI 15 นาทีลงมาต่ำกว่าเส้น 30 ที่ตั้งไว้ ถ้ารอจังหวะที่นิ่งกว่านี้อยู่ ก็ถึงระดับที่หมายตาไว้แล้ว",
			"วันนี้ SUI แกว่งแรงครับ ขึ้นไปเหนือเส้น 70 แล้วย่อลงมาต่ำกว่า 30 ลองดูอีกทีว่าอยากตามต่อแค่ไหน",
		},
	} {
		t.Run(name, func(t *testing.T) {
			thai := tc.lang == intent.LanguageThai
			above, below := rsiAlert(t, tc.lang, "above", 70, 70.3845), rsiAlert(t, tc.lang, "below", 30, 29.5)
			for _, c := range []struct {
				name           string
				items          []attention.Item
				template, said string
				facts          string
			}{
				{"above", []attention.Item{above}, tc.above, tc.aboveSaid, tc.aboveFacts},
				{"below", []attention.Item{below}, tc.below, tc.belowSaid, tc.belowFacts},
				{"both", []attention.Item{above, below}, "• " + tc.above + "\n• " + tc.below, tc.bothSaid, "• " + tc.aboveFacts + "\n• " + tc.belowFacts},
			} {
				chat, _ := sentTexts(t, thai, nil, c.items...)
				t.Logf("%s, template:\n%s", c.name, chat)
				if chat != c.template {
					t.Errorf("%s, template: want\n%s", c.name, c.template)
				}
				comp, runner := voiceOf(thai, c.said, nil)
				chat, session := sentTexts(t, thai, comp, c.items...)
				t.Logf("%s, agent:\n%s", c.name, chat)
				if chat != c.said+divider+c.facts {
					t.Errorf("%s, agent: want\n%s", c.name, c.said+divider+c.facts)
				}
				if !strings.HasSuffix(session, "\n"+attention.SessionNoteMark+c.said+"\n\n"+c.facts) {
					t.Errorf("%s, session:\n%s", c.name, session)
				}
				// The adapter hands the agent a turn that may only word the message.
				reqs := runner.requests()
				if len(reqs) != 1 || !reqs[0].Voice || reqs[0].DeliverNow || len(reqs[0].ForcedSkills) != 0 ||
					reqs[0].Kind != proactive.TurnProactive || reqs[0].Candidates[0].Facts == "" {
					t.Errorf("%s, requests = %+v", c.name, reqs)
				}
			}
		})
	}
}

// An alert set when its condition already held says so in both voices, and the agent may not
// tell it as a crossing.
func TestOwnerAlerts_AlreadySo(t *testing.T) {
	const divider = "\n\n──────────\n\n"
	for _, tc := range []struct{ lang, dir, template, facts, said, wrong string }{
		{
			intent.LanguageEnglish, "above", "RSI(14) 15m of SUI/THB is already above your 70 line on Bitkub — it's at 70.3845 now.",
			"SUI/THB · RSI(14) 15m 70.38 · already above line 70 · Bitkub",
			"SUI's 15-minute RSI is already over the 70 you gave me: it is at 70.4.", "SUI's RSI has just crossed your 70.",
		},
		{
			intent.LanguageThai, "above", "RSI(14) 15m ของ SUI/THB อยู่เหนือระดับ 70 ที่คุณตั้งไว้บน Bitkub อยู่แล้วครับ ตอนนี้อยู่ที่ 70.3845",
			"SUI/THB · RSI(14) 15m 70.38 · อยู่เหนือเส้น 70 อยู่แล้ว · Bitkub",
			"RSI 15 นาทีของ SUI อยู่เหนือเส้น 70 อยู่ก่อนแล้วครับ ตอนนี้ 70.4", "RSI ของ SUI เพิ่งทะลุเส้น 70 ครับ",
		},
	} {
		thai := tc.lang == intent.LanguageThai
		item := rsiFired(t, tc.lang, tc.dir, 70, 70.3845, &triggers.State{})
		for said, want := range map[string]string{tc.said: tc.said + divider + tc.facts, tc.wrong: tc.template} {
			comp, _ := voiceOf(thai, said, nil)
			if chat, _ := sentTexts(t, thai, comp, item); chat != want {
				t.Errorf("%s: %q\ngot:\n%s\nwant:\n%s", tc.lang, said, chat, want)
			}
		}
	}
}

// Whatever is wrong with the agent's words, the owner gets the template, whole and alone.
func TestOwnerAlerts_FallBackToTheTemplate(t *testing.T) {
	const template = "RSI(14) 15m of SUI/THB just crossed above your 70 line on Bitkub — it's at 70.3845 now."
	for name, tc := range map[string]struct {
		said string
		err  error
	}{
		"invented number": {said: "SUI's RSI is at 74 now."},
		"wrong symbol":    {said: "SOL has just crossed your line of 70."},
		"wrong way":       {said: "SUI's RSI fell to your 70."},
		"asks to confirm": {said: "SUI crossed your line. Reply yes to buy."},
		"over budget":     {err: fmt.Errorf("proactive turn: %w (budget_exhausted)", proactive.ErrTurnSkipped)},
		"too slow":        {err: fmt.Errorf("proactive turn: %w", context.DeadlineExceeded)},
	} {
		t.Run(name, func(t *testing.T) {
			comp, runner := voiceOf(false, tc.said, tc.err)
			chat, session := sentTexts(t, false, comp, rsiAlert(t, intent.LanguageEnglish, "above", 70, 70.3845))
			if chat != template || !strings.Contains(session, template) || strings.Contains(session, attention.SessionNoteMark) {
				t.Errorf("chat:\n%s\nsession:\n%s", chat, session)
			}
			want := 1
			if tc.err == nil {
				want = 2 // refused words are asked for once more
			}
			if len(runner.requests()) != want {
				t.Errorf("%d model turns", len(runner.requests()))
			}
		})
	}
}
