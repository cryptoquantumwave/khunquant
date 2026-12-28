package gateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
)

// accountsSweep is a running gateway in sweep mode with an exchange account, and the sweep's
// handler over a scripted model.
type accountsSweep struct {
	t     *testing.T
	f     *assemblyFixture
	run   *fakeRunner
	at    time.Time
	sweep func() string
}

var threeOut = map[string]perception.FailureClass{
	"okx/OKX Main": perception.FailKeyRejected, "settrade/SET Main": perception.FailNotPermitted,
	"webull/main": perception.FailNeedsReauth,
}

func newAccountsSweep(t *testing.T, triggersMode string) *accountsSweep {
	t.Helper()
	useSources(t, false, &countingSource{name: "fake"})
	f := newAssemblyFixture(t, compose(sweepConfig(), func(c *config.Config) {
		c.Proactive.Triggers.Mode = triggersMode
		c.Exchanges.OKX = config.OKXExchangeConfig{Enabled: true, Accounts: []config.OKXExchangeAccount{{ExchangeAccount: config.ExchangeAccount{Name: "OKX Main"}}}}
	}))
	waitUntil(t, "the engine", func() bool { return f.services.Perception.engine.Settle(context.Background()) == nil })
	a := &accountsSweep{t: t, f: f, at: time.Now().Add(-time.Hour), run: &fakeRunner{res: agent.ProactiveTurnResult{
		Decisions: []proactive.Decision{{Kind: proactive.DecideSilent}},
	}}}
	eff := f.al.GetConfig().Proactive.Effective()
	h := sweepHandler(assemblyDeps{Cfg: f.al.GetConfig(), Shared: f.shared}, f.services, eff, a.run, time.Hour)
	if h == nil {
		t.Fatal("no sweep handler")
	}
	a.sweep = func() string {
		res := h(context.Background(), "the heartbeat prompt", "", "")
		if res == nil || res.IsError {
			t.Fatalf("sweep = %+v", res)
		}
		return res.ForLLM
	}
	return a
}

func (a *accountsSweep) emit(kind events.Kind, payload any) {
	a.t.Helper()
	a.at = a.at.Add(time.Minute)
	snapshotSeq++
	a.f.services.Perception.engine.Emitter().Emit(events.Event{
		ID: "acc-" + time.Now().String(), Kind: kind, Time: a.at,
		Source: events.Source{Component: "perception", Name: "portfolio"}, Payload: payload,
		Trust: events.TrustPtr(proactive.TrustExchange),
	})
	if err := a.f.services.Perception.engine.Settle(context.Background()); err != nil {
		a.t.Fatal(err)
	}
}

// snapshot emits a portfolio of btc dollars in Bitkub, without the accounts in out.
func (a *accountsSweep) snapshot(btc float64, out map[string]perception.FailureClass) {
	a.t.Helper()
	read := []string{"bitkub/1"}
	for name := range threeOut {
		if _, missing := out[name]; !missing {
			read = append(read, name)
		}
	}
	a.emit(events.KindPerceptionPortfolioSnapshot, sources.PortfolioSnapshotPayload{
		SnapshotID: int64(snapshotSeq), TakenAt: a.at.Add(time.Minute), Quote: "USDT", TotalValueUSD: btc,
		ByClass:         map[string]float64{"crypto": btc},
		Positions:       []sources.PortfolioPosition{{Asset: "BTC", Source: "bitkub", Class: "crypto", Value: btc, Qty: 1}},
		MissingAccounts: accountKeys(out), MissingClasses: out, ReadAccounts: read,
	})
}

func (a *accountsSweep) degraded() {
	a.t.Helper()
	a.emit(events.KindPerceptionSourceHealth, sources.SourceHealthPayload{
		Source: "portfolio", State: "degraded", Reason: "some accounts could not be read",
		FailedAccounts: accountKeys(threeOut), FailureClasses: threeOut, SomeRead: true,
	})
}

func accountKeys(m map[string]perception.FailureClass) []string {
	var out []string
	for _, k := range []string{"okx/OKX Main", "settrade/SET Main", "webull/main"} {
		if _, ok := m[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func (a *accountsSweep) triggerKeys() string {
	a.t.Helper()
	rows, err := a.f.services.Attention.DecisionsSince(context.Background(), time.Now().Add(-24*time.Hour), heartbeatTriggerID, 0)
	if err != nil {
		a.t.Fatal(err)
	}
	var keys []string
	for _, r := range rows {
		keys = append(keys, r.DedupKey)
	}
	return strings.Join(keys, " ")
}

// Accounts that stop being readable, and their return, are told by the data_stale trigger:
// with it live the sweep has nothing to ask its model about.
func TestSweep_UnreadableAccountsAreTheTriggersToTell(t *testing.T) {
	a := newAccountsSweep(t, config.ProactiveModeLive)
	a.snapshot(60000, nil)
	a.degraded()
	a.sweep() // between the first failure and the snapshot that leaves them out
	a.degraded()
	a.degraded()
	a.snapshot(60000, threeOut)
	if keys := a.triggerKeys(); !strings.Contains(keys, triggers.StaleAccountsKey(1)) {
		t.Fatalf("precondition: the trigger did not tell the owner: %q", keys)
	}
	a.sweep()
	a.at = time.Now() // a snapshot older than the notice is no news of the accounts
	a.snapshot(60000, nil)
	if keys := a.triggerKeys(); !strings.Contains(keys, triggers.StaleAccountsBackKey(2)) {
		t.Fatalf("precondition: the trigger did not tell of the return: %q", keys)
	}
	a.sweep()
	for _, r := range a.run.requests() {
		t.Errorf("the model was asked about the accounts:\n%s", r.Prompt[:strings.Index(r.Prompt, "## How to judge")])
	}
}

// With no live trigger to tell the owner, the sweep keeps reporting the accounts.
func TestSweep_UnreadableAccountsAreReportedWhenNoTriggerTellsThem(t *testing.T) {
	for name, tc := range map[string]struct {
		mode string
		off  bool // the owner switched data_stale off
	}{
		"triggers off":       {config.ProactiveModeOff, false},
		"triggers in shadow": {config.ProactiveModeShadow, false},
		"that trigger off":   {config.ProactiveModeLive, true},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAccountsSweep(t, tc.mode)
			if tc.off {
				reg := a.f.services.Perception.triggers
				specs, err := reg.List(context.Background(), triggers.ListFilter{Kind: triggers.KindDataStale})
				if err != nil || len(specs) != 1 {
					t.Fatalf("specs = %+v, %v", specs, err)
				}
				specs[0].Mode = triggers.ModeOff
				if err := reg.Update(context.Background(), specs[0]); err != nil {
					t.Fatal(err)
				}
			}
			a.snapshot(60000, nil)
			a.snapshot(60000, threeOut)
			a.sweep()
			reqs := a.run.requests()
			if len(reqs) != 1 || !strings.Contains(reqs[0].Prompt, "Accounts that cannot be read") ||
				strings.Contains(reqs[0].Prompt, "- data_stale:accounts:") {
				t.Fatalf("%d turns: %+v", len(reqs), reqs)
			}
		})
	}
}

// When something else did change, the model is told that the accounts are handled, in this
// sweep and in a later one that starts while they are still out, and a decision that cites
// them is dropped.
func TestSweep_UnreadableAccountsAreMarkedHandledBesideAnotherChange(t *testing.T) {
	a := newAccountsSweep(t, config.ProactiveModeLive)
	a.run.res.Decisions = []proactive.Decision{{
		Kind: proactive.DecideNotify, Severity: proactive.SeverityWarning, DedupKey: "data_stale:accounts:coverage", Text: thaiCoverageText,
	}}
	a.snapshot(60000, nil)
	a.snapshot(60000, threeOut)
	a.snapshot(50000, threeOut)
	a.sweep()
	a.snapshot(40000, threeOut)
	a.sweep()
	reqs := a.run.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d turns, want 2", len(reqs))
	}
	for i, r := range reqs {
		changes, handled, _ := strings.Cut(r.Prompt, "## Already handled")
		if !strings.Contains(changes, "Portfolio total (USD)") || strings.Contains(changes, "Accounts that cannot be read") {
			t.Errorf("sweep %d: changes:\n%s", i+1, changes)
		}
		if !strings.Contains(handled, "- data_stale:accounts: portfolio accounts that cannot be read") {
			t.Errorf("sweep %d: the accounts are not marked handled:\n%s", i+1, handled)
		}
	}
	rows, err := a.f.services.Attention.DecisionsSince(context.Background(), time.Now().Add(-24*time.Hour), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TriggerID == heartbeatTriggerID {
			t.Errorf("the sweep raised the accounts again: %+v", r)
		}
	}
}
