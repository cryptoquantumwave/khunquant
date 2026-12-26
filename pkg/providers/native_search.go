package providers

import (
	"errors"
	"net/http"
	"strings"
)

// OptionNativeSearch is the Chat option that says the turn may search the web although no
// web_search is among its tools, because the agent has no search engine of its own to
// serve one. A provider without a search ignores it, so its model is not shown a tool that
// can only fail.
const OptionNativeSearch = "native_search"

// WebSearchFunction is the name of the agent's own web search tool
// (tools.NameWebSearch). A provider with a web search of its own puts that one in its
// place, and only there.
const WebSearchFunction = "web_search"

// WantsNativeSearch reports whether a Chat call may run the provider's own web search:
// web_search is among the tools, or the caller says the turn may search without it
// (OptionNativeSearch), and the caller did not close it (OptionNoNativeTools). Such a search runs inside the call, where no
// tool gate sees it, so this is decided before the request is sent. Every provider that
// has one asks here and reports what ran in LLMResponse.NativeSearches.
func WantsNativeSearch(tools []ToolDefinition, options map[string]any) bool {
	if off, _ := options[OptionNoNativeTools].(bool); off {
		return false
	}
	if on, _ := options[OptionNativeSearch].(bool); on {
		return true
	}
	for _, t := range tools {
		if isWebSearchFunction(t) {
			return true
		}
	}
	return false
}

func isWebSearchFunction(t ToolDefinition) bool {
	return t.Type == "function" && strings.EqualFold(t.Function.Name, WebSearchFunction)
}

// NativeSearcher is an optional interface of a provider that has a web search of its own.
type NativeSearcher interface {
	// HasNativeSearch reports whether a call that may search (WantsNativeSearch) would.
	HasNativeSearch() bool
}

// HasNativeSearch reports whether p has a web search of its own.
func HasNativeSearch(p LLMProvider) bool {
	n, ok := p.(NativeSearcher)
	return ok && n.HasNativeSearch()
}

// SeparateSearcher is an optional interface of a NativeSearcher whose search cannot run
// beside tools: it is a call of its own (IsSearchCall), never a part of a turn. A turn on
// such a provider is offered our web_search, which that call then serves.
type SeparateSearcher interface {
	NativeSearcher
	SearchesApart() bool
}

// SearchesInTurn reports whether p's model searches the web inside a call that has tools.
func SearchesInTurn(p LLMProvider) bool {
	s, ok := p.(SeparateSearcher)
	return HasNativeSearch(p) && (!ok || !s.SearchesApart())
}

// IsSearchCall reports whether a Chat call is a web search and nothing else: it may search,
// it has no tools, and it is no step of an agent turn (those carry a prompt_cache_key). A
// SeparateSearcher searches in such a call only, so a backend that refuses the search tool
// can never cost a turn its answer.
func IsSearchCall(tools []ToolDefinition, options map[string]any) bool {
	key, _ := options["prompt_cache_key"].(string)
	return len(tools) == 0 && key == "" && WantsNativeSearch(nil, options)
}

// OptionSearchCaller names, in the options of a search call, what it is for. Providers
// ignore it; the lab's scripted model tells the calls apart by it.
const OptionSearchCaller = "search_caller"

// ErrSearchToolRefused says that a backend refused the request because of the web search
// tool in it. Asking again the same way is pointless.
var ErrSearchToolRefused = errors.New("the model's backend refused its web search tool")

// searchCallMinTokens is the least output a search call allows for: on a model that thinks,
// the thoughts and the search queries count too, and a small cap ends the call before the
// answer that carries the citations.
const searchCallMinTokens = 4096

// searchToolRefused judges a failed search call by its status and error text. A search call
// holds a short fixed prompt and one tool, so a 400 is about the tool, unless the text says
// that it is about money, a limit, a login or something passing.
func searchToolRefused(status int, body string) bool {
	if status != http.StatusBadRequest {
		return false
	}
	body = strings.ToLower(body)
	// No room for the call, or a failing server, passes, even where the text names the tool.
	if matchesAny(body, overloadedPatterns) || matchesAny(body, serverFailurePatterns) {
		return false
	}
	if strings.Contains(body, "web search") || strings.Contains(body, "web_search") || strings.Contains(body, "googlesearch") {
		return true
	}
	switch classifyByMessage(body) {
	case "", FailoverFormat:
		return true
	}
	return false
}
