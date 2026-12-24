package engine

import (
	"context"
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
		c.Quote, c.ForcedSkills = "quoted words", []string{"some-skill"}
		m.Decisions = append(m.Decisions, attention.Decision{Disposition: d, Candidate: c})
		items = append(items, attention.Item{Candidate: c})
	}
	return m, items
}

// A group no decision of which is an escalate is asked for an opening: the request says so,
// carries no grant and no skill, and never the quoted text. An escalate among them keeps the
// request it always had.
func TestComposer_AGroupWithoutAnEscalateAsksForAnOpening(t *testing.T) {
	for name, tc := range map[string]struct {
		ds      []proactive.Disposition
		opening bool
	}{
		"notifies":            {[]proactive.Disposition{proactive.DispNotify, proactive.DispNotify}, true},
		"an escalate as well": {[]proactive.Disposition{proactive.DispNotify, proactive.DispEscalate}, false},
	} {
		for _, thai := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				run := &fakeRunner{res: notifyText("Morning, two things came up overnight.")}
				c := NewComposer(run)
				c.Thai = func() bool { return thai }
				m, items := groupMessage(tc.ds...)
				out, err := c.Compose(context.Background(), m, items)
				if err != nil || out.Note != "Morning, two things came up overnight." || out.Body != m.Body {
					t.Fatalf("message = %+v, %v", out, err)
				}
				reqs := run.requests()
				if len(reqs) != 1 {
					t.Fatalf("%d turns for one message", len(reqs))
				}
				r := reqs[0]
				if r.Opening != tc.opening || r.DeliverNow == tc.opening || (len(r.ForcedSkills) == 0) != tc.opening {
					t.Errorf("request = %+v", r)
				}
				if strings.HasPrefix(r.Prompt, openingPrompt) != tc.opening ||
					strings.Contains(r.Prompt, "in Thai") != thai || strings.Contains(r.Prompt, "in English") == thai {
					t.Errorf("prompt = %q", r.Prompt)
				}
				if len(r.Candidates) != 2 || r.Candidates[0].Quote != "" || r.Candidates[1].Quote != "" {
					t.Errorf("candidates = %+v", r.Candidates)
				}
			})
		}
	}
}
