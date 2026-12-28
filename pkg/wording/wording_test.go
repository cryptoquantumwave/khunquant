package wording

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

type writerFunc func(m Message) (Written, error)

func (f writerFunc) Write(_ context.Context, m Message) (Written, error) { return f(m) }

func TestDeclare_NeedsATemplate(t *testing.T) {
	for name, ss := range map[string][]Spec{
		"no template": {{Kind: "x", Choice: Switchable}},
		"no name":     {{Template: "a:b"}},
		"twice":       {{Kind: "x", Template: "a:b"}, {Kind: "x", Template: "a:b"}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: declared", name)
				}
			}()
			declare(ss...)
		}()
	}
}

func TestOfCandidate(t *testing.T) {
	for id, want := range map[string]Kind{
		"price_cross:01J": Alerts, "time_at:x": Alerts, "drawdown:builtin": Market, "news_relevant:builtin": News,
		"data_stale:builtin": Connection, "dn_recover:12": DeltaNeutral, "heartbeat": BackgroundCheck, "": System, "somebody:new": System,
	} {
		if got := OfCandidate(proactive.Candidate{TriggerID: id, Severity: proactive.SeverityCritical}); got != want {
			t.Errorf("%q is %s, want %s", id, got, want)
		}
	}
	if got := OfCandidate(proactive.Candidate{TriggerID: "liquidation_distance:b", Severity: proactive.SeverityCritical, Protective: true}); got != Protective {
		t.Errorf("a protective Critical is %s", got)
	}
}

func TestTally_Take(t *testing.T) {
	var tally Tally
	for i := range MaxWordedADay + 2 {
		if got := tally.Take("today", DCA, "plan 3"); got != (i < MaxWordedADay) {
			t.Errorf("take %d: %v", i+1, got)
		}
		tally.Add("today", "", DCA)
	}
	if !tally.Take("today", DCA, "plan 4") || !tally.Take("today", DeltaNeutral, "plan 3") || !tally.Take("tomorrow", DCA, "plan 3") {
		t.Error("another plan, kind or day has none")
	}
}

// Whatever happens to the agent, there is one text and it is whole.
func TestDesk_Write(t *testing.T) {
	const mine, theirs = "template text", "agent text"
	say := func(w Written, err error) Writer { return writerFunc(func(Message) (Written, error) { return w, err }) }
	good := say(Written{Text: theirs, Words: "agent"}, nil)
	byAgent := func(Kind) By { return ByAgent }
	for name, tc := range map[string]struct {
		kind    Kind
		by      func(Kind) By
		agent   Writer
		blocked Reason
		chat    string
		text    string
		why     Reason
		counted int
	}{
		"the agent":           {Alerts, byAgent, good, "", "owner", theirs, "", 1},
		"the setting":         {Alerts, func(Kind) By { return ByTemplate }, good, "", "owner", mine, "", 0},
		"code only":           {Orders, byAgent, good, "", "owner", mine, "", 0},
		"nobody declared it":  {"x", byAgent, good, "", "owner", mine, "", 0},
		"another chat":        {Alerts, byAgent, good, "", "somebody", mine, ReasonOtherChat, 1},
		"no cognition":        {Alerts, byAgent, good, ReasonOff, "owner", mine, ReasonOff, 1},
		"no agent":            {Alerts, byAgent, nil, "", "owner", mine, ReasonOff, 1},
		"failed":              {Alerts, byAgent, say(Written{}, errors.New("down")), "", "owner", mine, ReasonFailed, 1},
		"refused":             {Alerts, byAgent, say(Written{}, ReasonRefused), "", "owner", mine, ReasonRefused, 1},
		"no budget":           {Alerts, byAgent, say(Written{}, fmt.Errorf("x: %w", proactive.ErrBudgetSpent)), "", "owner", mine, ReasonBudget, 1},
		"skipped":             {Alerts, byAgent, say(Written{}, proactive.ErrTurnSkipped), "", "owner", mine, ReasonBusy, 1},
		"slow":                {Alerts, byAgent, say(Written{}, context.DeadlineExceeded), "", "owner", mine, ReasonSlow, 1},
		"nothing said":        {Alerts, byAgent, say(Written{}, nil), "", "owner", mine, ReasonSilent, 1},
		"panicked":            {Alerts, byAgent, writerFunc(func(Message) (Written, error) { panic("x") }), "", "owner", mine, ReasonFailed, 1},
		"text beside a fault": {Alerts, byAgent, say(Written{Text: "half", Words: "half"}, errors.New("cut")), "", "owner", mine, ReasonFailed, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var tally Tally
			d := &Desk{
				By: tc.by, Agent: tc.agent, Blocked: func() Reason { return tc.blocked },
				OwnerChat: func(_, id string) bool { return id == "owner" },
				Count:     func(why Reason, kinds ...Kind) { tally.Add("today", why, kinds...) },
			}
			w, err := d.Write(context.Background(), Message{Kind: tc.kind, Text: mine, ChatID: tc.chat})
			if err != nil || w.Text != tc.text || w.Why != tc.why || (w.Words != "") != (tc.text == theirs) {
				t.Fatalf("written %+v, %v", w, err)
			}
			d.Sent(w, tc.kind)
			c := tally.On("today")[tc.kind]
			if n := c.Agent + c.Template[tc.why]; n != tc.counted || c.Last != tc.why || (c.Agent == 1) != (tc.text == theirs) {
				t.Errorf("count %+v", c)
			}
			if len(tally.On("tomorrow")) != 0 {
				t.Error("yesterday's counts are shown today")
			}
		})
	}
	// A message that may not wait is code's, and so is one of a thing that has had its share.
	taken := 0
	d := &Desk{Agent: good, OwnerChat: func(string, string) bool { return true }, Room: func(k Kind, per string) bool {
		taken++
		return k == DCA && per == "plan 3" && taken <= 1
	}}
	for _, tc := range []struct {
		m   Message
		why Reason
	}{
		{Message{AtOnce: true, Per: "plan 3"}, ReasonAtOnce}, {Message{Per: "plan 3"}, ""}, {Message{Per: "plan 3"}, ReasonOften}, {Message{}, ""},
	} {
		tc.m.Kind, tc.m.Text = DCA, mine
		if w, err := d.Write(context.Background(), tc.m); err != nil || w.Why != tc.why || (w.Text == theirs) != (tc.why == "") {
			t.Errorf("%+v: %+v, %v", tc.m, w, err)
		}
	}
	if taken != 2 {
		t.Errorf("the share was asked for %d times", taken)
	}
	var none *Desk
	if w, err := none.Write(context.Background(), Message{Kind: Alerts, Text: mine}); err != nil || w.Text != mine || w.Why != "" {
		t.Errorf("no desk: %+v, %v", w, err)
	}
}

// A producer's message that goes out from the template says why in the log, and none of its text.
func TestDesk_SentLogsWhy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := logger.EnableFileLogging(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(logger.DisableFileLogging)
	d := &Desk{}
	d.Sent(Written{Text: "Quietfalcon", Why: ReasonBusy}, DCA)
	d.Sent(Written{Text: "Quietfalcon", Why: ReasonRefused}, DCA) // its writer has said so
	d.Sent(Written{Text: "Quietfalcon", Words: "Quietfalcon"}, DCA)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); strings.Count(got, "\n") != 1 || !strings.Contains(got, `"reason":"busy"`) ||
		strings.Contains(got, "Quietfalcon") {
		t.Errorf("log = %s", got)
	}
}
