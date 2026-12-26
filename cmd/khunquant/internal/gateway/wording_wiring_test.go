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
			if !spec.Wired {
				t.Errorf("%s does not follow the setting yet", spec.Kind)
			}
			byAgent := mode == config.AgenticFull || mode == config.AgenticCustom && custom[string(spec.Kind)] == ""
			for state, st := range states {
				check := func(path, text, template string, r *wordingRig, sent int) { // sent: what the outbox delivered
					t.Helper()
					name := fmt.Sprintf("%s, %s, %s, %s", path, mode, spec.Kind, state)
					turns, wantAgent := 0, byAgent && st.why == ""
					if byAgent {
						turns = st.turns
					}
					if sent != 1 || strings.HasPrefix(text, agentSaid) != wantAgent || !wantAgent && text != template {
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
				check("plain", w.Text, "the template", r, 1)

				// One that attention decided on. It goes to the owner and nowhere else.
				trigger, ok := onOutbox[spec.Kind]
				if !ok && spec.Kind != wording.Digest || st.set == nil {
					continue
				}
				r = newWordingRig(mode, custom)
				st.set(r)
				clk := perceptiontest.NewClock(time.Date(2026, 3, 10, 12, 0, 0, 0, sweepBKK))
				svc := &notifytest.Service{Enabled: true}
				gate := &attentiontest.Fake{}
				ob := attention.NewOutbox(gate, attentionDeliverer{svc: svc}, 0, clk.Now)
				ob.Desk, ob.Composer = r.desk, r.desk.Agent.(attention.Composer)
				cand, template := proactive.Candidate{
					TriggerID: trigger, DedupKey: trigger + ":x", Severity: proactive.SeverityNotice, Title: "the template", Trust: proactive.TrustExchange,
				}, "the template"
				if spec.Kind == wording.Digest {
					cand.TriggerID, template = "price_cross:1", "Daily digest — 1 itemGeneral\n• 12:00 · the template"
					gate.SetDigest(&attention.Digest{Day: "2026-03-10", Items: []attention.Decision{{ID: "1", At: clk.Now(), Candidate: cand}}})
				} else if _, err := ob.Submit(context.Background(), attention.Item{Candidate: cand}); err != nil {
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
				check("outbox", text, template, r, len(got))
			}
		}
	}
}

// The share of the budget kept for notices follows the setting: with live triggers for any kind
// the agent writes, without them for the alerts of the cron path.
func TestAgentWritesNotices(t *testing.T) {
	all := map[string]string{}
	for _, s := range wording.Kinds() {
		if s.Choice == wording.Switchable {
			all[string(s.Kind)] = "template"
		}
	}
	noAlerts := map[string]string{"alerts": "template"}
	neither := map[string]string{"alerts": "template", "dca": "template", "delta_neutral": "template", "system": "template"}
	noDCA := map[string]string{"alerts": "template", "dca": "template"}
	const shadow, live = config.ProactiveModeShadow, config.ProactiveModeLive
	for name, tc := range map[string]struct {
		owner               bool
		attention, triggers string
		mode                string
		custom              map[string]string
		want                bool
	}{
		"full":                              {true, live, live, config.AgenticFull, nil, true},
		"low":                               {true, live, live, config.AgenticLow, nil, false},
		"custom, one of them":               {true, live, live, config.AgenticCustom, noAlerts, true},
		"custom, none":                      {true, live, live, config.AgenticCustom, all, false},
		"no owner":                          {false, live, live, config.AgenticFull, nil, false},
		"no live triggers":                  {true, shadow, shadow, config.AgenticFull, nil, true},
		"no live triggers, alerts in Low":   {true, shadow, shadow, config.AgenticLow, nil, false},
		"no live triggers, a DCA plan":      {true, shadow, shadow, config.AgenticCustom, noAlerts, true},
		"no live triggers, a hedge":         {true, shadow, shadow, config.AgenticCustom, noDCA, true},
		"no live triggers, neither":         {true, shadow, shadow, config.AgenticCustom, neither, false},
		"a digest without triggers":         {true, live, shadow, config.AgenticCustom, neither, true},
		"no digest without triggers":        {true, live, shadow, config.AgenticCustom, all, false},
	} {
		cfg := config.DefaultConfig()
		if tc.owner {
			withOwner("1001")(cfg)
		}
		cfg.Proactive.Attention.Mode, cfg.Proactive.Triggers.Mode = tc.attention, tc.triggers
		cfg.SetAgentic(&tc.mode, tc.custom)
		if got := agentWritesNotices(cfg); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
