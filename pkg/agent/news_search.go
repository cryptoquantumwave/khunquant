package agent

import (
	"context"
	"errors"
	"regexp"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

const (
	newsSearchSystem = "Search the web for news of the last 24 hours about the financial asset (a coin, token, stock or fund) " +
		"whose ticker symbol the user gives. Search once, open no page. Then list at most five articles, one short line each, " +
		"from different news sites, and cite the article in its line. No introduction, no opinion. If you find none, answer NONE."
	newsSearchMaxTokens = 600
)

var newsSearchSymbol = regexp.MustCompile(`^[A-Z0-9]{1,12}$`)

// SearchNewsLinks asks a model with a web search of its own for recent news about one asset
// and returns the addresses the API says it cited. It is the one call outside a turn that
// may use such a search (providers.OptionNativeSearch), and it is made so that the search
// can neither tell nor do anything:
//
//   - the model is given a fixed prompt and the symbol, nothing else about the owner, so
//     that is all a query can hold, whatever a page tells the model to do;
//   - it has no tools, and this is one call, not a turn: no session, no memory, no loop;
//   - its words are dropped here. Only addresses from the API's data leave, and the caller
//     treats each as an address anybody may have written.
//
// It runs on the light model when that one can search, else on the primary. The caller
// makes it a budgeted cognition job.
func (al *AgentLoop) SearchNewsLinks(ctx context.Context, symbol string) ([]string, providers.UsageInfo, error) {
	if !newsSearchSymbol.MatchString(symbol) {
		return nil, providers.UsageInfo{}, errors.New("agent: not an asset symbol")
	}
	provider, model, ok := al.newsSearchModel()
	if !ok {
		return nil, providers.UsageInfo{}, errors.New("agent: no model that can search the web")
	}
	resp, err := providers.Retry(ctx, "news", func() (*providers.LLMResponse, error) {
		return provider.Chat(ctx, []providers.Message{
			{Role: "system", Content: newsSearchSystem},
			{Role: "user", Content: symbol + " news"},
		}, nil, model, map[string]any{
			"max_tokens": newsSearchMaxTokens, "temperature": 0.0, providers.OptionNativeSearch: true,
		})
	})
	if err != nil {
		return nil, providers.UsageInfo{}, err
	}
	if resp == nil {
		return nil, providers.UsageInfo{}, errors.New("agent: the provider returned no response")
	}
	tools.NoteNativeSearch(ctx, "news", resp, map[string]any{"model": model, "links": len(resp.Citations)})
	var usage providers.UsageInfo
	if resp.Usage != nil {
		usage = *resp.Usage
	}
	return resp.Citations, usage, nil
}

// CanSearchNews reports whether SearchNewsLinks has a model to ask: web_search is switched
// on (tools.web.enabled) and the light or the primary model can search by itself.
func (al *AgentLoop) CanSearchNews() bool {
	_, _, ok := al.newsSearchModel()
	return ok
}

func (al *AgentLoop) newsSearchModel() (providers.LLMProvider, string, bool) {
	reg := al.GetRegistry()
	if reg == nil {
		return nil, "", false
	}
	agent := reg.GetDefaultAgent()
	if agent == nil || agent.Tools == nil || !agent.Tools.AllowsWebSearch() {
		return nil, "", false
	}
	if p, model, ok := agent.lightModel(); ok && providers.HasNativeSearch(p) {
		return p, model, true
	}
	if providers.HasNativeSearch(agent.Provider) {
		return agent.Provider, resolvedCandidateModel(agent.Candidates, agent.Model), true
	}
	return nil, "", false
}
