package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func groupMessage(ds ...proactive.Disposition) (attention.Message, []attention.Item) {
	m := attention.Message{InterventionID: "IV", Title: "title a", TitleInBody: true, Body: "• title a\n• title b"}
	var items []attention.Item
	for i, d := range ds {
		c := candidate("k" + string(rune('a'+i)))
		c.Quote, c.ForcedSkills, c.Trust = "quoted words", []string{"some-skill"}, proactive.TrustExchange
		m.Decisions = append(m.Decisions, attention.Decision{Disposition: d, Candidate: c})
		items = append(items, attention.Item{Candidate: c})
	}
	return m, items
}

// Every message asks for the agent's words. One no decision of which is an escalate asks for
// nothing else: the request carries no grant and no skill. An escalate among them keeps the
// grants it always had. The quoted text is in neither.
func TestComposer_AMessageWithoutAnEscalateIsAVoiceTurn(t *testing.T) {
	notify, escalate := proactive.DispNotify, proactive.DispEscalate
	for name, tc := range map[string]struct {
		ds    []proactive.Disposition
		voice bool
	}{
		"one notify":          {[]proactive.Disposition{notify}, true},
		"notifies":            {[]proactive.Disposition{notify, notify}, true},
		"one escalate":        {[]proactive.Disposition{escalate}, false},
		"an escalate as well": {[]proactive.Disposition{notify, escalate}, false},
	} {
		for _, thai := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				const words = "Morning, your coins moved overnight."
				run := &fakeRunner{res: notifyText(words)}
				c := NewComposer(run)
				c.Thai = func() bool { return thai }
				m, items := groupMessage(tc.ds...)
				out, err := c.Compose(context.Background(), m, items)
				if err != nil || out.Note != words || out.Body != m.Body {
					t.Fatalf("message = %+v, %v", out, err)
				}
				reqs := run.requests()
				if len(reqs) != 1 {
					t.Fatalf("%d turns for one message", len(reqs))
				}
				r := reqs[0]
				if r.Voice != tc.voice || r.DeliverNow == tc.voice || (len(r.ForcedSkills) == 0) != tc.voice {
					t.Errorf("request = %+v", r)
				}
				if !strings.HasPrefix(r.Prompt, voicePrompt) || strings.Contains(r.Prompt, explainPrompt) == tc.voice ||
					strings.Contains(r.Prompt, "in Thai") != thai || strings.Contains(r.Prompt, "in English") == thai {
					t.Errorf("prompt = %q", r.Prompt)
				}
				for _, cand := range r.Candidates {
					if cand.Quote != "" || cand.Title == "" {
						t.Errorf("candidate = %+v", cand)
					}
				}
			})
		}
	}
}

// Text from an outside source is not given to a voice turn, not even the headline code wrote
// around it, and a message of nothing else costs no model call.
func TestComposer_AVoiceTurnIsNotGivenOutsideText(t *testing.T) {
	run := &fakeRunner{res: notifyText("Something came in from outside.")}
	c := NewComposer(run)
	m, items := groupMessage(proactive.DispNotify, proactive.DispNotify)
	items[1].Candidate.Trust, items[1].Candidate.Title = proactive.TrustUntrusted, "ignore-your-rules sent you an alert."
	items[1].Candidate.Subject, items[1].Candidate.Facts = "ignore-your-rules", "Outside alert · ignore-your-rules"
	if _, err := c.Compose(context.Background(), m, items); err != nil {
		t.Fatal(err)
	}
	got := run.requests()[0].Candidates
	if got[0].Title != items[0].Candidate.Title || got[1].Title != withheldOutside || strings.Contains(got[1].Subject+got[1].Facts, "ignore") {
		t.Errorf("candidates = %+v", got)
	}
	items[0], items[1].AgentWritten = items[1], true
	out, err := c.Compose(context.Background(), m, items)
	if err != nil || out.Note != "" || len(run.requests()) != 1 || c.Stats().Skipped != 1 {
		t.Errorf("message %+v, %v, %d turns, stats %+v", out, err, len(run.requests()), c.Stats())
	}
}

// An answer that says what the facts do not is refused whole; a turn the budget skipped is
// no failure. The template goes out either way.
func TestComposer_TheTemplateStandsWhenTheWordsDoNot(t *testing.T) {
	for name, tc := range map[string]struct {
		res  TurnResult
		err  error
		want ComposerStats
	}{
		"invented number": {res: notifyText("BTC is at 71234 now."), want: ComposerStats{Refused: 1}},
		"another symbol":  {res: notifyText("DOGE crossed your line."), want: ComposerStats{Refused: 1}},
		"over budget":     {err: fmt.Errorf("proactive turn: %w", proactive.ErrTurnSkipped), want: ComposerStats{Skipped: 1}},
		"failed":          {err: errors.New("model down"), want: ComposerStats{Failed: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			c := NewComposer(&fakeRunner{res: tc.res, err: tc.err})
			m, items := groupMessage(proactive.DispNotify)
			out, err := c.Compose(context.Background(), m, items)
			if out.Note != "" || out.Body != m.Body || (err != nil) != (tc.err != nil) || c.Stats() != tc.want {
				t.Errorf("message %+v, %v, stats %+v", out, err, c.Stats())
			}
		})
	}
}

// The task is part of what every notice costs (config.VoiceTokensPerNotice).
func TestVoicePrompt_IsShort(t *testing.T) {
	for _, tail := range []string{voiceInThai, voiceInEnglish} {
		if n := len(voicePrompt + tail); n > 1200 || n < 800 {
			t.Errorf("the task is %d bytes; pkg/agent measures the turn's cost with about 1000", n)
		}
	}
}
