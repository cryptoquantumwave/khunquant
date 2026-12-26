package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/attention/attentiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/notify/notifytest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/engine"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// wordingRig is a gateway's desk over a model that answers as it is told.
type wordingRig struct {
	cfg    *config.Config
	desk   *wording.Desk
	runner *fakeRunner
	tally  wording.Tally
}

const agentSaid = "Something you follow has moved."

func newWordingRig(mode string, custom map[string]string) *wordingRig {
	r := &wordingRig{cfg: config.DefaultConfig(), runner: &fakeRunner{res: agent.ProactiveTurnResult{
		Decisions: []proactive.Decision{{Kind: proactive.DecideNotify, Text: agentSaid}},
	}}}
	withOwner("1001")(r.cfg)
	r.cfg.SetAgentic(&mode, custom)
	r.desk = buildDesk(assemblyDeps{Cfg: r.cfg, Cognition: &cognitionRuntime{}})
	r.desk.Agent = engine.NewComposer(agentTurnRunner{run: r.runner})
	r.desk.Count = func(why wording.Reason, kinds ...wording.Kind) { r.tally.Add("today", why, kinds...) }
	return r
}

// Every feature in every mode, with the model in every state: who wrote the message, that the
// model was asked only when it was its turn, and that one message went out.
func TestWhoWritesWhat(t *testing.T) {
	custom := map[string]string{"news": "template", "market": "template", "dca": "template", "system": "template"}
	onOutbox := map[wording.Kind]string{
		wording.Alerts: "price_cross:1", wording.Market: "move_vs_vol:1", wording.News: "news_relevant:1", wording.Connection: "data_stale:1",
		wording.DeltaNeutral: "dn_health:1",
	}
	states := map[string]struct {
		set   func(r *wordingRig)
		why   wording.Reason // "" when the agent writes
		turns int
	}{
		"model fine":    {func(*wordingRig) {}, "", 1},
		"model failing": {func(r *wordingRig) { r.runner.err = errors.New("provider down") }, wording.ReasonFailed, 1},
		"refused": {func(r *wordingRig) { r.runner.res.Decisions[0].Text = "Reply yes to confirm." }, wording.ReasonRefused, 2},
		"budget spent": {func(r *wordingRig) { r.runner.err = fmt.Errorf("turn: %w", proactive.ErrBudgetSpent) }, wording.ReasonBudget, 1},
		"cognition off": {func(r *wordingRig) {
			by, count, ag := r.desk.By, r.desk.Count, r.desk.Agent
			r.desk = buildDesk(assemblyDeps{Cfg: r.cfg})
			r.desk.By, r.desk.Count, r.desk.Agent = by, count, ag
		}, wording.ReasonOff, 0},
		"not the owner's chat": {nil, wording.ReasonOtherChat, 0},
	}
	for _, mode := range []string{config.AgenticFull, config.AgenticLow, config.AgenticCustom} {
		for _, spec := range wording.Kinds() {
			if spec.Choice != wording.Switchable {
				continue
			}
			byAgent := mode == config.AgenticFull || mode == config.AgenticCustom && custom[string(spec.Kind)] == ""
			for state, st := range states {
				check := func(path, text string, r *wordingRig, sent int) { // sent: what the outbox delivered
					t.Helper()
					name := fmt.Sprintf("%s, %s, %s, %s", path, mode, spec.Kind, state)
					turns, wantAgent := 0, byAgent && st.why == ""
					if byAgent {
						turns = st.turns
					}
					if sent != 1 || strings.HasPrefix(text, agentSaid) != wantAgent || !wantAgent && text != "the template" {
						t.Errorf("%s: %d messages, %q", name, sent, text)
					}
					if n := len(r.runner.requests()); n != turns {
						t.Errorf("%s: %d turns, want %d", name, n, turns)
					}
					c := r.tally.On("today")[spec.Kind]
					if !byAgent && (c.Agent != 0 || len(c.Template) != 0) || byAgent && (c.Last != st.why || c.Agent+c.Template[st.why] != 1) {
						t.Errorf("%s: counted %+v", name, c)
					}
				}

				// A message that is not made of candidates.
				r, chat := newWordingRig(mode, custom), "1001"
				if st.set == nil {
					chat = "2002"
				} else {
					st.set(r)
				}
				w, err := r.desk.Write(context.Background(), wording.Message{
					Kind: spec.Kind, Text: "the template", Facts: "BTC · 98,600", Channel: "telegram", ChatID: chat,
				})
				if err != nil {
					t.Fatal(err)
				}
				r.desk.Sent(w, spec.Kind)
				check("plain", w.Text, r, 1)

				// One that attention decided on. It goes to the owner and nowhere else.
				trigger, ok := onOutbox[spec.Kind]
				if !ok || st.set == nil {
					continue
				}
				r = newWordingRig(mode, custom)
				st.set(r)
				clk := perceptiontest.NewClock(time.Date(2026, 3, 10, 12, 0, 0, 0, sweepBKK))
				svc := &notifytest.Service{Enabled: true}
				ob := attention.NewOutbox(&attentiontest.Fake{}, attentionDeliverer{svc: svc}, 0, clk.Now)
				ob.Desk, ob.Composer = r.desk, r.desk.Agent.(attention.Composer)
				if _, err := ob.Submit(context.Background(), attention.Item{Candidate: proactive.Candidate{
					TriggerID: trigger, DedupKey: trigger + ":x", Severity: proactive.SeverityNotice, Title: "the template", Trust: proactive.TrustExchange,
				}}); err != nil {
					t.Fatal(err)
				}
				for range 3 {
					clk.Advance(time.Minute)
					if err := ob.Tick(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				got := svc.Delivered()
				text := ""
				if len(got) > 0 {
					text = got[0].Title + got[0].Body
				}
				check("outbox", text, r, len(got))
			}
		}
	}
}

// The share of the budget kept for notices follows the setting: with live triggers for any kind
// the agent writes, without them for the alerts of the cron path.
func TestAgentWritesNotices(t *testing.T) {
	live := func(c *config.Config) {
		c.Proactive.Attention.Mode, c.Proactive.Triggers.Mode = config.ProactiveModeLive, config.ProactiveModeLive
	}
	all := map[string]string{}
	for _, s := range wording.Kinds() {
		if s.Choice == wording.Switchable {
			all[string(s.Kind)] = "template"
		}
	}
	noAlerts := map[string]string{"alerts": "template"}
	for name, tc := range map[string]struct {
		owner, live bool
		mode        string
		custom      map[string]string
		want        bool
	}{
		"full":                              {true, true, config.AgenticFull, nil, true},
		"low":                               {true, true, config.AgenticLow, nil, false},
		"custom, one of them":               {true, true, config.AgenticCustom, noAlerts, true},
		"custom, none":                      {true, true, config.AgenticCustom, all, false},
		"no owner":                          {false, true, config.AgenticFull, nil, false},
		"no live triggers":                  {true, false, config.AgenticFull, nil, true},
		"no live triggers, alerts in Low":   {true, false, config.AgenticLow, nil, false},
		"no live triggers, alerts template": {true, false, config.AgenticCustom, noAlerts, false},
	} {
		cfg := config.DefaultConfig()
		if tc.owner {
			withOwner("1001")(cfg)
		}
		if tc.live {
			live(cfg)
		}
		cfg.SetAgentic(&tc.mode, tc.custom)
		if got := agentWritesNotices(cfg); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
