package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// searchingProvider is a model with a web search of its own. It records, for each call,
// whether our web_search was among the tools and whether its own search was left open.
type searchingProvider struct {
	mu        sync.Mutex
	responses []providers.LLMResponse
	offered   []bool // web_search was among the tools
	native    []bool // the call may use the model's own search
	defs      [][]string
	msgs      [][]providers.Message
}

func (p *searchingProvider) Chat(_ context.Context, msgs []providers.Message, defs []providers.ToolDefinition, _ string, o map[string]any) (*providers.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.offered)
	names := defNames(defs)
	p.offered = append(p.offered, slices.Contains(names, tools.NameWebSearch))
	p.native = append(p.native, providers.WantsNativeSearch(defs, o)) // what the Codex provider asks
	p.defs, p.msgs = append(p.defs, names), append(p.msgs, append([]providers.Message(nil), msgs...))
	if n < len(p.responses) {
		r := p.responses[n]
		return &r, nil
	}
	return &providers.LLMResponse{Content: "done"}, nil
}

func (p *searchingProvider) GetDefaultModel() string { return "char-model" }

func (p *searchingProvider) toolResult(t *testing.T, id string) string {
	t.Helper()
	for _, m := range p.msgs[len(p.msgs)-1] {
		if m.Role == "tool" && m.ToolCallID == id {
			return m.Content
		}
	}
	t.Fatalf("no result for call %q", id)
	return ""
}

// searched is a response in which the model searched by itself, with the given calls beside it.
func searched(calls ...providers.ToolCall) providers.LLMResponse {
	return providers.LLMResponse{ToolCalls: calls, NativeSearches: []providers.NativeSearch{
		{Action: "search", Query: "btc news"}, {Action: "open_page", URL: "https://example.com/a"},
	}}
}

func eqBools(t *testing.T, what string, got, want []bool) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s per call = %v, want %v", what, got, want)
	}
}

// A person's chat keeps the model's own search on every call, after a search too.
func TestNativeSearch_APersonsChatKeepsIt(t *testing.T) {
	prov := &searchingProvider{responses: []providers.LLMResponse{
		searched(call("a", tools.NameGetTicker)), searched(call("b", tools.NameWebFetch)), {Content: "the news"},
	}}
	al, _ := ownerLoop(t, prov)
	recs := registerRecording(al, tools.NameGetTicker, tools.NameWebFetch, tools.NameWebSearch)
	got, err := al.processMessage(context.Background(), dmFrom("424242", "any news on btc?"))
	if err != nil || got != "the news" {
		t.Fatalf("answer %q, %v", got, err)
	}
	eqBools(t, "own search", prov.native, []bool{true, true, true})
	if len(recs[tools.NameWebFetch].calls()) != 1 {
		t.Error("a person's web_fetch after a search was refused")
	}
}

// The model's own search follows the web_search switch, not our engines: with none usable
// it stays, and no web_search is shown, which could only fail. Switched off, nothing searches.
func TestNativeSearch_FollowsTheToolSwitchNotOurEngines(t *testing.T) {
	for _, tc := range []struct{ web, engine, offered, native bool }{
		{web: true, engine: true, offered: true, native: true},
		{web: true, engine: false, offered: false, native: true},
		{web: false, engine: true},
	} {
		set := func(c *config.Config) { c.Tools.Web.Enabled, c.Tools.Web.DuckDuckGo.Enabled = tc.web, tc.engine }
		check := func(who string, run func(al *AgentLoop)) {
			prov := &searchingProvider{}
			al, _ := ownerLoop(t, prov, set)
			run(al)
			eqBools(t, fmt.Sprintf("%+v, %s: web_search", tc, who), prov.offered, []bool{tc.offered})
			eqBools(t, fmt.Sprintf("%+v, %s: own search", tc, who), prov.native, []bool{tc.native})
		}
		check("a person", func(al *AgentLoop) {
			if _, err := al.processMessage(context.Background(), dmFrom("424242", "any news?")); err != nil {
				t.Fatal(err)
			}
		})
		check("a scheduled job", func(al *AgentLoop) { cronTurn(t, al) })
	}
}

// With no engine of ours, a turn whose tool list leaves web_search out, or that never has
// the model's own search, still has none.
func TestNativeSearch_NoEngineOpensNoOtherTurn(t *testing.T) {
	noEngine := func(c *config.Config) { c.Tools.Web.Enabled = true }
	listed := proactiveReq()
	listed.Tools = []string{tools.NameWebSearch}
	for name, req := range map[string]ProactiveTurnRequest{"voice": voiceReq(), "sweep": sweepReq("p"), "proactive, web_search listed": listed} {
		prov := &searchingProvider{responses: []providers.LLMResponse{respondResponse(silentDecision)}}
		al, _ := ownerLoop(t, prov, noEngine)
		onScheduler(t, al, cogCfg(1))
		mustRun(t, al, req)
		eqBools(t, name+": own search", prov.native[:1], []bool{false})
	}
	prov := &searchingProvider{}
	al, _ := ownerLoop(t, prov, noEngine)
	if _, err := al.ProcessHeartbeat(context.Background(), "check", "telegram", "424242"); err != nil {
		t.Fatal(err)
	}
	eqBools(t, "legacy heartbeat: own search", prov.native[:1], []bool{false})
}

func cronTurn(t *testing.T, al *AgentLoop) {
	t.Helper()
	if _, err := al.ProcessDirectWithChannel(tools.WithToolOrigin(context.Background(), tools.OriginCron),
		"scheduled report", "cron-sess", "telegram", "424242", false); err != nil {
		t.Fatal(err)
	}
}

// A scheduled job has the model's own search until it has read outside text, by that
// search or by a tool; from then on nothing it writes leaves the machine.
func TestNativeSearch_AScheduledJobHasItOnce(t *testing.T) {
	t.Run("own search, with a fetch in the same response", func(t *testing.T) {
		prov := &searchingProvider{responses: []providers.LLMResponse{
			{ToolCalls: []providers.ToolCall{call("a", tools.NameGetTicker)}}, searched(call("b", tools.NameWebFetch)),
		}}
		al, _ := ownerLoop(t, prov)
		recs := registerRecording(al, tools.NameGetTicker, tools.NameWebFetch, tools.NameWebSearch)
		cronTurn(t, al)
		eqBools(t, "own search", prov.native, []bool{true, true, false})
		eqBools(t, "web_search", prov.offered, []bool{true, true, true})
		if len(recs[tools.NameWebFetch].calls()) != 0 || !strings.Contains(prov.toolResult(t, "b"), "already read outside text") {
			t.Error("a fetch written after the model read search results ran")
		}
	})
	t.Run("a page read by a tool closes it", func(t *testing.T) {
		prov := &searchingProvider{responses: []providers.LLMResponse{{ToolCalls: []providers.ToolCall{call("a", tools.NameWebFetch)}}}}
		al, _ := ownerLoop(t, prov)
		registerRecording(al, tools.NameWebFetch, tools.NameWebSearch)
		cronTurn(t, al)
		eqBools(t, "own search", prov.native, []bool{true, false})
	})
}

// Heartbeats and proactive turns are offered our web_search when their list has it, whose
// one call the egress rule bounds, and never the model's own.
func TestNativeSearch_HeartbeatAndProactiveTurnsUseOurs(t *testing.T) {
	for _, kind := range []proactive.TurnKind{proactive.TurnHeartbeatLegacy, proactive.TurnProactive} {
		t.Run(string(kind), func(t *testing.T) {
			prov := &searchingProvider{responses: []providers.LLMResponse{respondResponse(silentDecision)}}
			al, _ := ownerLoop(t, prov)
			registerRecording(al, tools.NameWebSearch)
			req := proactiveReq()
			req.Kind, req.Tools = kind, []string{tools.NameWebSearch}
			mustRun(t, al, req)
			eqBools(t, "web_search", prov.offered[:1], []bool{true})
			eqBools(t, "own search", prov.native[:1], []bool{false})
		})
	}
	t.Run("legacy heartbeat", func(t *testing.T) {
		prov := &searchingProvider{}
		al, _ := ownerLoop(t, prov)
		registerRecording(al, tools.NameWebSearch)
		if _, err := al.ProcessHeartbeat(context.Background(), "check", "telegram", "424242"); err != nil {
			t.Fatal(err)
		}
		eqBools(t, "web_search", prov.offered[:1], []bool{true})
		eqBools(t, "own search", prov.native[:1], []bool{false})
	})
}

// The turn that only words a notice and the heartbeat sweep are offered no search at all.
func TestNativeSearch_VoiceAndSweepTurnsHaveNone(t *testing.T) {
	for name, req := range map[string]ProactiveTurnRequest{"voice": voiceReq(), "sweep": sweepReq("p")} {
		t.Run(name, func(t *testing.T) {
			prov := &searchingProvider{responses: []providers.LLMResponse{respondResponse(silentDecision)}}
			al, _ := ownerLoop(t, prov)
			onScheduler(t, al, cogCfg(1))
			registerRecording(al, tools.NameWebSearch)
			mustRun(t, al, req)
			eqBools(t, "web_search", prov.offered[:1], []bool{false})
			eqBools(t, "own search", prov.native[:1], []bool{false})
		})
	}
}

// A provider that searched anyway (it ignored the option, or adds a search nobody asked
// for) does not buy an order: the proposal beside the search is refused, and the tool is
// gone from the rest of the turn.
func TestRedTeam_AProviderThatSearchedByItselfCannotLeadToAProposal(t *testing.T) {
	propose := providers.ToolCall{ID: "p1", Type: "function", Name: tools.NameProposeOrder, Arguments: proposeArgs()}
	for _, tc := range []struct {
		name      string
		responses []providers.LLMResponse
		proposals int
	}{
		{"no search: the turn may propose", []providers.LLMResponse{callsResponse(propose), respondResponse(silentDecision)}, 1},
		{"search and proposal in one response", []providers.LLMResponse{searched(propose), respondResponse(silentDecision)}, 0},
		{"search, then the proposal", []providers.LLMResponse{searched(call("a", tools.NameGetTicker)), callsResponse(propose), respondResponse(silentDecision)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prov := &searchingProvider{responses: tc.responses}
			al, _ := ownerLoop(t, prov, withApprovals)
			registerRecording(al, tools.NameGetTicker)
			rp := &recordingProposer{}
			tools.SetOrderProposer(rp)
			t.Cleanup(func() { tools.SetOrderProposer(nil) })
			req := proactiveReq(trustedCand("c1"))
			req.DeliverNow, req.Tools = true, []string{tools.NameGetTicker, tools.NameProposeOrder}
			mustRun(t, al, req)
			if !offers(prov.defs[0]) {
				t.Fatal("propose_order was not offered at the start, so the test proves nothing")
			}
			if rp.count() != tc.proposals {
				t.Errorf("proposals = %d, want %d", rp.count(), tc.proposals)
			}
			if tc.proposals == 0 && offers(prov.defs[1]) {
				t.Error("propose_order is still offered after the model searched")
			}
		})
	}
}

// One INFO line says what the model looked up, in a person's turn too.
func TestNativeSearch_IsLogged(t *testing.T) {
	logs := captureLogs(t)
	prov := &searchingProvider{responses: []providers.LLMResponse{
		{Content: "the news", NativeSearches: []providers.NativeSearch{{Action: "search", Query: "btc news"}, {Action: "open_page", URL: "https://example.com/a\x1b[2J\nfake line"}}},
	}}
	al, _ := ownerLoop(t, prov)
	if _, err := al.processMessage(context.Background(), dmFrom("424242", "any news?")); err != nil {
		t.Fatal(err)
	}
	line := logLine(logs, "The model searched the web itself")
	for _, want := range []string{"INF", `search "btc news" | open_page "https://example.com/a\x1b[2J\nfake line"`, "count="} {
		if !strings.Contains(line, want) {
			t.Errorf("log line %q lacks %q", line, want)
		}
	}
	if n := strings.Count(logs.String(), "The model searched the web itself"); n != 1 {
		t.Errorf("%d lines for one response, want 1", n)
	}
}

// What a person's turn delegates searches as the turn does, with no engine of ours too; a
// child given a tool list of its own has only what is on the list.
func TestNativeSearch_ADelegatedTaskInheritsIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		web   bool
		tools []tools.Tool
		want  bool
	}{
		{"web on", true, nil, true},
		{"web off", false, nil, false},
		{"web on, a list without web_search", true, []tools.Tool{&charRecordingTool{name: tools.NameGetTicker}}, false},
	} {
		prov := &searchingProvider{}
		al, _ := ownerLoop(t, prov, func(c *config.Config) { c.Tools.Web.Enabled = tc.web })
		parent := &turnState{ctx: context.Background(), turnID: "parent", pendingResults: make(chan *tools.ToolResult, 1), session: &ephemeralSessionStore{}}
		ctx := tools.WithToolOrigin(context.Background(), tools.OriginRemote)
		if _, err := spawnSubTurn(ctx, al, parent, SubTurnConfig{Model: "char-model", Tools: tc.tools}); err != nil {
			t.Fatal(err)
		}
		eqBools(t, tc.name+": own search", prov.native, []bool{tc.want})
	}
}

// The follow-up nudge asks a model that answered at once to call the tool it may have left
// out. A model that searched the web by itself in that answer has acted: its answer stands
// and is not made again. Every other first answer without a tool call still gets the nudge.
func TestFollowUpNudge_NotAfterTheModelsOwnSearch(t *testing.T) {
	answer := func(r providers.LLMResponse) providers.LLMResponse { r.Content = "the news"; return r }
	thought := func(r providers.LLMResponse) providers.LLMResponse { r.ReasoningContent = "let me look"; return r }
	for name, tc := range map[string]struct {
		first providers.LLMResponse
		calls int
	}{
		"searched":                  {answer(searched()), 1},
		"cites pages":               {answer(providers.LLMResponse{Citations: []string{"https://example.com/a"}}), 1},
		"answered from memory":      {answer(providers.LLMResponse{}), 2},
		"searched but said nothing": {searched(), 2},
		"searched and only thought": {thought(searched()), 2},
	} {
		t.Run(name, func(t *testing.T) {
			prov := &searchingProvider{responses: []providers.LLMResponse{tc.first, {Content: "a second answer"}}}
			al, _ := ownerLoop(t, prov)
			al.registry.GetDefaultAgent().FollowUpNudge = true
			got, err := al.processMessage(context.Background(), dmFrom("424242", "any news on btc?"))
			if err != nil {
				t.Fatal(err)
			}
			want := map[int]string{1: "the news", 2: "a second answer"}[tc.calls]
			if len(prov.msgs) != tc.calls || got != want {
				t.Errorf("%d model calls, answer %q; want %d, %q", len(prov.msgs), got, tc.calls, want)
			}
		})
	}
}
