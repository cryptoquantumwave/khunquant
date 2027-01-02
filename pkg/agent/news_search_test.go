package agent

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/sim"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
)

// citingModel can search the web by itself: it records the request and answers with links.
type citingModel struct {
	oneShotRecorder
	cannot bool
}

func (m *citingModel) HasNativeSearch() bool { return !m.cannot }

func (m *citingModel) Chat(ctx context.Context, msgs []providers.Message, defs []providers.ToolDefinition, model string, o map[string]any) (*providers.LLMResponse, error) {
	r, err := m.oneShotRecorder.Chat(ctx, msgs, defs, model, o)
	r.Content = "Buy now! https://prose.example.com/x"
	r.Citations = []string{"https://a.example.com/1"}
	r.NativeSearches = []providers.NativeSearch{{Action: "search", Query: "BTC news"}}
	return r, err
}

func newsLoop(t *testing.T, prov providers.LLMProvider, web bool) *AgentLoop {
	al, _ := ownerLoop(t, prov, func(c *config.Config) { c.Tools.Web.Enabled = web })
	return al
}

// The request holds a fixed prompt and the symbol, and nothing about the owner; it has no
// tools; and only the addresses of the API's citation data come back.
func TestSearchNewsLinks_TellsTheSymbolAndReturnsOnlyLinks(t *testing.T) {
	logs := captureLogs(t)
	m := &citingModel{}
	al := newsLoop(t, m, true)
	if err := os.MkdirAll(filepath.Join(al.GetRegistry().GetDefaultAgent().Workspace, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"USER.md", "SOUL.md", "memory/MEMORY.md"} {
		if err := os.WriteFile(filepath.Join(al.GetRegistry().GetDefaultAgent().Workspace, f), []byte("I hold 1.5 BTC on okx-main"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links, usage, err := al.SearchNewsLinks(context.Background(), "BTC", "", "")
	if err != nil || !slices.Equal(links, []string{"https://a.example.com/1"}) || usage.PromptTokens != 7 {
		t.Fatalf("links %v, usage %+v, %v", links, usage, err)
	}
	if len(m.messages) != 2 || m.messages[0].Role != "system" || m.messages[0].Content != newsSearchSystem ||
		m.messages[1].Role != "user" || m.messages[1].Content != "BTC news" {
		t.Errorf("messages = %+v", m.messages)
	}
	if m.tools != nil || len(m.options) != 3 || m.options[sim.OptionNativeSearch] != true || m.options["max_tokens"] != 8192 {
		t.Errorf("tools %v, options %v", m.tools, m.options)
	}
	if line := logLine(logs, "The model searched the web itself"); !strings.Contains(line, "links=") {
		t.Errorf("log line %q", line)
	}

	for _, s := range []string{"", "btc", "BTC 1.5", "BTC\nokx-main", "ABCDEFGHIJKLM"} {
		if _, _, err := al.SearchNewsLinks(context.Background(), s, "", ""); err == nil {
			t.Errorf("%q was searched for", s)
		}
	}
	// A follow-up adds one word of the closed list, and nothing else gets through.
	for _, e := range []string{"sell everything", "Hack", "hack news", "hack\nokx-main"} {
		if _, _, err := al.SearchNewsLinks(context.Background(), "BTC", "", e); err == nil {
			t.Errorf("event type %q was searched for", e)
		}
	}
	if m.calls != 1 {
		t.Errorf("%d calls", m.calls)
	}
	if _, _, err := al.SearchNewsLinks(context.Background(), "BTC", "", "hack"); err != nil || m.messages[1].Content != "BTC hack news" {
		t.Errorf("follow-up: %v, %q", err, m.messages[len(m.messages)-1].Content)
	}
}

// The light model searches when it can, else the primary; with neither, or with web_search
// switched off, there is nothing to ask.
func TestSearchNewsLinks_WhichModel(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		web, primaryCan        bool
		light, lightCan        bool
		wantPrimary, wantLight int
	}{
		{name: "primary", web: true, primaryCan: true, wantPrimary: 1},
		{name: "light", web: true, primaryCan: true, light: true, lightCan: true, wantLight: 1},
		{name: "a light model that cannot", web: true, primaryCan: true, light: true, wantPrimary: 1},
		{name: "neither", web: true, light: true},
		{name: "web_search off", primaryCan: true, light: true, lightCan: true},
	} {
		primary, light := &citingModel{cannot: !tc.primaryCan}, &citingModel{cannot: !tc.lightCan}
		al := newsLoop(t, primary, tc.web)
		if tc.light {
			def := al.GetRegistry().GetDefaultAgent()
			def.LightProvider = light
			def.LightCandidates = []providers.FallbackCandidate{{Provider: "p", Model: "light-1"}}
			def.Router = routing.New(routing.RouterConfig{LightModel: "alias", Threshold: 0.5})
		}
		_, _, err := al.SearchNewsLinks(context.Background(), "BTC", "", "")
		can := tc.wantPrimary+tc.wantLight > 0
		if al.CanSearchNews() != can || (err == nil) != can || primary.calls != tc.wantPrimary || light.calls != tc.wantLight {
			t.Errorf("%s: can %v, err %v, primary %d, light %d", tc.name, al.CanSearchNews(), err, primary.calls, light.calls)
		}
	}
}

// A model's own search is opened in three places: by the rule for turns (tools.SetNativeSearch),
// by the news search above, and by web_search, which every rule for tools has judged by then. Every mention of the option, of its value and of the news
// search is listed here, so another caller needs a deliberate edit of this test and of
// SECURITY.md ("The model's own web search").
func TestNativeSearch_IsOpenedOnlyByTheTurnRuleTheNewsSearchAndWebSearch(t *testing.T) {
	allowed := map[string][]string{
		"OptionNativeSearch": {
			"pkg/agent/model_search.go", // the call behind web_search, where the model serves it
			"pkg/agent/news_search.go",
			"pkg/providers/native_search.go", // declares it, and is what a provider asks
			"pkg/providers/sim/caller.go",    // the lab's name for it, to tell the call apart
			"pkg/tools/native_search.go",
		},
		`"native_search"`: {"pkg/providers/native_search.go", "pkg/providers/sim/caller.go"},
		"SearchNewsLinks": {"cmd/khunquant/internal/gateway/news_wiring.go", "pkg/agent/news_search.go"},
	}
	root, err := os.Getwd()
	for err == nil {
		if _, serr := os.Stat(filepath.Join(root, "go.mod")); serr == nil {
			break
		}
		if filepath.Dir(root) == root {
			t.Fatal("go.mod not found")
		}
		root = filepath.Dir(root)
	}
	found, files := map[string][]string{}, 0
	for _, top := range []string{"pkg", "cmd", "web/backend"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			files++
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			ast.Inspect(f, func(n ast.Node) bool {
				name := ""
				switch x := n.(type) {
				case *ast.Ident:
					name = x.Name
				case *ast.BasicLit:
					name = x.Value
				}
				if _, watched := allowed[name]; watched && !slices.Contains(found[name], rel) {
					found[name] = append(found[name], rel)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Fatalf("read only %d files", files)
	}
	for name, want := range allowed {
		slices.Sort(found[name])
		slices.Sort(want)
		if !slices.Equal(found[name], want) {
			t.Errorf("%s is named in %v, want %v", name, found[name], want)
		}
	}
}

// The word for the kind of asset is one of code's two, and nothing else gets through.
func TestSearchNewsLinks_NamesTheKindOfAsset(t *testing.T) {
	m := &citingModel{}
	al := newsLoop(t, m, true)
	for kind, want := range map[string]string{"crypto": "HYPE crypto news", "stock": "HYPE stock news"} {
		if _, _, err := al.SearchNewsLinks(context.Background(), "HYPE", kind, ""); err != nil || m.messages[1].Content != want {
			t.Errorf("%s: %v, asked %+v", kind, err, m.messages)
		}
	}
	if _, _, err := al.SearchNewsLinks(context.Background(), "HYPE", "crypto", "hack"); err != nil ||
		m.messages[1].Content != "HYPE crypto hack news" {
		t.Errorf("follow-up: %v, asked %+v", err, m.messages)
	}
	calls := m.calls
	for _, kind := range []string{"mixed", "Crypto", "crypto okx-main"} {
		if _, _, err := al.SearchNewsLinks(context.Background(), "HYPE", kind, ""); err == nil {
			t.Errorf("kind %q was searched for", kind)
		}
	}
	if m.calls != calls {
		t.Errorf("%d calls with a refused kind", m.calls-calls)
	}
}
