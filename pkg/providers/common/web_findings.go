package common

import (
	"fmt"
	"slices"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/protocoltypes"
)

// The bounds of a search call to Claude (a request whose one tool is the API's web search).
const (
	// ClaudeSearchMaxUses bounds the searches of one call. Where a search costs money,
	// this is what one question can cost.
	ClaudeSearchMaxUses = 3
	// ClaudeSearchMaxPauses bounds how often a paused call is continued.
	ClaudeSearchMaxPauses = 3
	// ClaudeSearchMinTokens is the least output the call allows for: thoughts count too.
	ClaudeSearchMinTokens = 4096
)

// WebFindings collects what a provider's API reports of its own web search.
type WebFindings struct {
	Searches []protocoltypes.NativeSearch
	Cited    []string // addresses the answer cites
	Sources  []string // addresses the search found

	Answered  int    // searches that worked, with results or without
	ErrorCode string // of the last search that failed
}

// AddSearch records one search.
func (f *WebFindings) AddSearch(query string) {
	f.Searches = append(f.Searches, protocoltypes.NativeSearch{Action: "search", Query: query})
}

// Failed is an error when every search failed. Claude's API answers 200 then, and the
// model goes on from memory, which is no search result.
func (f *WebFindings) Failed() error {
	if f.Answered > 0 || f.ErrorCode == "" {
		return nil
	}
	return fmt.Errorf("claude web search: %s", f.ErrorCode)
}

// Citations is every address once, those the answer cites first.
func (f *WebFindings) Citations() []string {
	var out []string
	for _, u := range append(slices.Clone(f.Cited), f.Sources...) {
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}
