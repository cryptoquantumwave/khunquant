package providers

import "strings"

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
