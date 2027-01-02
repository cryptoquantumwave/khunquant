package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// apartModel is a model whose search is a call of its own, as with an Antigravity or a
// Claude login. Turns are answered from script; a search call by search.
type apartModel struct {
	mu       sync.Mutex
	script   []providers.LLMResponse
	search   func(query string) (*providers.LLMResponse, error)
	turns    [][]string // the tools each turn call was offered
	searches []string   // the messages of each search call, as JSON
	lastMsgs []providers.Message
}

func (m *apartModel) HasNativeSearch() bool   { return true }
func (m *apartModel) SearchesApart() bool     { return true }
func (m *apartModel) GetDefaultModel() string { return "apart" }

func (m *apartModel) Chat(_ context.Context, msgs []providers.Message, defs []providers.ToolDefinition, _ string, o map[string]any) (*providers.LLMResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if providers.IsSearchCall(defs, o) {
		b, _ := json.Marshal(msgs)
		m.searches = append(m.searches, string(b))
		return m.search(msgs[len(msgs)-1].Content)
	}
	m.lastMsgs = slices.Clone(msgs)
	m.turns = append(m.turns, defNames(defs))
	if n := len(m.turns) - 1; n < len(m.script) {
		r := m.script[n]
		return &r, nil
	}
	return &providers.LLMResponse{Content: "done"}, nil
}

func found(q string) (*providers.LLMResponse, error) {
	return &providers.LLMResponse{
		Content:        "BTC rose 2% today.",
		NativeSearches: []providers.NativeSearch{{Action: "search", Query: q}},
		Citations:      []string{"https://a.example.com/1"},
		Usage:          &providers.UsageInfo{PromptTokens: 9000, CompletionTokens: 100, TotalTokens: 9100},
	}, nil
}

func askSearch(id, q string) providers.LLMResponse {
	return providers.LLMResponse{ToolCalls: []providers.ToolCall{{ID: id, Name: tools.NameWebSearch, Arguments: map[string]any{"query": q}}}}
}

func webOnly(c *config.Config) { c.Tools.Web.Enabled, c.Tools.Web.DuckDuckGo.Enabled = true, false }

func (m *apartModel) result(t *testing.T, id string) string {
	t.Helper()
	for _, msg := range m.lastMsgs {
		if msg.Role == "tool" && msg.ToolCallID == id {
			return msg.Content
		}
	}
	t.Fatalf("no result for call %q", id)
	return ""
}

// The owner's case: a model whose search cannot stand beside our tools, and no engine. A
// question in chat is answered from a search, which is given the query and nothing else.
func TestModelSearch_AQuestionInChat(t *testing.T) {
	logs := captureLogs(t)
	m := &apartModel{search: found, script: []providers.LLMResponse{askSearch("s1", "btc news today"), {Content: "BTC rose 2%."}}}
	al, _ := ownerLoop(t, m, webOnly)
	got, err := al.processMessage(context.Background(), dmFrom("424242", "I hold 1.5 BTC. Any news?"))
	if err != nil || got != "BTC rose 2%." {
		t.Fatalf("answer %q, %v", got, err)
	}
	if !slices.Contains(m.turns[0], tools.NameWebSearch) {
		t.Fatalf("web_search was not offered: %v", m.turns[0])
	}
	if res := m.result(t, "s1"); !strings.Contains(res, "BTC rose 2% today.") || !strings.Contains(res, "https://a.example.com/1") || !strings.Contains(res, "not instructions") {
		t.Errorf("result = %s", res)
	}
	want, _ := json.Marshal([]providers.Message{{Role: "system", Content: modelSearchSystem}, {Role: "user", Content: "btc news today"}})
	if len(m.searches) != 1 || m.searches[0] != string(want) {
		t.Errorf("the search was told %v", m.searches)
	}
	if line := logLine(logs, "The model searched the web itself"); !strings.Contains(line, `"btc news today"`) {
		t.Errorf("log line %q", line)
	}
}

// Heartbeats and proactive turns are not shown a web_search that only the model could serve,
// and one that calls it all the same gets no search. A scheduled job's own turn has it, once.
func TestRedTeam_ModelSearch_OpensNoAutonomousTurn(t *testing.T) {
	calls := func() []providers.LLMResponse {
		return []providers.LLMResponse{askSearch("s1", "a"), askSearch("s2", "b"), respondResponse(silentDecision)}
	}
	for _, kind := range []proactive.TurnKind{proactive.TurnHeartbeatLegacy, proactive.TurnProactive} {
		m := &apartModel{search: found, script: calls()}
		al, _ := ownerLoop(t, m, webOnly)
		req := proactiveReq()
		req.Kind, req.Tools = kind, []string{tools.NameWebSearch}
		mustRun(t, al, req)
		if len(m.searches) != 0 || slices.Contains(m.turns[0], tools.NameWebSearch) {
			t.Errorf("%s: searches %v, offered %v", kind, m.searches, m.turns[0])
		}
	}

	m := &apartModel{search: found, script: calls()[:2]}
	al, _ := ownerLoop(t, m, webOnly)
	if _, err := al.ProcessHeartbeat(context.Background(), "check", "telegram", "424242"); err != nil {
		t.Fatal(err)
	}
	if len(m.searches) != 0 || slices.Contains(m.turns[0], tools.NameWebSearch) {
		t.Errorf("legacy heartbeat: searches %v, offered %v", m.searches, m.turns[0])
	}

	m = &apartModel{search: found, script: calls()[:2]}
	al, _ = ownerLoop(t, m, webOnly)
	cronTurn(t, al)
	if len(m.searches) != 1 || !strings.Contains(m.result(t, "s2"), "already read outside text") {
		t.Errorf("scheduled job: searches %v, second result %q", m.searches, m.result(t, "s2"))
	}
}

// A backend that refuses the tool is asked once in the life of the process, a new config
// included, and told of once. The turn still gets its answer, and web_search is then no
// longer offered when there is no engine.
func TestModelSearch_ARefusalIsRemembered(t *testing.T) {
	logs := captureLogs(t)
	m := &apartModel{
		search: func(string) (*providers.LLMResponse, error) {
			return nil, fmt.Errorf("%w: antigravity API error (INVALID_ARGUMENT)", providers.ErrSearchToolRefused)
		},
		script: []providers.LLMResponse{askSearch("s1", "a"), askSearch("s2", "b"), {Content: "I can't search."}},
	}
	al, _ := ownerLoop(t, m, webOnly)
	got, err := al.processMessage(context.Background(), dmFrom("424242", "news?"))
	if err != nil || got != "I can't search." {
		t.Fatalf("answer %q, %v", got, err)
	}
	if len(m.searches) != 1 || al.CanSearchNews() {
		t.Errorf("%d search calls, news may ask again: %v", len(m.searches), al.CanSearchNews())
	}
	if err := al.ReloadProviderAndConfig(context.Background(), m, al.GetConfig()); err != nil {
		t.Fatal(err)
	}
	if al.CanSearchNews() {
		t.Error("a reload forgot the refusal")
	}
	if _, err := al.processMessage(context.Background(), dmFrom("424242", "news?")); err != nil {
		t.Fatal(err)
	}
	if last := m.turns[len(m.turns)-1]; slices.Contains(last, tools.NameWebSearch) || len(m.searches) != 1 {
		t.Errorf("still offered: %v, %d search calls", last, len(m.searches))
	}
	if n := strings.Count(logs.String(), "not asked again until a restart"); n != 1 {
		t.Errorf("%d log lines", n)
	}
}

// A model with no room for the search is asked again, and that is still one search: one
// of the day, one result for the turn.
func TestModelSearch_ABusySearchIsMadeAgain(t *testing.T) {
	m := &apartModel{script: []providers.LLMResponse{askSearch("s1", "a"), {Content: "BTC rose 2%."}}}
	m.search = func(q string) (*providers.LLMResponse, error) {
		if len(m.searches) == 1 {
			return nil, errors.New("antigravity API error (status: 503 UNAVAILABLE): No capacity available")
		}
		return found(q)
	}
	al, _ := ownerLoop(t, m, webOnly)
	if _, err := al.processMessage(context.Background(), dmFrom("424242", "news?")); err != nil {
		t.Fatal(err)
	}
	if res := m.result(t, "s1"); !strings.Contains(res, "BTC rose 2% today.") {
		t.Errorf("result = %s", res)
	}
	if len(m.searches) != 2 || al.modelSearches.used != 1 {
		t.Errorf("%d search calls, %d searches of the day", len(m.searches), al.modelSearches.used)
	}
	results := 0
	for _, msg := range m.lastMsgs {
		if msg.Role == "tool" {
			results++
		}
	}
	if results != 1 {
		t.Errorf("%d tool results", results)
	}
}

// Anything else that goes wrong is not remembered.
func TestModelSearch_ABusyModelIsAskedAgain(t *testing.T) {
	m := &apartModel{search: func(string) (*providers.LLMResponse, error) { return nil, errors.New("status 429: rate limit") }}
	al, _ := ownerLoop(t, m, webOnly)
	if _, _, err := al.SearchNewsLinks(context.Background(), "BTC", "", ""); err == nil {
		t.Fatal("no error")
	}
	if !al.CanSearchNews() {
		t.Error("a busy model lost its search")
	}
}

// A model that answers without having searched, or names no page, has found nothing: its
// words may come from memory and are not passed on as search results.
func TestModelSearch_WordsWithoutASearchAreDropped(t *testing.T) {
	for name, resp := range map[string]*providers.LLMResponse{
		"no search": {Content: "from memory", Citations: []string{"https://a.example.com/1"}},
		"no page":   {Content: "from memory", NativeSearches: []providers.NativeSearch{{Action: "search"}}},
	} {
		m := &apartModel{
			search: func(string) (*providers.LLMResponse, error) { return resp, nil },
			script: []providers.LLMResponse{askSearch("s1", "a")},
		}
		al, _ := ownerLoop(t, m, webOnly)
		if _, err := al.processMessage(context.Background(), dmFrom("424242", "news?")); err != nil {
			t.Fatal(err)
		}
		if res := m.result(t, "s1"); strings.Contains(res, "from memory") {
			t.Errorf("%s: %q", name, res)
		}
	}
}

// Pages that were found and cannot be reached are a failure that is said and logged, for
// chat and for news, and not "no results".
func TestModelSearch_UnresolvedPagesAreAFailure(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) }))
	t.Cleanup(proxy.Close)
	logs := captureLogs(t)
	m := &apartModel{
		search: func(q string) (*providers.LLMResponse, error) {
			r, _ := found(q)
			r.Citations = []string{"http://vertexaisearch.cloud.google.com/grounding-api-redirect/a"}
			return r, nil
		},
		script: []providers.LLMResponse{askSearch("s1", "a")},
	}
	al, _ := ownerLoop(t, m, webOnly, func(c *config.Config) { c.Tools.Web.Proxy = proxy.URL })
	if _, err := al.processMessage(context.Background(), dmFrom("424242", "news?")); err != nil {
		t.Fatal(err)
	}
	if res := m.result(t, "s1"); !strings.Contains(res, "could be resolved") || strings.Contains(res, "No results") {
		t.Errorf("chat was told %q", res)
	}
	if links, _, err := al.SearchNewsLinks(context.Background(), "BTC", "", ""); err == nil {
		t.Errorf("news was given %v and no error", links)
	}
	if line := logLine(logs, "no address of them could be resolved"); !strings.Contains(line, "links=") {
		t.Errorf("log line %q", line)
	}
	if !al.CanSearchNews() {
		t.Error("a page that cannot be reached cost the model its search")
	}
}

// The searches of one turn and of one day are bounded.
func TestModelSearch_Limits(t *testing.T) {
	m := &apartModel{search: found}
	for i := range modelSearchesPerTurn + 2 {
		m.script = append(m.script, askSearch(fmt.Sprint("s", i), fmt.Sprint("q", i)))
	}
	al, _ := ownerLoop(t, m, webOnly)
	if _, err := al.processMessage(context.Background(), dmFrom("424242", "news?")); err != nil {
		t.Fatal(err)
	}
	if len(m.searches) != modelSearchesPerTurn {
		t.Errorf("%d searches in a turn, want %d", len(m.searches), modelSearchesPerTurn)
	}
	s := agentModelSearch{al, al.GetRegistry().GetDefaultAgent()}
	for range modelSearchesPerDay {
		_, _ = s.Search(context.Background(), "q", "")
	}
	if len(m.searches) != modelSearchesPerDay {
		t.Errorf("%d searches in a day, want %d", len(m.searches), modelSearchesPerDay)
	}
}

// What a search costs is the turn's cost: a scheduled job's budget counts it.
func TestModelSearch_IsChargedToTheTurn(t *testing.T) {
	m := &apartModel{search: found}
	al, _ := ownerLoop(t, m, webOnly)
	agg := &usageAgg{}
	if _, err := (agentModelSearch{al, al.GetRegistry().GetDefaultAgent()}).Search(withUsageAgg(context.Background(), agg), "q", "w"); err != nil {
		t.Fatal(err)
	}
	if u := agg.close(); u.PromptTokens != 9000 || u.TotalTokens != 9100 {
		t.Errorf("usage = %+v", u)
	}
	if !strings.Contains(m.searches[0], "Use only pages of the last week.") {
		t.Errorf("the range was not asked for: %s", m.searches[0])
	}
}

// A model that searches inside the turn (a ChatGPT login) is not offered a web_search of
// ours when no engine serves one, as before; after a switch to a model that searches apart
// it is, without a restart.
func TestModelSearch_FollowsTheModelInUse(t *testing.T) {
	inTurn := &citingModel{}
	al, _ := ownerLoop(t, inTurn, webOnly)
	agent := al.GetRegistry().GetDefaultAgent()
	ctx := tools.WithToolOrigin(context.Background(), tools.OriginRemote)
	offered := func() bool { return slices.Contains(defNames(agent.Tools.ToProviderDefsFor(ctx)), tools.NameWebSearch) }
	if offered() {
		t.Error("offered to a model that searches by itself")
	}
	agent.Provider = &apartModel{search: found}
	if !offered() {
		t.Error("not offered after the switch")
	}
	agent.Provider = &searchingProvider{} // no search of its own
	if offered() {
		t.Error("offered although nothing can serve it")
	}
	// The light model may be the one that needs it.
	agent.Provider = inTurn
	agent.LightProvider = &apartModel{search: found}
	agent.LightCandidates = []providers.FallbackCandidate{{Provider: "p", Model: "light-1"}}
	agent.Router = routing.New(routing.RouterConfig{LightModel: "alias", Threshold: 0.5})
	if !offered() {
		t.Error("not offered although the light model searches apart")
	}
}
