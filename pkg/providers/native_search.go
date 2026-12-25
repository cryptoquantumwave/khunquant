package providers

import "strings"

// WebSearchFunction is the name of the agent's own web search tool
// (tools.NameWebSearch). A provider with a web search of its own puts that one in its
// place, and only there.
const WebSearchFunction = "web_search"

// WantsNativeSearch reports whether a Chat call may run the provider's own web search:
// web_search is among the tools, so the turn could have searched anyway, and the caller
// did not close it (OptionNoNativeTools). Such a search runs inside the call, where no
// tool gate sees it, so this is decided before the request is sent. Every provider that
// has one asks here and reports what ran in LLMResponse.NativeSearches.
func WantsNativeSearch(tools []ToolDefinition, options map[string]any) bool {
	if off, _ := options[OptionNoNativeTools].(bool); off {
		return false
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
