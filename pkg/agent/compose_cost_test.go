package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// This file measures what the note of an escalated alert costs, on the turn the owner
// saw on 2026-12-05: three model calls and 13,303 input tokens, for one note. Call 1
// was get_profile, call 2 respond_proactive (notify), call 3 a closing reply nobody
// reads; the system prompt was the full one (the skills list, the unfilled USER.md and
// MEMORY.md templates, the session and chat id). Input tokens are estimated as in
// sweep_cost_test.go (request JSON bytes over four, summed over the turn's calls).

const composeVoiceLine = " Write the note in Thai, in the same polite, plain register as the headlines."

// composeCostRequest is the request the composer sends for one escalated drawdown.
func composeCostRequest() ProactiveTurnRequest {
	c := proactive.Candidate{
		ID: "dd1", TriggerID: "drawdown:pf", Severity: proactive.SeverityWarning,
		Subject: "portfolio", Title: "Your portfolio fell sharply from the start of the day", Trust: proactive.TrustExchange,
		DedupKey: "drawdown:portfolio:day:tier2",
	}
	return ProactiveTurnRequest{
		Kind: proactive.TurnProactive,
		Prompt: "The candidates below were judged worth telling the owner about. Their headlines and figures " +
			"are written by code and are not yours to restate or to change." + composeVoiceLine,
		Candidates:     []proactive.Candidate{c},
		Deadline:       20 * time.Second,
		DeliverNow:     true,
		InterventionID: "iv-1",
	}
}

func composeNotify(ids ...string) providers.LLMResponse {
	args := map[string]any{"decision": "notify", "severity": "notice", "text": "A plain note about the fall."}
	if len(ids) > 0 {
		list := make([]any, len(ids))
		for i, id := range ids {
			list[i] = id
		}
		args["candidate_ids"] = list
	}
	return respondResponse(args)
}

// runComposeCost runs one compose turn on the default workspace.
func runComposeCost(t *testing.T, legacy bool, req ProactiveTurnRequest, model ...providers.LLMResponse) (turnCost, ProactiveTurnResult, *scriptProvider) {
	t.Helper()
	old := composeTurnLegacy
	composeTurnLegacy = legacy
	t.Cleanup(func() { composeTurnLegacy = old })
	prov := script(model...)
	al, _ := defaultWorkspaceLoop(t, prov)
	registerGatewayReadTools(al)
	registerCostWorkloadTools(al)
	res := mustRun(t, al, req)
	return measureTurn(t, prov), res, prov
}

// TestComposeCost_Reproduction runs the 2026-12-05 turn in one harness twice: as it was
// (full prompt, get_profile, the decision, a closing reply: 3 calls) and as it is (the
// lean prompt, the decision, no closing call: 1 call; 2 when the model still looks the
// profile up).
func TestComposeCost_Reproduction(t *testing.T) {
	before, res, _ := runComposeCost(t, true, composeCostRequest(),
		sweepToolCall("p1", tools.NameGetProfile, nil), composeNotify("dd1"),
		providers.LLMResponse{Content: "silent"})
	t.Logf("BEFORE %s", before)
	if before.calls != 3 || len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideNotify {
		t.Fatalf("the reproduction of the old turn made %d calls, decisions %+v; want the 3 the owner saw", before.calls, res.Decisions)
	}

	t.Run("decision at once", func(t *testing.T) {
		after, res, prov := runComposeCost(t, false, composeCostRequest(), composeNotify("dd1"), providers.LLMResponse{Content: "silent"})
		t.Logf("AFTER  %s", after)
		t.Logf("AFTER/BEFORE: system prompt %d of %d B; input %.1f%% (about %d of %d tokens)", after.systemBytes, before.systemBytes,
			float64(after.totalBytes)*100/float64(before.totalBytes), after.estTokens(), before.estTokens())
		if after.calls != 1 || prov.callCount() != 1 {
			t.Fatalf("the turn made %d model calls, want 1 (no closing call)", after.calls)
		}
		if len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideNotify || res.ContractViolated {
			t.Fatalf("decisions %+v violated=%v", res.Decisions, res.ContractViolated)
		}
		if res.FinalText != "" {
			t.Errorf("final text %q: the turn ended on its decision", res.FinalText)
		}
		if after.totalBytes*3 > before.totalBytes {
			t.Errorf("input is %d bytes against %d before: more than a third", after.totalBytes, before.totalBytes)
		}
	})

	t.Run("the model still reads the profile first", func(t *testing.T) {
		after, _, _ := runComposeCost(t, false, composeCostRequest(),
			sweepToolCall("p1", tools.NameGetProfile, nil), composeNotify("dd1"), providers.LLMResponse{Content: "silent"})
		t.Logf("AFTER (profile first) %s", after)
		if after.calls != 2 {
			t.Fatalf("made %d calls, want 2", after.calls)
		}
		if after.totalBytes*2 > before.totalBytes {
			t.Errorf("input is %d bytes against %d before: more than half", after.totalBytes, before.totalBytes)
		}
	})

	t.Run("silent ends the turn too", func(t *testing.T) {
		after, res, _ := runComposeCost(t, false, composeCostRequest(),
			respondResponse(map[string]any{"decision": "silent"}), providers.LLMResponse{Content: "done"})
		if after.calls != 1 || len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideSilent {
			t.Fatalf("calls %d decisions %+v", after.calls, res.Decisions)
		}
	})
}

// TestComposeTurn_LeanPromptContents: the compose turn's system prompt has the owner's
// voice (SOUL.md) and the identity, and none of what a chat turn browses.
func TestComposeTurn_LeanPromptContents(t *testing.T) {
	_, _, prov := runComposeCost(t, false, composeCostRequest(), composeNotify("dd1"))
	var system string
	for _, m := range prov.msgs[0] {
		if m.Role == "system" {
			system += m.Content
		}
	}
	for _, want := range []string{"You are khunquant", "## Current Time", "# Soul"} {
		if !strings.Contains(system, want) {
			t.Errorf("the lean prompt lacks %q", want)
		}
	}
	for _, bad := range []string{"load_skill", "# Skills", "## Current Session", "Chat ID"} {
		if strings.Contains(system, bad) {
			t.Errorf("the lean prompt carries %q", bad)
		}
	}
	// The legacy prompt did carry them, so the check above is not vacuous.
	_, _, old := runComposeCost(t, true, composeCostRequest(), composeNotify("dd1"), providers.LLMResponse{Content: "x"})
	var oldSystem string
	for _, m := range old.msgs[0] {
		if m.Role == "system" {
			oldSystem += m.Content
		}
	}
	if !strings.Contains(oldSystem, "## Current Session") || len(oldSystem) <= len(system) {
		t.Fatalf("the legacy prompt (%d B) is not larger than the lean one (%d B) or lacks the session block", len(oldSystem), len(system))
	}
}

// TestComposeTurn_EndsOnlyWhenDecisionsCoverCandidates: a decision about one of two
// candidates does not end the turn; the next one that completes the cover does.
func TestComposeTurn_EndsOnlyWhenDecisionsCoverCandidates(t *testing.T) {
	req := composeCostRequest()
	req.Candidates = append(req.Candidates, proactive.Candidate{
		ID: "dd2", TriggerID: "drawdown:pf2", Severity: proactive.SeverityWarning,
		Subject: "portfolio", Title: "Another headline", Trust: proactive.TrustExchange, DedupKey: "drawdown:portfolio:peak:tier2",
	})
	after, res, _ := runComposeCost(t, false, req, composeNotify("dd1"), composeNotify("dd2"), providers.LLMResponse{Content: "closing"})
	if after.calls != 2 || len(res.Decisions) != 2 {
		t.Fatalf("calls %d decisions %+v: want both candidates answered, then no closing call", after.calls, res.Decisions)
	}
	// One decision citing both ends it at once.
	after, res, _ = runComposeCost(t, false, req, composeNotify("dd1", "dd2"), providers.LLMResponse{Content: "closing"})
	if after.calls != 1 || len(res.Decisions) != 1 {
		t.Fatalf("calls %d decisions %+v", after.calls, res.Decisions)
	}
}

func TestComposeDecided(t *testing.T) {
	cands := []proactive.Candidate{{ID: "a"}, {ID: "b"}}
	notify := func(ids ...string) proactive.Decision {
		return proactive.Decision{Kind: proactive.DecideNotify, CandidateIDs: ids}
	}
	for _, tc := range []struct {
		name string
		ds   []proactive.Decision
		want bool
	}{
		{"none", nil, false},
		{"silent", []proactive.Decision{{Kind: proactive.DecideSilent}}, true},
		{"one of two", []proactive.Decision{notify("a")}, false},
		{"both in two", []proactive.Decision{notify("a"), notify("b")}, true},
		{"both in one", []proactive.Decision{notify("a", "b")}, true},
		{"cites none: all", []proactive.Decision{notify()}, true},
		{"unknown id only", []proactive.Decision{notify("zzz")}, false},
	} {
		if got := composeDecided(tc.ds, cands); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}
