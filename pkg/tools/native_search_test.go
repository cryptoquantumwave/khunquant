package tools

import (
	"context"
	"slices"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// The providers package cannot import this one, so it holds the tool's name itself.
func TestWebSearchFunctionIsOurTool(t *testing.T) {
	if providers.WebSearchFunction != NameWebSearch {
		t.Errorf("providers.WebSearchFunction = %q, want %q", providers.WebSearchFunction, NameWebSearch)
	}
}

func TestNativeSearchOpen(t *testing.T) {
	origin := func(o string) context.Context { return WithToolOrigin(context.Background(), o) }
	read := func(ctx context.Context) context.Context { NoteToolCalls(ctx, NameWebFetch); return ctx }
	trusted := func(ctx context.Context) context.Context { NoteToolCalls(ctx, NameGetTicker); return ctx }
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"a person's chat", origin(OriginRemote), true},
		{"a person's sub-turn", WithSubTurn(origin(OriginRemote)), true},
		{"the command line", origin(OriginInternal), true},
		{"cron, clean", egressTurn(OriginCron), true},
		{"cron, after exchange data", trusted(egressTurn(OriginCron)), true},
		{"cron, after a page", read(egressTurn(OriginCron)), false},
		{"cron, no ledger", origin(OriginCron), false},
		{"cron sub-turn", WithSubTurn(egressTurn(OriginCron)), false},
		{"heartbeat", egressTurn(OriginHeartbeat), false},
		{"proactive", WithProactiveTurn(egressTurn(OriginProactive), proactive.TurnProactive), false},
		{"legacy heartbeat kind", WithProactiveTurn(egressTurn(OriginProactive), proactive.TurnHeartbeatLegacy), false},
	} {
		if got := NativeSearchOpen(tc.ctx); got != tc.want {
			t.Errorf("%s: open = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The mark follows web_search through a clone, and opens the model's own search only for a
// turn that could call web_search and whose rule leaves it open.
func TestSetNativeSearch_WithoutAnEngineOfOurs(t *testing.T) {
	marked := NewToolRegistry()
	marked.AllowWebSearch()
	without := func(n string) bool { return n != NameWebSearch }
	person := WithToolOrigin(context.Background(), OriginRemote)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		r    *ToolRegistry
		want bool
	}{
		{"a person", person, marked, true},
		{"a clone", person, marked.Clone(), true},
		{"a clone without web_search", person, marked.CloneFiltered(without), false},
		{"switched off", person, NewToolRegistry(), false},
		{"no registry", person, nil, false},
		{"cron", egressTurn(OriginCron), marked, true},
		{"heartbeat", egressTurn(OriginHeartbeat), marked, false},
		{"proactive", WithProactiveTurn(egressTurn(OriginProactive), proactive.TurnProactive), marked, false},
	} {
		opts := map[string]any{}
		SetNativeSearch(tc.ctx, tc.r, opts)
		if got := providers.WantsNativeSearch(nil, opts); got != tc.want {
			t.Errorf("%s: own search = %v, want %v (options %v)", tc.name, got, tc.want, opts)
		}
	}
	if len(marked.ToProviderDefs()) != 0 {
		t.Error("the mark shows a tool")
	}
}

// nativeLoopProvider searches by itself in its first answer, beside a web_fetch call.
type nativeLoopProvider struct{ native []bool }

func (p *nativeLoopProvider) Chat(_ context.Context, _ []providers.Message, defs []providers.ToolDefinition, _ string, o map[string]any) (*providers.LLMResponse, error) {
	p.native = append(p.native, providers.WantsNativeSearch(defs, o))
	if len(p.native) > 1 {
		return &providers.LLMResponse{Content: "done"}, nil
	}
	return &providers.LLMResponse{
		NativeSearches: []providers.NativeSearch{{Action: "search", Query: "btc"}},
		ToolCalls:      []providers.ToolCall{{ID: "f", Name: NameWebFetch, Arguments: map[string]any{}}},
	}, nil
}

func (p *nativeLoopProvider) GetDefaultModel() string { return "m" }

// The sub-agent loop holds the same rule as the main loop, and leaves the caller's
// options as they were.
func TestRunToolLoop_NativeSearch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		native  []bool
		fetches int
	}{
		{"a person's", WithToolOrigin(context.Background(), OriginRemote), []bool{true, true}, 1},
		{"scheduled job", egressTurn(OriginCron), []bool{true, false}, 0},
		{"heartbeat", egressTurn(OriginHeartbeat), []bool{false, false}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetches := 0
			r := NewToolRegistry()
			r.Register(&stubTool{name: NameWebSearch})
			r.Register(&countedTool{stubTool{name: NameWebFetch}, &fetches})
			p, opts := &nativeLoopProvider{}, map[string]any{"max_tokens": 5}
			if _, err := RunToolLoop(tc.ctx, ToolLoopConfig{Provider: p, Model: "m", Tools: r, MaxIterations: 3, LLMOptions: opts}, nil, "", ""); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(p.native, tc.native) || fetches != tc.fetches {
				t.Errorf("own search per call %v, fetches %d; want %v, %d", p.native, fetches, tc.native, tc.fetches)
			}
			if len(opts) != 1 {
				t.Errorf("the caller's options changed: %v", opts)
			}
		})
	}
}

type countedTool struct {
	stubTool
	n *int
}

func (c *countedTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	*c.n++
	return c.stubTool.Execute(ctx, args)
}
