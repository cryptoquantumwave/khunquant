package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// An owner who offers load_skill (or "*") gets the tool, never the skills index: the
// lean prompt has none.
func TestSweepTurn_LoadSkillOfferedByTheOwnerAddsNoSkillsIndex(t *testing.T) {
	for _, list := range [][]string{{tools.NameGetTicker, tools.NameLoadSkill}, {AllProactiveTools}} {
		prov := script(respondResponse(map[string]any{"decision": "silent"}))
		al, _ := defaultWorkspaceLoop(t, prov)
		req := sweepReq("p")
		req.Tools = list
		mustRun(t, al, req)
		if !slices.Contains(offeredTools(prov), tools.NameLoadSkill) {
			t.Fatalf("%v: load_skill was not offered", list)
		}
		if sys := systemPromptOf(t, prov, 0); strings.Contains(sys, "# Skills") {
			t.Errorf("%v: the lean prompt carries a skills index", list)
		}
	}
}

// The cap's other outcome: a decision to tell the owner was recorded, then the model
// kept looking things up until the cap. The decision survives; the turn is not a
// failure.
func TestSweepTurn_IterationCapKeepsADecisionAlreadyRecorded(t *testing.T) {
	prov := &scriptProvider{fn: func(_ context.Context, n int, _ []providers.Message, _ string) (*providers.LLMResponse, error) {
		if n == 1 {
			r := respondResponse(map[string]any{"decision": "notify", "text": "BTC fell hard.\nWorth a look.", "dedup_key": "btc:fall"})
			return &r, nil
		}
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID: fmt.Sprintf("c%d", n), Type: "function", Name: tools.NameGetTicker,
			Arguments: map[string]any{"provider": "okx", "symbol": "BTC/USDT"},
		}}}, nil
	}}
	al, _ := defaultWorkspaceLoop(t, prov)
	stubTicker(al)
	res, err := al.RunProactiveTurn(context.Background(), sweepReq("p"))
	if err != nil {
		t.Fatalf("a turn that recorded a decision failed at the cap: %v", err)
	}
	if n := prov.callCount(); n != sweepMaxIterations {
		t.Fatalf("%d model calls, want the cap of %d", n, sweepMaxIterations)
	}
	if len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideNotify || res.Decisions[0].DedupKey != "btc:fall" {
		t.Fatalf("decisions %+v", res.Decisions)
	}
}
