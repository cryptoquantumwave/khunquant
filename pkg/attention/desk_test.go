package attention

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// newsByTemplate is the owner who wants everything from the agent but the news. counted has
// what was told of each message that was the agent's to write.
func newsByTemplate(e *obEnv, counted *[]string) *voiceComposer {
	comp := &voiceComposer{fn: saying("Hello there.")}
	e.ob.Composer = comp
	e.ob.Desk = &wording.Desk{
		By: func(k wording.Kind) wording.By {
			if k == wording.News {
				return wording.ByTemplate
			}
			return wording.ByAgent
		},
		Count: func(why wording.Reason, kinds ...wording.Kind) {
			*counted = append(*counted, fmt.Sprintf("%v %s", kinds, string(why)))
		},
	}
	return comp
}

// The writer follows the kinds in a message. One of them from the template keeps the message
// away from the model, and that goes for an explanation as well.
func TestOutbox_TheWriterFollowsTheKinds(t *testing.T) {
	alert, move, news := withTrigger("price_cross:1"), withTrigger("move_vs_vol:1"), withTrigger("news_relevant:1")
	for name, tc := range map[string]struct {
		cands   []proactive.Candidate
		agent   bool
		counted string
	}{
		"the agent's":           {[]proactive.Candidate{cand("a", notice, alert), cand("b", notice, move), cand("c", notice, alert)}, true, "[alerts market] "},
		"the template's":        {[]proactive.Candidate{cand("a", notice, news)}, false, ""},
		"both":                  {[]proactive.Candidate{cand("a", warning, alert), cand("b", notice, news)}, false, ""},
		"to explain":            {[]proactive.Candidate{cand("a", warning, move, composeLLM)}, true, "[market] "},
		"to explain, the other": {[]proactive.Candidate{cand("a", warning, news, composeLLM)}, false, ""},
		"protective":            {[]proactive.Candidate{cand("a", critical, move, protective)}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, counted := newObEnv(t), []string{}
			comp := newsByTemplate(e, &counted)
			for _, c := range tc.cands {
				e.submit(c)
			}
			e.tickAt(e.clock.Now().Add(time.Minute))
			msgs := e.del.messages()
			if len(msgs) != 1 {
				t.Fatalf("%d messages", len(msgs))
			}
			if got := strings.HasPrefix(msgs[0].Body, "Hello there."); got != tc.agent || (comp.calls() > 0) != tc.agent {
				t.Errorf("agent %v, asked %v: %+v", got, comp.asked, msgs[0])
			}
			if got := strings.Join(counted, ";"); got != tc.counted {
				t.Errorf("counted %q, want %q", got, tc.counted)
			}
		})
	}
}

// Whatever keeps the agent from writing is counted with its reason, once, when the message has
// gone out, however many times it was tried.
func TestOutbox_CountsWhyTheTemplateWentOut(t *testing.T) {
	for want, set := range map[wording.Reason]func(e *obEnv, c *voiceComposer){
		wording.ReasonFailed: func(_ *obEnv, c *voiceComposer) {
			c.fn = func(context.Context, Message) (Message, error) { return Message{}, errors.New("down") }
		},
		wording.ReasonBudget: func(_ *obEnv, c *voiceComposer) {
			c.fn = func(context.Context, Message) (Message, error) { return Message{}, fmt.Errorf("x: %w", proactive.ErrBudgetSpent) }
		},
		wording.ReasonRefused: func(_ *obEnv, c *voiceComposer) { c.fn = saying("It is at 71234.") },
		wording.ReasonSilent:  func(_ *obEnv, c *voiceComposer) { c.fn = saying("") },
		wording.ReasonUnsuitable: func(_ *obEnv, c *voiceComposer) {
			c.fn = func(_ context.Context, m Message) (Message, error) { m.Why = wording.ReasonUnsuitable; return m, nil }
		},
		wording.ReasonOff: func(e *obEnv, _ *voiceComposer) {
			e.ob.Desk.Blocked = func() wording.Reason { return wording.ReasonOff }
		},
	} {
		t.Run(string(want), func(t *testing.T) {
			e, counted := newObEnv(t), []string{}
			set(e, newsByTemplate(e, &counted))
			e.del.setFn(failing)
			e.submit(cand("a", notice, withTrigger("price_cross:1")))
			e.tickAt(e.clock.Now().Add(time.Minute))
			if len(counted) != 0 {
				t.Errorf("counted before it was delivered: %v", counted)
			}
			e.del.setFn(nil)
			e.tickAt(e.clock.Now().Add(time.Minute))
			if got := strings.Join(counted, ";"); got != "[alerts] "+string(want) {
				t.Errorf("counted %q", got)
			}
			if msgs := e.del.messages(); msgs[len(msgs)-1].Title != "title a" || msgs[len(msgs)-1].Body != "" {
				t.Errorf("messages %+v", msgs)
			}
		})
	}
}
