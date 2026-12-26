package providers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	anthropicprovider "github.com/cryptoquantumwave/khunquant/pkg/providers/anthropic"
	anthropicmessages "github.com/cryptoquantumwave/khunquant/pkg/providers/anthropic_messages"
)

// scriptedBackend answers request n with replies[n] and keeps every request body.
type scriptedBackend struct {
	*httptest.Server
	replies []string // the body; a leading "400 " is a status
	bodies  []map[string]any
}

func newScriptedBackend(t *testing.T, contentType string, replies ...string) *scriptedBackend {
	t.Helper()
	b := &scriptedBackend{replies: replies}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body: %v", err)
		}
		n := len(b.bodies)
		b.bodies = append(b.bodies, body)
		if n >= len(b.replies) {
			t.Errorf("request %d was not expected", n+1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		reply, status := b.replies[n], http.StatusOK
		for _, s := range []int{400, 429, 500, 503} {
			if rest, ok := strings.CutPrefix(reply, fmt.Sprint(s, " ")); ok {
				reply, status = rest, s
			}
		}
		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
		} else {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(b.Close)
	return b
}

// dig walks maps by key and lists by index.
func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func asJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func searchOptions() map[string]any {
	return map[string]any{"max_tokens": 600, "temperature": 0.0, OptionNativeSearch: true}
}

var searchPrompt = []Message{{Role: "system", Content: "Search."}, {Role: "user", Content: "BTC news"}}

// --- Antigravity ---

func antigravityAt(url string) *AntigravityProvider {
	return &AntigravityProvider{
		tokenSource: func() (string, string, error) { return "token", "project", nil },
		httpClient:  &http.Client{Timeout: 10 * time.Second},
		baseURL:     url,
	}
}

func sse(chunks ...string) string {
	var b strings.Builder
	for _, c := range chunks {
		b.WriteString(`data: {"response":` + c + "}\r\n\r\n")
	}
	return b.String()
}

const redirect = "https://vertexaisearch.cloud.google.com/grounding-api-redirect/"

// The shape of a grounded answer in Google's docs (generateContent, "Grounding with Google
// Search"), split into stream events.
func groundedAnswer(widget string) string {
	return sse(
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Spain won Euro 2024, "}]}}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"defeating England 2-1 in the final."}]},"finishReason":"STOP",
		"groundingMetadata":{"webSearchQueries":["UEFA Euro 2024 winner","who won euro 2024"],
		"searchEntryPoint":{"renderedContent":"`+widget+`"},
		"groundingChunks":[{"web":{"uri":"`+redirect+`AAA","title":"aljazeera.com"}},{"web":{"uri":"`+redirect+`BBB","title":"uefa.com"}}],
		"groundingSupports":[{"segment":{"startIndex":0,"endIndex":35},"groundingChunkIndices":[1]}]}}],
		"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20,"totalTokenCount":30}}`)
}

func oneLine(s string) string {
	return strings.NewReplacer("\n", "", "\t", "", "\r\n\r\n", "\r\n\r\n").Replace(strings.ReplaceAll(s, "\r\n\r\n", "\x00"))
}

func grounded(widget string) string {
	return strings.ReplaceAll(oneLine(groundedAnswer(widget)), "\x00", "\r\n\r\n")
}

func TestAntigravity_ASearchCallIsGooglesSearchAlone(t *testing.T) {
	b := newScriptedBackend(t, "text/event-stream", grounded("<div>widget</div>"))
	p := antigravityAt(b.URL)
	if !HasNativeSearch(p) {
		t.Fatal("the provider says it cannot search")
	}
	resp, err := p.Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
	if err != nil {
		t.Fatal(err)
	}
	if got := asJSON(dig(b.bodies[0], "request", "tools")); got != `[{"googleSearch":{}}]` {
		t.Errorf("tools = %s", got)
	}
	if got := dig(b.bodies[0], "request", "generationConfig", "maxOutputTokens"); got != 4096.0 {
		t.Errorf("maxOutputTokens = %v: thoughts would use up a small cap", got)
	}
	if want := []string{redirect + "BBB", redirect + "AAA"}; !slices.Equal(resp.Citations, want) {
		t.Errorf("citations = %v, want the cited page first: %v", resp.Citations, want)
	}
	if want := []NativeSearch{{Action: "search", Query: "UEFA Euro 2024 winner"}, {Action: "search", Query: "who won euro 2024"}}; !slices.Equal(resp.NativeSearches, want) {
		t.Errorf("searches = %+v", resp.NativeSearches)
	}
	if resp.Content != "Spain won Euro 2024, defeating England 2-1 in the final." || resp.Usage.TotalTokens != 30 {
		t.Errorf("answer = %q, usage %+v", resp.Content, resp.Usage)
	}
}

// One stream event with the widget can be longer than 64 KB, where a bufio.Scanner stops.
func TestAntigravity_ALongEventIsReadWhole(t *testing.T) {
	b := newScriptedBackend(t, "text/event-stream", grounded(strings.Repeat("w", 200<<10)))
	resp, err := antigravityAt(b.URL).Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
	if err != nil || len(resp.Citations) != 2 || resp.Usage == nil {
		t.Fatalf("resp %+v, %v", resp, err)
	}
}

// A turn has tools or a cache key. Google's search is never put into one: with functions
// the backend refuses it, and a refusal would cost the turn its answer.
func TestAntigravity_ATurnIsSentOurToolsOnly(t *testing.T) {
	answer := sse(`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	for name, tc := range map[string]struct {
		tools   []ToolDefinition
		options map[string]any
		want    string
	}{
		"web_search among the tools":   {[]ToolDefinition{fnDef("web_search")}, map[string]any{OptionNativeSearch: true}, "web_search"},
		"other tools":                  {[]ToolDefinition{fnDef("get_ticker")}, map[string]any{OptionNativeSearch: true}, "get_ticker"},
		"a turn without tools":         {nil, map[string]any{OptionNativeSearch: true, "prompt_cache_key": "main"}, ""},
		"a completion":                 {nil, map[string]any{}, ""},
		"a search closed by the caller": {nil, map[string]any{OptionNativeSearch: true, OptionNoNativeTools: true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := newScriptedBackend(t, "text/event-stream", answer)
			resp, err := antigravityAt(b.URL).Chat(t.Context(), searchPrompt, tc.tools, "gemini-4-hydrogen-medium", tc.options)
			if err != nil || len(resp.NativeSearches)+len(resp.Citations) != 0 {
				t.Fatalf("%+v, %v", resp, err)
			}
			sent := asJSON(dig(b.bodies[0], "request", "tools"))
			if strings.Contains(sent, "googleSearch") || !strings.Contains(sent, tc.want) || (tc.want == "" && sent != "null") {
				t.Errorf("tools = %s", sent)
			}
			if got := dig(b.bodies[0], "requestType"); got != "agent" {
				t.Errorf("requestType = %v", got)
			}
		})
	}
}

// Antigravity serves Claude models too. Google's search belongs to Gemini, so the search
// runs on the login's Gemini model.
func TestAntigravity_AClaudeModelSearchesWithGemini(t *testing.T) {
	for model, want := range map[string]string{
		"claude-opus-4-6-thinking":             antigravityDefaultModel,
		"antigravity/claude-opus-4-6-thinking": antigravityDefaultModel,
		"gemini-4-hydrogen-high":               "gemini-4-hydrogen-high",
	} {
		b := newScriptedBackend(t, "text/event-stream", grounded("w"))
		if _, err := antigravityAt(b.URL).Chat(t.Context(), searchPrompt, nil, model, searchOptions()); err != nil {
			t.Fatal(err)
		}
		if got := dig(b.bodies[0], "model"); got != want {
			t.Errorf("%s searched with %v, want %s", model, got, want)
		}
	}
}

func TestAntigravity_NothingFound(t *testing.T) {
	b := newScriptedBackend(t, "text/event-stream",
		sse(`{"candidates":[{"content":{"parts":[{"text":"NONE"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["x news"]}}]}`),
		sse(`{"candidates":[{"content":{"parts":[]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["x news"]}}]}`),
		sse(`{"candidates":[{"content":{"parts":[{"text":"from memory"}]},"finishReason":"STOP"}]}`))
	p := antigravityAt(b.URL)
	for i, searches := range []int{1, 1, 0} {
		resp, err := p.Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
		if err != nil || len(resp.Citations) != 0 || len(resp.NativeSearches) != searches {
			t.Errorf("answer %d: %+v, %v; want %d searches", i, resp, err, searches)
		}
	}
}

// --- Claude ---

// The answer of the API's docs ("Web search tool", Response).
const claudeSearchAnswer = `{"id":"msg_a930390d3a","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[
{"type":"text","text":"I'll search for when Claude Shannon was born."},
{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{"query":"claude shannon birth date"}},
{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01","content":[
{"type":"web_search_result","url":"https://other.example/shannon","title":"Other","encrypted_content":"Eq0","page_age":null},
{"type":"web_search_result","url":"https://en.wikipedia.org/wiki/Claude_Shannon","title":"Claude Shannon - Wikipedia","encrypted_content":"EqgfCioIARgBIiQ3","page_age":"April 30, 2025"}]},
{"type":"text","text":" Claude Shannon was born on April 30, 1916","citations":[
{"type":"web_search_result_location","url":"https://en.wikipedia.org/wiki/Claude_Shannon","title":"Claude Shannon - Wikipedia","encrypted_index":"Eo8B","cited_text":"Claude Elwood Shannon"}]}],
"usage":{"input_tokens":6039,"output_tokens":931,"server_tool_use":{"web_search_requests":1}},"stop_reason":"end_turn"}`

const claudePaused = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[
{"type":"server_tool_use","id":"srvtoolu_00","name":"web_search","input":{"query":"first"}},
{"type":"web_search_tool_result","tool_use_id":"srvtoolu_00","content":[
{"type":"web_search_result","url":"https://first.example/a","title":"A","encrypted_content":"KEEP-ME","page_age":null}]},
{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{"query":"second"}}],
"usage":{"input_tokens":100,"output_tokens":10},"stop_reason":"pause_turn"}`

func claudeSearchFails(code string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[
{"type":"server_tool_use","id":"srvtoolu_01","name":"web_search","input":{"query":"q"}},
{"type":"web_search_tool_result","tool_use_id":"srvtoolu_01","content":{"type":"web_search_tool_result_error","error_code":"` + code + `"}},
{"type":"text","text":"From memory: 42"}],"usage":{"input_tokens":1,"output_tokens":1},"stop_reason":"end_turn"}`
}

// claudeSearchers are the two adapters of the Messages API, each with its search open.
func claudeSearchers(url string) map[string]LLMProvider {
	sdk := newClaudeProviderWithDelegate(anthropicprovider.NewProviderWithClient(createAnthropicTestClient(url, "t")))
	sdk.search = true
	return map[string]LLMProvider{"SDK": sdk, "plain": anthropicMessagesSearcher{anthropicmessages.NewProvider("k", url)}}
}

func eachClaude(t *testing.T, replies []string, check func(t *testing.T, p LLMProvider, b *scriptedBackend)) {
	for _, name := range []string{"SDK", "plain"} {
		t.Run(name, func(t *testing.T) {
			b := newScriptedBackend(t, "application/json", replies...)
			check(t, claudeSearchers(b.URL)[name], b)
		})
	}
}

func TestClaude_ASearchCallIsTheSearchToolAlone(t *testing.T) {
	eachClaude(t, []string{claudeSearchAnswer}, func(t *testing.T, p LLMProvider, b *scriptedBackend) {
		resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions())
		if err != nil {
			t.Fatal(err)
		}
		req := b.bodies[0]
		if tools := req["tools"].([]any); len(tools) != 1 || dig(tools, 0, "type") != "web_search_20250305" ||
			dig(tools, 0, "name") != "web_search" || dig(tools, 0, "max_uses") != 3.0 {
			t.Errorf("tools = %s", asJSON(tools))
		}
		if _, sent := req["temperature"]; sent || req["max_tokens"] != 4096.0 {
			t.Errorf("temperature %v, max_tokens %v", req["temperature"], req["max_tokens"])
		}
		if want := []string{"https://en.wikipedia.org/wiki/Claude_Shannon", "https://other.example/shannon"}; !slices.Equal(resp.Citations, want) {
			t.Errorf("citations = %v, want %v", resp.Citations, want)
		}
		if !slices.Equal(resp.NativeSearches, []NativeSearch{{Action: "search", Query: "claude shannon birth date"}}) {
			t.Errorf("searches = %+v", resp.NativeSearches)
		}
		if !strings.HasSuffix(resp.Content, "born on April 30, 1916") || resp.Usage.PromptTokens != 6039 || len(resp.ToolCalls) != 0 {
			t.Errorf("answer %q, usage %+v, calls %v", resp.Content, resp.Usage, resp.ToolCalls)
		}
	})
}

// A paused search goes on: the answer so far goes back unchanged, its encrypted results
// included, with the same tools; and what both parts found and cost is counted.
func TestClaude_APausedSearchIsContinued(t *testing.T) {
	eachClaude(t, []string{claudePaused, claudeSearchAnswer}, func(t *testing.T, p LLMProvider, b *scriptedBackend) {
		resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions())
		if err != nil {
			t.Fatal(err)
		}
		if len(b.bodies) != 2 {
			t.Fatalf("%d requests", len(b.bodies))
		}
		if asJSON(b.bodies[0]["tools"]) != asJSON(b.bodies[1]["tools"]) {
			t.Error("the continuation has other tools")
		}
		back := dig(b.bodies[1], "messages", 1)
		if dig(back, "role") != "assistant" || dig(back, "content", 1, "content", 0, "encrypted_content") != "KEEP-ME" ||
			dig(back, "content", 2, "id") != "srvtoolu_01" || dig(back, "content", 2, "input", "query") != "second" {
			t.Errorf("sent back: %s", asJSON(back))
		}
		if resp.Usage.PromptTokens != 6139 || resp.Usage.TotalTokens != 6139+941 || len(resp.NativeSearches) != 3 ||
			!slices.Contains(resp.Citations, "https://first.example/a") {
			t.Errorf("usage %+v, searches %+v, citations %v", resp.Usage, resp.NativeSearches, resp.Citations)
		}
	})
}

func TestClaude_APausedSearchIsNotContinuedForEver(t *testing.T) {
	eachClaude(t, []string{claudePaused, claudePaused, claudePaused, claudePaused}, func(t *testing.T, p LLMProvider, b *scriptedBackend) {
		resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions())
		if err != nil || len(b.bodies) != 4 || resp.FinishReason != "length" {
			t.Errorf("%d requests, %+v, %v", len(b.bodies), resp, err)
		}
	})
}

// The API answers 200 to a failed search, and the model then answers from memory. That is
// an error here. A search that found nothing is none.
func TestClaude_AFailedSearchIsNoAnswer(t *testing.T) {
	empty := strings.Replace(claudeSearchFails("x"), `{"type":"web_search_tool_result_error","error_code":"x"}`, `[]`, 1)
	eachClaude(t, []string{claudeSearchFails("too_many_requests"), empty}, func(t *testing.T, p LLMProvider, _ *scriptedBackend) {
		if resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions()); err == nil || !strings.Contains(err.Error(), "too_many_requests") {
			t.Errorf("%+v, %v", resp, err)
		}
		resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions())
		if err != nil || len(resp.Citations) != 0 || len(resp.NativeSearches) != 1 {
			t.Errorf("nothing found: %+v, %v", resp, err)
		}
	})
}

// A turn never holds the server tool, whatever its options say.
func TestClaude_ATurnIsSentOurToolsOnly(t *testing.T) {
	plain := `{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1},"stop_reason":"end_turn"}`
	eachClaude(t, []string{plain, plain}, func(t *testing.T, p LLMProvider, b *scriptedBackend) {
		for _, o := range []map[string]any{
			{"max_tokens": 10, OptionNativeSearch: true, "prompt_cache_key": "main"},
			{"max_tokens": 10, OptionNativeSearch: true, OptionNoNativeTools: true},
		} {
			tools := []ToolDefinition{fnDef("web_search")}
			if o[OptionNoNativeTools] == true {
				tools = nil
			}
			if _, err := p.Chat(t.Context(), searchPrompt, tools, "claude-sonnet-5-5", o); err != nil {
				t.Fatal(err)
			}
			if sent := asJSON(b.bodies[len(b.bodies)-1]["tools"]); strings.Contains(sent, "web_search_2025") {
				t.Errorf("tools = %s", sent)
			}
		}
	})
}

// With a login the answer is streamed; the blocks arrive in the shapes of the docs
// ("Streaming"): the query in deltas, the results whole, the citations as deltas.
func TestClaude_ALoginsSearchIsStreamed(t *testing.T) {
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":null,"usage":{"input_tokens":5,"output_tokens":0}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{}}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"BTC"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":" news\"}"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[{"type":"web_search_result","title":"T","url":"https://a.example/1","encrypted_content":"E1","page_age":null}]}}`,
		`{"type":"content_block_stop","index":1}`,
	}
	paused := append(slices.Clone(events), `{"type":"message_delta","delta":{"stop_reason":"pause_turn"},"usage":{"output_tokens":7}}`, `{"type":"message_stop"}`)
	done := []string{
		events[0],
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"","citations":[]}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"BTC rose"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"citations_delta","citation":{"type":"web_search_result_location","url":"https://b.example/2","title":"T","encrypted_index":"I","cited_text":"c"}}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`, `{"type":"message_stop"}`,
	}
	stream := func(evs []string) string {
		var b strings.Builder
		for _, e := range evs {
			var typ struct{ Type string }
			_ = json.Unmarshal([]byte(e), &typ)
			b.WriteString("event: " + typ.Type + "\ndata: " + e + "\n\n")
		}
		return b.String()
	}
	b := newScriptedBackend(t, "text/event-stream", stream(paused), stream(done))
	p := NewClaudeProviderWithTokenSourceAndBaseURL("t", func() (string, error) { return "t", nil }, b.URL)
	p.search = true
	resp, err := p.Chat(t.Context(), searchPrompt, nil, "claude-sonnet-5-5", searchOptions())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resp.Citations, []string{"https://b.example/2", "https://a.example/1"}) || resp.Content != "BTC rose" ||
		!slices.Equal(resp.NativeSearches, []NativeSearch{{Action: "search", Query: "BTC news"}}) {
		t.Errorf("%+v", resp)
	}
	back := dig(b.bodies[1], "messages", 1, "content")
	if dig(back, 0, "input", "query") != "BTC news" || dig(back, 1, "content", 0, "encrypted_content") != "E1" {
		t.Errorf("sent back: %s", asJSON(back))
	}
}

// --- A backend that refuses the tool ---

func TestSearchCall_ARefusedToolIsSaidSo(t *testing.T) {
	google := func(msg string) string {
		return `400 {"error":{"code":400,"message":"` + msg + `","status":"INVALID_ARGUMENT"}}`
	}
	claude := func(msg string) string {
		return `400 {"type":"error","error":{"type":"invalid_request_error","message":"` + msg + `"}}`
	}
	for _, tc := range []struct {
		name    string
		reply   string
		refused bool
	}{
		{"google, the tool", google("Tool use with google_search is unsupported"), true},
		{"google, nothing said", google("Request contains an invalid argument."), true},
		{"google, a bad login", google("API key expired. Please renew the API key."), false},
		{"google, busy", `429 {"error":{"code":429,"message":"Resource has been exhausted","status":"RESOURCE_EXHAUSTED"}}`, false},
		{"google, down", `500 {"error":{"code":500,"message":"Internal","status":"INTERNAL"}}`, false},
		{"claude, off for the organization", claude("Web search is not enabled for this organization."), true},
		{"claude, no such tool", claude("tools.0: Input tag 'web_search_20250305' found using 'type' does not match any of the expected tags"), true},
		{"claude, no money", claude("Your credit balance is too low to access the Anthropic API."), false},
		{"claude, busy", `429 {"type":"error","error":{"type":"rate_limit_error","message":"Number of requests exceeded"}}`, false},
		{"google, busy said as a bad request", google("The model is overloaded."), false},
		{"google, no room for the search", google("No capacity available for web_search."), false},
		{"claude, busy said as a bad request", claude("Overloaded"), false},
		{"google, the tool down for now", google("web_search is temporarily unavailable."), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := func(p LLMProvider) {
				_, err := p.Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
				if err == nil || isRefused(err) != tc.refused {
					t.Errorf("%T: %v; refused = %v, want %v", p, err, isRefused(err), tc.refused)
				}
			}
			if strings.HasPrefix(tc.name, "google") {
				b := newScriptedBackend(t, "", tc.reply, tc.reply)
				ask(antigravityAt(b.URL))
				if want := map[bool]int{true: 2, false: 1}[tc.refused]; len(b.bodies) != want {
					t.Errorf("%d requests, want %d (each request type once)", len(b.bodies), want)
				}
				return
			}
			b := newScriptedBackend(t, "", tc.reply, tc.reply)
			for _, p := range claudeSearchers(b.URL) {
				ask(p)
			}
		})
	}
}

// Of the two request types only one may be taken.
func TestAntigravity_TheOtherRequestTypeIsTried(t *testing.T) {
	b := newScriptedBackend(t, "text/event-stream", `400 {"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`, grounded("w"))
	resp, err := antigravityAt(b.URL).Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
	if err != nil || len(resp.Citations) != 2 {
		t.Fatalf("%+v, %v", resp, err)
	}
	if a, z := dig(b.bodies[0], "requestType"), dig(b.bodies[1], "requestType"); a != "web_search" || z != "agent" {
		t.Errorf("request types %v, %v", a, z)
	}
}

// Under providers.Retry, as the agent makes a search: a refused tool is asked once per
// request type, and a momentary failure of the first type is no refusal, so the second
// type is not tried for it.
func TestSearchCall_WhatIsMadeAgain(t *testing.T) {
	search := func(p LLMProvider) error {
		_, err := Retry(t.Context(), "test", func() (*LLMResponse, error) {
			return p.Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", searchOptions())
		})
		return err
	}
	types := func(b *scriptedBackend) (got []any) {
		for _, body := range b.bodies {
			got = append(got, body["requestType"])
		}
		return got
	}

	const refusal = `400 {"error":{"code":400,"message":"Tool use with google_search is unsupported","status":"INVALID_ARGUMENT"}}`
	b := newScriptedBackend(t, "", refusal, refusal)
	if err := search(antigravityAt(b.URL)); !isRefused(err) || !slices.Equal(types(b), []any{"web_search", "agent"}) {
		t.Errorf("refusal: %v, request types %v", err, types(b))
	}
	for name := range claudeSearchers("") {
		b = newScriptedBackend(t, "", refusal)
		if err := search(claudeSearchers(b.URL)[name]); !isRefused(err) || len(b.bodies) != 1 {
			t.Errorf("%s refusal: %v, %d requests", name, err, len(b.bodies))
		}
	}

	b = newScriptedBackend(t, "text/event-stream",
		`503 {"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE"}}`, grounded("w"))
	if err := search(antigravityAt(b.URL)); err != nil || !slices.Equal(types(b), []any{"web_search", "web_search"}) {
		t.Errorf("busy once: %v, request types %v", err, types(b))
	}
}
