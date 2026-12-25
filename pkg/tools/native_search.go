package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/utils"
)

// NativeSearchOpen reports whether the model call about to be made in ctx may use the
// provider's own web search in place of web_search. Whether web_search is offered at all
// is not asked here (see SetNativeSearch).
//
// Such a search is egress that checkEgress cannot see: it runs inside the model call, it
// may search several times, and it may open a page whose address the model took from a
// result. So it is decided before the request, by who started the turn:
//
//   - a person's turn: open, always, as web_search is;
//   - a scheduled job's own turn: open until the turn has read outside text, by this
//     search or by a tool. That is the egress rule held per model call; inside the one
//     call the number of searches is the provider's;
//   - every other autonomous turn (heartbeat, proactive, and any autonomous sub-turn):
//     closed. It is sent our web_search function, whose one call checkEgress bounds.
func NativeSearchOpen(ctx context.Context) bool {
	origin := ToolOrigin(ctx)
	if !IsAutonomousOrigin(origin) {
		return true
	}
	return origin == OriginCron && !IsSubTurn(ctx) && !proactive.TaintFrom(ctx).SeenOutside()
}

// AllowWebSearch records that web_search is switched on for the agent, also when no search
// engine of ours is usable and so no tool is registered. A model with a search of its own
// may then still search; any other model is not shown a tool that can only fail. A clone
// keeps the mark if it keeps web_search.
func (r *ToolRegistry) AllowWebSearch() {
	r.mu.Lock()
	r.webSearch = true
	r.mu.Unlock()
}

// AllowsWebSearch reports the mark AllowWebSearch sets.
func (r *ToolRegistry) AllowsWebSearch() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.webSearch
}

// SetNativeSearch puts into opts, the Chat options of the model call about to be made in
// ctx with r's tools, what the provider may do with its own web search: nothing when the
// turn's rule closes it, else use it where the turn could call web_search.
func SetNativeSearch(ctx context.Context, r *ToolRegistry, opts map[string]any) {
	switch {
	case !NativeSearchOpen(ctx):
		opts[providers.OptionNoNativeTools] = true
	case r != nil && r.AllowsWebSearch() && turnMayCall(ctx, NameWebSearch):
		opts[providers.OptionNativeSearch] = true
	}
}

// NoteNativeSearch records the searches a model response says the model made by itself:
// the turn has read outside text, as after a call of web_search, and one log line says
// what was looked up. A tool loop calls it before it uses anything else of the response.
func NoteNativeSearch(ctx context.Context, component string, resp *providers.LLMResponse, fields map[string]any) {
	if resp == nil || len(resp.NativeSearches) == 0 {
		return
	}
	proactive.TaintFrom(ctx).ReadOutside()

	steps := make([]string, 0, len(resp.NativeSearches))
	for _, s := range resp.NativeSearches {
		// Quoted: a query is the model's text and an address can be a web page's.
		step := s.Action
		if s.Query != "" {
			step += fmt.Sprintf(" %q", s.Query)
		}
		if s.URL != "" {
			step += fmt.Sprintf(" %q", s.URL)
		}
		if step == "" {
			step = "not reported"
		}
		steps = append(steps, step)
	}
	out := map[string]any{"tool": NameWebSearch, "count": len(steps), "origin": ToolOrigin(ctx)}
	for k, v := range fields {
		out[k] = v
	}
	// Redact before truncating: a secret cut at the boundary would leave its prefix.
	logger.InfoCF(component, "The model searched the web itself: "+
		utils.Truncate(logger.Redact(strings.Join(steps, " | ")), 400), out)
}
