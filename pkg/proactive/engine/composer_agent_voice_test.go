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
		"invented number": {res: notifyText("BTC is at 71234 now."), want: ComposerStats{Refused: 1, Retried: 1}},
		"another symbol":  {res: notifyText("DOGE crossed your line."), want: ComposerStats{Refused: 1, Retried: 1}},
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

// scriptedRunner answers each turn with the next of its results, and remembers the requests.
type scriptedRunner struct {
	reqs []TurnRequest
	res  []TurnResult
	errs map[int]error
}

func (r *scriptedRunner) RunProactiveTurn(_ context.Context, req TurnRequest) (TurnResult, error) {
	i := len(r.reqs)
	r.reqs = append(r.reqs, req)
	if err := r.errs[i]; err != nil {
		return TurnResult{}, err
	}
	return r.res[min(i, len(r.res)-1)], nil
}

// Words that are refused are asked for once more, and only once, in a turn that may do nothing
// but word the message, whatever the first turn was. It is told which rule was broken and not
// what the model wrote.
func TestComposer_ARefusedTextGetsOneMoreTry(t *testing.T) {
	const good = "Your coin moved overnight."
	bad, worse := "Please confirm the zebra order.", "It is at 71234 now."
	for name, tc := range map[string]struct {
		d     proactive.Disposition
		texts []string
		errs  map[int]error
		note  string
		want  ComposerStats
	}{
		"the second is good":         {proactive.DispNotify, []string{bad, good}, nil, good, ComposerStats{Composed: 1, Retried: 1}},
		"the second is refused too":  {proactive.DispNotify, []string{bad, worse, good}, nil, "", ComposerStats{Refused: 1, Retried: 1}},
		"no budget for the second":   {proactive.DispNotify, []string{bad, good}, map[int]error{1: proactive.ErrTurnSkipped}, "", ComposerStats{Refused: 1, Retried: 1}},
		"the second says nothing":    {proactive.DispNotify, []string{bad, ""}, nil, "", ComposerStats{Silent: 1, Retried: 1}},
		"an explanation was refused": {proactive.DispEscalate, []string{bad, good}, nil, good, ComposerStats{Composed: 1, Retried: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			run := &scriptedRunner{errs: tc.errs}
			for _, s := range tc.texts {
				run.res = append(run.res, notifyText(s))
			}
			c := NewComposer(run)
			m, items := groupMessage(tc.d)
			out, err := c.Compose(context.Background(), m, items)
			if err != nil || out.Note != tc.note || out.Body != m.Body || c.Stats() != tc.want {
				t.Errorf("message %+v, %v, stats %+v", out, err, c.Stats())
			}
			if len(run.reqs) != 2 {
				t.Fatalf("%d turns", len(run.reqs))
			}
			first, second := run.reqs[0], run.reqs[1]
			if first.Voice != (tc.d == proactive.DispNotify) || !second.Voice || second.DeliverNow || len(second.ForcedSkills) != 0 {
				t.Errorf("first %+v\nsecond %+v", first, second)
			}
			if !strings.Contains(second.Prompt, attention.RuleApproval.Phrase()) || strings.Contains(second.Prompt, "zebra") || strings.Contains(first.Prompt, "written this message once") {
				t.Errorf("second prompt = %q", second.Prompt)
			}
		})
	}
}

// The daily digest has a task of its own, and is asked for as every message is: a turn that may
// do nothing but word it, a refused text asked for once more.
func TestComposer_TheDigestIsAVoiceTurnWithItsOwnTask(t *testing.T) {
	run := &scriptedRunner{res: []TurnResult{notifyText("All is well."), notifyText("I have had no market data since 04:59.")}}
	c := NewComposer(run)
	m := attention.Message{InterventionID: "IV", Digest: true, Title: "Daily digest", Body: "• secret", Decisions: []attention.Decision{
		{Disposition: proactive.DispDigest, Candidate: proactive.Candidate{Title: "raw candidate"}}}}
	items := []attention.Item{{Say: [][]string{{"market"}}, Candidate: proactive.Candidate{
		ID: "d1", Subject: "Market data", Facts: "Market data: paused since 04:59", Trust: proactive.TrustSystem}}}
	out, err := c.Compose(context.Background(), m, items)
	if err != nil || out.Note != "I have had no market data since 04:59." || out.Body != m.Body || len(run.reqs) != 2 {
		t.Fatalf("message %+v, %v, %d turns", out, err, len(run.reqs))
	}
	for i, r := range run.reqs {
		if !r.Voice || r.DeliverNow || !strings.HasPrefix(r.Prompt, digestPrompt) || strings.Contains(r.Prompt, attention.RuleLeftOut.Phrase()) != (i == 1) {
			t.Errorf("request %d: %+v", i, r)
		}
		if s := fmt.Sprintf("%+v", r); strings.Contains(s, "secret") || strings.Contains(s, "raw candidate") || len(r.Candidates) != 1 {
			t.Errorf("request %d has more than the lines: %s", i, s)
		}
	}
}

// The task is part of what every notice costs (config.VoiceTokensPerNotice).
func TestVoicePrompt_IsShort(t *testing.T) {
	for _, tail := range []string{voiceInThai, voiceInEnglish} {
		if n := len(voicePrompt + tail); n > 1200 || n < 800 {
			t.Errorf("the task is %d bytes; pkg/agent measures the turn's cost with about 1000", n)
		}
		if n := len(digestPrompt + tail); n > 1800 {
			t.Errorf("the task of the digest is %d bytes", n)
		}
	}
}
