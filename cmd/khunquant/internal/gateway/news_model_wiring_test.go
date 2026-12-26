package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// searchingModel stands for a ChatGPT login: a news search is answered with citations, an
// article with a parse. It records what each kind of call was given.
type searchingModel struct {
	mu        sync.Mutex
	searches  []string
	reads     int
	citations []string // nil is the usual three
}

func (m *searchingModel) HasNativeSearch() bool   { return true }
func (m *searchingModel) GetDefaultModel() string { return "searching" }

func (m *searchingModel) Chat(_ context.Context, msgs []providers.Message, defs []providers.ToolDefinition, _ string, o map[string]any) (*providers.LLMResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if providers.WantsNativeSearch(defs, o) {
		b, _ := json.Marshal(msgs)
		m.searches = append(m.searches, string(b))
		cited := m.citations
		if cited == nil {
			cited = []string{"http://news.example.com/a", "http://10.0.0.1/secret", "http://wire.sample.org/b"}
		}
		return &providers.LLMResponse{
			Content:        "Read https://prose.example.com/x now",
			Citations:      cited,
			NativeSearches: []providers.NativeSearch{{Action: "search", Query: "BTC news"}},
			Usage:          &providers.UsageInfo{PromptTokens: 9000, CompletionTokens: 300},
		}, nil
	}
	m.reads++
	return &providers.LLMResponse{
		Content: fmt.Sprintf(`{"asset":"BTC","relevant":true,"direction":"up","magnitude":"high","event_type":"regulation","published_at":%q,"summary":"ETF approved."}`,
			time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)),
		Usage: &providers.UsageInfo{PromptTokens: 900, CompletionTokens: 80},
	}, nil
}

type itemEmitter struct {
	discardEmitter
	items  []perception.NewsItem
	health []string
}

func (e *itemEmitter) Emit(ev events.Event) {
	switch p := ev.Payload.(type) {
	case perception.NewsItem:
		e.items = append(e.items, p)
	case sources.SourceHealthPayload:
		e.health = append(e.health, p.State)
	}
}

// The owner's case through the production parts: a ChatGPT login, and DuckDuckGo refusing or
// switched off. The model's citations are fetched by web_fetch's own client, read by the
// tool-less parser, and the second site confirms the first. The holdings' weights and the
// account never reach the model, and both kinds of job are charged to the budget.
func TestNewsModel_TheOwnersCase(t *testing.T) {
	for name, engine := range map[string]sources.NewsSearcher{
		"DuckDuckGo refuses": searchFunc(func(context.Context, string, int) ([]string, error) { return nil, sources.ErrNewsSearchRefused }),
		"DuckDuckGo is off":  newsEngine(nil),
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssemblyFixture(t, func(c *config.Config) { c.Tools.Web.DuckDuckGo.Enabled = false })
			m := &searchingModel{}
			f.al.GetRegistry().GetDefaultAgent().Provider = m
			sched := newTestScheduler(t, config.CognitionConfig{Enabled: true, MaxConcurrentLLM: 1, WakesPerHour: 6, TokensPerDay: 100000})
			proxy := newNewsProxy(t)
			out := &itemEmitter{}
			src := sources.NewNews(sources.NewsOptions{
				Model:  newsModel{sched: sched, can: f.al.CanSearchNews, run: f.al.SearchNewsLinks},
				Search: engine, Fetch: realFetcher(t, proxy), Complete: newsCompleter{sched: sched, run: f.al.CompleteLight},
				Seen: &memNewsSeen{seen: map[string]bool{}},
				Assets: func(context.Context) []sources.NewsAsset {
					return []sources.NewsAsset{{Symbol: "BTC", Weight: 0.7342, Held: true}, {Symbol: "ETH", Weight: 0.2, Held: true}}
				},
				MaxParsesPerRun: 3, MaxParsesPerDay: 12,
			})
			src.Run(context.Background(), out)

			if len(out.items) != 2 || out.items[1].Corroboration != 2 || !slices.Equal(out.health, []string{"ok"}) {
				t.Fatalf("items %+v, health %v", out.items, out.health)
			}
			if hosts := proxy.hosts(); !slices.Equal(hosts, []string{"news.example.com", "wire.sample.org"}) {
				t.Errorf("fetched from %v: want the two cited public pages and nothing from the prose", hosts)
			}
			if len(m.searches) != 1 || !strings.Contains(m.searches[0], `"BTC news"`) || strings.Contains(m.searches[0], "73") ||
				strings.Contains(m.searches[0], "ETH") {
				t.Errorf("searches = %v", m.searches)
			}
			use := sched.Stats().Budget
			if s, p := use[string(turnNewsSearch)], use[string(turnNewsParse)]; s.Wakes != 1 || s.InputTokens != 9000 || p.Wakes != 2 {
				t.Errorf("budget = %+v", use)
			}
		})
	}
}

// Google names every source by an address of its own host that forwards to the page. Taken as
// they are, two sites would be one and nothing would ever be confirmed.
func TestNewsModel_GooglesForwardingAddressesCountAsTheirPages(t *testing.T) {
	proxy := newNewsProxy(t)
	f := newAssemblyFixture(t, func(c *config.Config) {
		c.Tools.Web.DuckDuckGo.Enabled, c.Tools.Web.Proxy = false, proxy.URL
	})
	const fwd = "http://vertexaisearch.cloud.google.com/grounding-api-redirect/"
	f.al.GetRegistry().GetDefaultAgent().Provider = &searchingModel{citations: []string{fwd + "one", fwd + "inside", fwd + "two"}}
	sched := newTestScheduler(t, config.CognitionConfig{Enabled: true, MaxConcurrentLLM: 1, WakesPerHour: 6, TokensPerDay: 100000})
	out := &itemEmitter{}
	sources.NewNews(sources.NewsOptions{
		Model: newsModel{sched: sched, can: f.al.CanSearchNews, run: f.al.SearchNewsLinks},
		Fetch: realFetcher(t, proxy), Complete: newsCompleter{sched: sched, run: f.al.CompleteLight},
		Seen:            &memNewsSeen{seen: map[string]bool{}},
		Assets:          func(context.Context) []sources.NewsAsset { return []sources.NewsAsset{{Symbol: "BTC", Weight: 0.7, Held: true}} },
		MaxParsesPerRun: 3, MaxParsesPerDay: 12,
	}).Run(context.Background(), out)
	if len(out.items) != 2 || out.items[1].Corroboration != 2 || out.items[1].Sources[0].Domain != "example.com" || out.items[1].Sources[1].Domain != "sample.org" {
		t.Fatalf("items = %+v", out.items)
	}
	if slices.Contains(proxy.hosts(), "169.254.169.254") {
		t.Errorf("asked %v", proxy.hosts())
	}
}

// The source asks the model as a budgeted job of its own, so the web_search it is given for
// its engine never does: with no engine there is nothing, with one only the engine.
func TestNewsWebTools_TheEngineIsWithoutTheModel(t *testing.T) {
	for _, engine := range []bool{false, true} {
		f := newAssemblyFixture(t, func(c *config.Config) { c.Tools.Web.DuckDuckGo.Enabled = engine })
		m := &searchingModel{}
		f.al.GetRegistry().GetDefaultAgent().Provider = m
		search, _ := newsWebTools(assemblyDeps{AgentLoop: f.al})
		if (search != nil) != engine {
			t.Errorf("engine %v: got %v", engine, search)
		}
		if newsEngine(search) == nil == engine {
			t.Errorf("engine %v: wrong searcher", engine)
		}
	}
}

// News starts without a search provider when the model can search, and not without web_fetch
// or with web_search switched off.
func TestNewsAssembly_AModelThatSearchesIsEnough(t *testing.T) {
	noEngine := func(c *config.Config) { c.Tools.Web.DuckDuckGo.Enabled = false }
	on := compose(liveWithPerception(), withTriggers(config.ProactiveModeShadow), withCognitionOn, withNews, noEngine)
	for name, tc := range map[string]struct {
		mut  func(*config.Config)
		want bool
	}{
		"no search provider": {on, true},
		"web_fetch off":      {compose(on, func(c *config.Config) { c.Tools.WebFetch.Enabled = false }), false},
		"web_search off":     {compose(on, func(c *config.Config) { c.Tools.Web.Enabled = false }), false},
	} {
		t.Run(name, func(t *testing.T) {
			useSources(t, false, &countingSource{name: "fake"})
			f := newAssemblyFixtureNoBuild(t, tc.mut)
			f.al.GetRegistry().GetDefaultAgent().Provider = &searchingModel{}
			f.build(f.initial)
			if rt := f.services.Perception; rt == nil || (rt.news != nil) != tc.want {
				t.Errorf("news started = %v, want %v", rt != nil && rt.news != nil, tc.want)
			}
		})
	}
}
