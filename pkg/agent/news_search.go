package agent

import (
	"context"
	"errors"
	"regexp"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

const (
	newsSearchSystem = "Search the web for news of the last 24 hours about the financial asset (a coin, token, stock or fund) " +
		"whose ticker symbol the user gives. The word crypto or stock after the symbol says what the asset is. " +
		"When a kind of event follows, look for news of that kind. Search once, open no page. Then list at most five articles, one short line each, " +
		"from different news sites, and cite the article in its line. No introduction, no opinion. If you find none, answer NONE."
	// newsSearchMaxTokens caps what the search may write. The answer needs few; the rest is
	// for a model that thinks first, whose thoughts and search queries count too: half this
	// has cut an answer before it began. Only the cited addresses leave the call, and it
	// costs what is used. The Google and Claude logins raise a search call to at least 4096
	// whatever is asked for, which this is above.
	newsSearchMaxTokens = 8192
)

var newsSearchSymbol = regexp.MustCompile(`^[A-Z0-9]{1,12}$`)

// SearchNewsLinks asks a model with a web search of its own for recent news about one asset,
// crypto or stock as kind says ("" when not known), of one kind of event when eventType is
// not "", and returns the addresses the API says it
// cited. It is the one call outside a turn that may use such a search
// (providers.OptionNativeSearch), and it is made so that the search can neither tell nor do
// anything:
//
//   - the model is given a fixed prompt, the symbol, "crypto" or "stock" when that is known
//     and at most one word of the closed list perception.NewsEventTypes, nothing else about
//     the owner, so that is all a query can hold, whatever a page tells the model to do;
//   - it has no tools, and this is one call, not a turn: no session, no memory, no loop;
//   - its words are dropped here. Only addresses from the API's data leave, and the caller
//     treats each as an address anybody may have written.
//
// It runs on the light model when that one can search, else on the primary. The caller
// makes it a budgeted cognition job.
func (al *AgentLoop) SearchNewsLinks(
	ctx context.Context, symbol, kind, eventType string,
) ([]string, providers.UsageInfo, error) {
	if !newsSearchSymbol.MatchString(symbol) {
		return nil, providers.UsageInfo{}, errors.New("agent: not an asset symbol")
	}
	if kind != "" && kind != perception.NewsKindCrypto && kind != perception.NewsKindStock {
		return nil, providers.UsageInfo{}, errors.New("agent: not a kind of asset")
	}
	if eventType != "" && !perception.ValidNewsEnum(eventType, perception.NewsEventTypes) {
		return nil, providers.UsageInfo{}, errors.New("agent: not a kind of news event")
	}
	query := perception.NewsQuery(symbol, kind, eventType)
	provider, model, ok := al.newsSearchModel()
	if !ok {
		return nil, providers.UsageInfo{}, errors.New("agent: no model that can search the web")
	}
	resp, err := providers.Retry(ctx, "news", func() (*providers.LLMResponse, error) {
		return provider.Chat(ctx, []providers.Message{
			{Role: "system", Content: newsSearchSystem},
			{Role: "user", Content: query},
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
// on (tools.web.enabled) and the light or the primary model can search by itself, and its
// backend has not refused to.
func (al *AgentLoop) CanSearchNews() bool {
	_, _, ok := al.newsSearchModel()
	return ok
}

func (al *AgentLoop) newsSearchModel() (providers.LLMProvider, string, bool) {
	reg := al.GetRegistry()
	if reg == nil {
		return nil, "", false
	}
	return al.searchModel(reg.GetDefaultAgent())
}
