package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// ownerFixture gives the loop a Telegram owner, so that a turn has a chat to run in
// (and a "Current Session" block to leave out).
var ownerFixture = budgetFixture{config: func(c *config.Config) {
	c.Proactive.Enabled = true
	c.Proactive.Owner = config.OwnerConfig{Channel: "telegram", ChatID: "424242", SenderID: "telegram:424242"}
}}

func sweepReq(prompt string) ProactiveTurnRequest {
	return ProactiveTurnRequest{
		Kind: proactive.TurnHeartbeatLegacy, Prompt: prompt, Deadline: 20 * time.Second,
		CallerSuppliesChanges: true, Sweep: true,
	}
}

func stubTicker(al *AgentLoop) {
	readTool(al, tools.NameGetTicker, func(context.Context) *tools.ToolResult {
		return tools.NewToolResult("BTC/USDT last 100000")
	})
}

func systemPromptOf(t *testing.T, p *scriptProvider, call int) string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.msgs[call] {
		if m.Role == "system" {
			return m.Content
		}
	}
	t.Fatal("no system message")
	return ""
}

func offeredTools(p *scriptProvider) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, d := range p.defs[0] {
		out = append(out, d.Function.Name)
	}
	slices.Sort(out)
	return out
}

// A silent decision is the whole answer: the turn ends when it is recorded and the
// model is not called once more to write a reply nobody reads.
func TestSweepTurn_SilentEndsWithoutAnotherCall(t *testing.T) {
	prov := script(
		respondResponse(map[string]any{"decision": "silent"}),
		providers.LLMResponse{Content: "A closing note nobody reads."},
	)
	al, _ := defaultWorkspaceLoop(t, prov)
	res := mustRun(t, al, sweepReq("p"))
	if n := prov.callCount(); n != 1 {
		t.Fatalf("a silent sweep made %d model calls, want 1", n)
	}
	if len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideSilent || res.ContractViolated {
		t.Fatalf("decisions %+v violated=%v", res.Decisions, res.ContractViolated)
	}

	// Control: the same script on the governed heartbeat (no Sweep) still makes the
	// closing call, as it always did.
	prov2 := script(
		respondResponse(map[string]any{"decision": "silent"}),
		providers.LLMResponse{Content: "A closing note nobody reads."},
	)
	al2, _ := defaultWorkspaceLoop(t, prov2)
	req := sweepReq("p")
	req.Sweep = false
	mustRun(t, al2, req)
	if n := prov2.callCount(); n != 2 {
		t.Fatalf("the governed heartbeat made %d calls, want its 2 as before", n)
	}
}

// A decision to tell the owner does not end the turn: a model that calls one tool a
// step may have another topic. Both are recorded, and the turn ends on the model's own
// closing answer.
func TestSweepTurn_MaterialOutcomeIsReachable(t *testing.T) {
	prov := script(
		sweepToolCall("t1", tools.NameGetTicker, map[string]any{"provider": "okx", "symbol": "BTC/USDT"}),
		respondResponse(map[string]any{"decision": "notify", "text": "BTC fell hard.\nWorth a look.", "dedup_key": "btc:fall"}),
		respondResponse(map[string]any{"decision": "notify", "text": "ETH funding flipped.\nWorth a look.", "dedup_key": "eth:funding"}),
		providers.LLMResponse{Content: "Done."},
	)
	al, _ := defaultWorkspaceLoop(t, prov)
	stubTicker(al)
	res := mustRun(t, al, sweepReq("p"))
	if n := prov.callCount(); n != 4 {
		t.Fatalf("%d model calls, want 4 (lookup, two decisions, closing answer)", n)
	}
	if len(res.Decisions) != 2 || res.Decisions[0].Kind != proactive.DecideNotify || res.Decisions[1].DedupKey != "eth:funding" {
		t.Fatalf("decisions %+v", res.Decisions)
	}
}

// A model that never decides is ended at the sweep's own cap, with the failure a turn
// without a decision always had, not at the agent's 30 calls.
func TestSweepTurn_IterationCapEndsALoopingModel(t *testing.T) {
	prov := &scriptProvider{fn: func(_ context.Context, n int, _ []providers.Message, _ string) (*providers.LLMResponse, error) {
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID: fmt.Sprintf("c%d", n), Type: "function", Name: tools.NameGetTicker,
			Arguments: map[string]any{"provider": "okx", "symbol": "BTC/USDT"},
		}}}, nil
	}}
	al, _ := defaultWorkspaceLoop(t, prov)
	stubTicker(al)
	_, err := al.RunProactiveTurn(context.Background(), sweepReq("p"))
	if err == nil || !strings.Contains(err.Error(), "max_tool_iterations without a decision") {
		t.Fatalf("err = %v, want the turn that ended without a decision", err)
	}
	if n := prov.callCount(); n != sweepMaxIterations {
		t.Fatalf("%d model calls, want the cap of %d", n, sweepMaxIterations)
	}
}

// Without the Sweep flag the cap is the agent's own: nothing changes for a governed
// heartbeat.
func TestSweepTurn_GovernedHeartbeatKeepsTheAgentsCap(t *testing.T) {
	prov := &scriptProvider{fn: func(_ context.Context, n int, _ []providers.Message, _ string) (*providers.LLMResponse, error) {
		if n == sweepMaxIterations+2 {
			return &providers.LLMResponse{ToolCalls: []providers.ToolCall{respondCall("r", map[string]any{"decision": "silent"})}}, nil
		}
		if n > sweepMaxIterations+2 {
			return &providers.LLMResponse{Content: "done"}, nil
		}
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID: fmt.Sprintf("c%d", n), Type: "function", Name: tools.NameGetTicker,
			Arguments: map[string]any{"provider": "okx", "symbol": "BTC/USDT"},
		}}}, nil
	}}
	al, _ := defaultWorkspaceLoop(t, prov)
	stubTicker(al)
	req := sweepReq("p")
	req.Sweep = false
	res := mustRun(t, al, req)
	if len(res.Decisions) != 1 || prov.callCount() != sweepMaxIterations+4 {
		t.Fatalf("calls %d decisions %+v: the governed heartbeat was capped like a sweep", prov.callCount(), res.Decisions)
	}
}

// The sweep's default tool subset is the lookups that judging one change can need:
// not the portfolio scan, a snapshot write, a skill, or the web.
func TestSweepTurn_DefaultToolSubset(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	al, _ := defaultWorkspaceLoop(t, prov)
	registerGatewayReadTools(al)
	mustRun(t, al, sweepReq("p"))
	got := offeredTools(prov)
	for _, banned := range []string{
		tools.NameListPortfolios, tools.NameGetTotalValue, tools.NamePortfolioAllocation, tools.NameSnapshotSummary,
		tools.NameQuerySnapshots, tools.NameTakeSnapshot, tools.NameWebSearch, tools.NameWebFetch, tools.NameLoadSkill,
		tools.NameMarketAnalysis,
	} {
		if slices.Contains(got, banned) {
			t.Errorf("a sweep was offered %s", banned)
		}
	}
	for _, want := range []string{tools.NameRespondProactive, tools.NameGetProfile, tools.NameGetTicker, tools.NameFuturesRiskSummary, tools.NameGetPnLDetail} {
		if !slices.Contains(got, want) {
			t.Errorf("a sweep was not offered %s (offered %v)", want, got)
		}
	}
	for _, name := range got {
		if name != tools.NameRespondProactive && !slices.Contains(sweepTools, name) {
			t.Errorf("a sweep was offered %s, which is not in its subset", name)
		}
	}
	if len(got) > len(sweepTools)+1 {
		t.Errorf("%d tools offered", len(got))
	}
}

// proactive.heartbeat.tools is the owner's own list: a sweep gets exactly it.
func TestSweepTurn_OwnersToolListWins(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	al, _ := defaultWorkspaceLoop(t, prov)
	req := sweepReq("p")
	req.Tools = []string{tools.NameGetTotalValue, tools.NameTakeSnapshot}
	mustRun(t, al, req)
	got := offeredTools(prov)
	want := []string{tools.NameGetTotalValue, tools.NameRespondProactive, tools.NameTakeSnapshot}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("offered %v, want %v", got, want)
	}
}

// The sweep's system prompt: no skills list, no template the owner never filled in,
// no chat id. SOUL.md, what the owner did write, and the profile line stay.
func TestSweepTurn_LeanSystemPrompt(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	al, _ := defaultWorkspaceLoopWith(t, prov, ownerFixture)
	mustRun(t, al, sweepReq("p"))
	lean := systemPromptOf(t, prov, 0)

	for _, banned := range []string{"# Skills", "Chat ID", "Channel: telegram", "424242", "## USER.md", "# Long-term Memory", "Important facts about user"} {
		if strings.Contains(lean, banned) {
			t.Errorf("the sweep's system prompt carries %q", banned)
		}
	}
	for _, want := range []string{"## SOUL.md", "You are khunquant", "## Current Time"} {
		if !strings.Contains(lean, want) {
			t.Errorf("the sweep's system prompt lacks %q", want)
		}
	}

	// Control: the same loop and workspace on the governed heartbeat carries all of it.
	prov2 := script(respondResponse(map[string]any{"decision": "silent"}))
	al2, _ := defaultWorkspaceLoopWith(t, prov2, ownerFixture)
	req := sweepReq("p")
	req.Sweep = false
	mustRun(t, al2, req)
	full := systemPromptOf(t, prov2, 0)
	for _, want := range []string{"# Skills", "Chat ID: 424242", "## USER.md", "# Long-term Memory"} {
		if !strings.Contains(full, want) {
			t.Errorf("the governed heartbeat's system prompt lost %q", want)
		}
	}
	t.Logf("system prompt: sweep %d bytes, governed heartbeat %d bytes", len(lean), len(full))
}

// A USER.md or MEMORY.md the owner did edit is theirs to be read: it stays.
func TestSweepTurn_LeanPromptKeepsWhatTheOwnerWrote(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	edited := budgetFixture{seed: func(t *testing.T, ws string) {
		user, err := os.ReadFile(filepath.Join(ws, "USER.md"))
		if err != nil {
			t.Fatal(err)
		}
		mem, err := os.ReadFile(filepath.Join(ws, "memory", "MEMORY.md"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "USER.md"), []byte(strings.Replace(string(user), "(conservative / moderate / aggressive)", "conservative", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "memory", "MEMORY.md"), append(mem, []byte("\n- Owner never trades options.\n")...), 0o644); err != nil {
			t.Fatal(err)
		}
	}}
	al, _ := defaultWorkspaceLoopWith(t, prov, ownerFixture, edited)
	mustRun(t, al, sweepReq("p"))
	lean := systemPromptOf(t, prov, 0)
	for _, want := range []string{"## USER.md", "Risk tolerance: conservative", "Owner never trades options"} {
		if !strings.Contains(lean, want) {
			t.Errorf("the sweep's system prompt dropped %q, which the owner wrote", want)
		}
	}
}

// Daily notes are the owner's too: an untouched MEMORY.md template does not hide them.
func TestSweepTurn_LeanPromptKeepsDailyNotes(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	al, _ := defaultWorkspaceLoopWith(t, prov, ownerFixture)
	if err := al.GetRegistry().GetDefaultAgent().ContextBuilder.memory.AppendToday("Bought the dip in SOL today."); err != nil {
		t.Fatal(err)
	}
	mustRun(t, al, sweepReq("p"))
	lean := systemPromptOf(t, prov, 0)
	if !strings.Contains(lean, "Bought the dip in SOL today") || strings.Contains(lean, "Long-term Memory") {
		t.Fatalf("daily notes missing or the untouched template shown:\n%s", lean)
	}
}

// The copies the lean prompt compares against are the files onboarding installs.
func TestLeanTemplates_AreTheInstalledFiles(t *testing.T) {
	root := repoRoot(t)
	for _, tc := range []struct{ name, rel, copy string }{
		{"USER.md", "workspace/USER.md", templateUser},
		{"MEMORY.md", "workspace/memory/MEMORY.md", templateMemory},
	} {
		got, err := os.ReadFile(filepath.Join(root, tc.rel))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.copy {
			t.Errorf("pkg/agent/prompts/template_* for %s is not a byte-identical copy of %s: update both together", tc.name, tc.rel)
		}
		if !isUnfilledTemplate(string(got), tc.copy) || isUnfilledTemplate(string(got)+"\n- mine\n", tc.copy) {
			t.Errorf("%s: the unfilled-template test is wrong", tc.name)
		}
	}
	if !isUnfilledTemplate("", templateUser) || !isUnfilledTemplate(strings.ReplaceAll(templateUser, "\n", "\r\n")+"  \n", templateUser) {
		t.Error("an empty file or one with other line endings is not recognised as unfilled")
	}
}

// Lean is read by the proactive prompt alone: the owner's chat prompt (full), the
// light prompt and the plain proactive prompt are what they were.
func TestLeanOption_DoesNotTouchOtherPrompts(t *testing.T) {
	al, _ := defaultWorkspaceLoop(t, script())
	cb := al.GetRegistry().GetDefaultAgent().ContextBuilder
	for _, mode := range []PromptMode{PromptFull, PromptLight} {
		a := cb.BuildSystemPromptFor(BuildOptions{Mode: mode})
		b := cb.BuildSystemPromptFor(BuildOptions{Mode: mode, Lean: true})
		if a != b {
			t.Errorf("mode %d: Lean changed the prompt", mode)
		}
	}
	plain := cb.BuildSystemPromptFor(BuildOptions{Mode: PromptProactive, OfferLoadSkill: true})
	lean := cb.BuildSystemPromptFor(BuildOptions{Mode: PromptProactive, OfferLoadSkill: true, Lean: true})
	if !strings.Contains(plain, "## USER.md") || !strings.Contains(plain, "# Long-term Memory") {
		t.Error("the plain proactive prompt lost its files")
	}
	if strings.Contains(lean, "## USER.md") || len(lean) >= len(plain) {
		t.Error("the lean prompt is not leaner")
	}

	full := cb.BuildMessagesWithOptions(nil, "", "hi", nil, "telegram", "424242", BuildOptions{Mode: PromptFull})
	if !strings.Contains(full[0].Content, "Chat ID: 424242") {
		t.Error("the owner chat turn lost its session block")
	}
	asLean := cb.BuildMessagesWithOptions(nil, "", "hi", nil, "telegram", "424242", BuildOptions{Mode: PromptFull, Lean: true})
	if asLean[0].Content != full[0].Content {
		t.Error("Lean changed a full prompt's messages")
	}
}

// Sweep is for a heartbeat turn only: a candidate-driven turn that sets it is
// unchanged by it (it is lean either way, for its own reason: see composeDecided).
func TestSweepTurn_FlagIsIgnoredByCandidateTurns(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "silent"}))
	al, _ := defaultWorkspaceLoopWith(t, prov, ownerFixture)
	// The prompt tells the time to the minute: the two turns must read the same one.
	now := func() time.Time { return time.Date(2026, 12, 25, 8, 44, 59, 0, time.UTC) }
	al.SetClock(now)
	req := candidateTurnRequest()
	req.Sweep = true
	mustRun(t, al, req)
	prov2 := script(respondResponse(map[string]any{"decision": "silent"}))
	al2, _ := defaultWorkspaceLoopWith(t, prov2, ownerFixture)
	al2.SetClock(now)
	req.Sweep = false
	mustRun(t, al2, req)
	if a, b := systemPromptOf(t, prov, 0), systemPromptOf(t, prov2, 0); a != b {
		t.Error("the Sweep flag changed a candidate turn's system prompt")
	}
	if got := offeredTools(prov); slices.Contains(got, tools.NameGetPnLSummary) {
		t.Errorf("a candidate turn got the sweep's tools: %v", got)
	}
}
