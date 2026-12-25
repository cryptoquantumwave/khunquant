package providers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
)

// nativeSearchRig is a Codex provider in front of a fake backend that records the tools of
// every request and answers with reply.
func nativeSearchRig(t *testing.T, reply func(w http.ResponseWriter)) (*CodexProvider, *[][]string) {
	t.Helper()
	var sent [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools []struct{ Type, Name string } `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		names := []string{}
		for _, tl := range body.Tools {
			names = append(names, tl.Type+":"+tl.Name)
		}
		sent = append(sent, names)
		reply(w)
	}))
	t.Cleanup(server.Close)
	p := NewCodexProvider("test-token", "acc-123")
	p.client = createOpenAITestClient(server.URL, "test-token", "acc-123")
	return p, &sent
}

func codexResponse(output ...map[string]any) map[string]any {
	return map[string]any{"id": "resp_test", "object": "response", "status": "completed", "output": output}
}

func textItem(text string) map[string]any {
	return map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "status": "completed",
		"content": []map[string]any{{"type": "output_text", "text": text}},
	}
}

func fnDef(name string) ToolDefinition {
	return ToolDefinition{Type: "function", Function: ToolFunctionDefinition{Name: name, Parameters: map[string]any{"type": "object"}}}
}

// The backend's own web search is asked for only in place of our web_search: a request
// whose tools do not hold it, or whose caller closed it, reaches the backend without it.
func TestCodexProvider_NativeSearchFollowsTheOfferedTools(t *testing.T) {
	const native, ours = "web_search:", "function:web_search"
	for _, tc := range []struct {
		name    string
		tools   []ToolDefinition
		options map[string]any
		off     bool
		want    []string
	}{
		{name: "web_search offered: the model searches by itself", tools: []ToolDefinition{fnDef("get_ticker"), fnDef("web_search")},
			want: []string{"function:get_ticker", native}},
		{name: "only respond_proactive offered", tools: []ToolDefinition{fnDef("respond_proactive")}, want: []string{"function:respond_proactive"}},
		{name: "web_fetch alone is not web_search", tools: []ToolDefinition{fnDef("web_fetch")}, want: []string{"function:web_fetch"}},
		{name: "no tools", want: []string{}},
		{name: "offered, closed by the caller: our function instead", tools: []ToolDefinition{fnDef("web_search")},
			options: map[string]any{OptionNoNativeTools: true}, want: []string{ours}},
		{name: "offered, off in the provider: our function instead", tools: []ToolDefinition{fnDef("web_search")}, off: true, want: []string{ours}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, sent := nativeSearchRig(t, func(w http.ResponseWriter) { writeCompletedSSE(w, codexResponse(textItem("ok"))) })
			p.enableWebSearch = !tc.off
			if _, err := p.Chat(t.Context(), []Message{{Role: "user", Content: "hi"}}, tc.tools, "gpt-5", tc.options); err != nil {
				t.Fatal(err)
			}
			if got := (*sent)[0]; !slices.Equal(got, tc.want) {
				t.Errorf("tools sent = %v, want %v", got, tc.want)
			}
		})
	}
}

// Every step of the backend's search is reported once, whether it came as a stream item,
// in the completed response, as a bare progress event, or in more than one of them.
func TestCodexProvider_ReportsNativeSearches(t *testing.T) {
	search := map[string]any{"id": "ws_1", "type": "web_search_call", "status": "completed",
		"action": map[string]any{"type": "search", "query": "btc news", "queries": []string{"btc news", "bitcoin etf"}}}
	open := map[string]any{"id": "ws_2", "type": "web_search_call", "status": "failed",
		"action": map[string]any{"type": "open_page", "url": "https://example.com/a"}}
	find := map[string]any{"id": "ws_3", "type": "web_search_call", "status": "completed",
		"action": map[string]any{"type": "find_in_page", "url": "https://example.com/a", "pattern": "ETF"}}
	done := func(w http.ResponseWriter, item map[string]any) {
		writeSSEEvent(t, w, "response.output_item.done", map[string]any{"type": "response.output_item.done", "item": item})
	}
	all := []NativeSearch{
		{Action: "search", Query: "btc news; bitcoin etf"},
		{Action: "open_page", URL: "https://example.com/a"},
		{Action: "find_in_page", Query: "ETF", URL: "https://example.com/a"},
	}
	for _, tc := range []struct {
		name  string
		reply func(w http.ResponseWriter)
		want  []NativeSearch
	}{
		{"none", func(w http.ResponseWriter) { writeCompletedSSE(w, codexResponse(textItem("ok"))) }, nil},
		{"stream items, completed response without output", func(w http.ResponseWriter) {
			done(w, search)
			done(w, open)
			done(w, find)
			writeCompletedSSE(w, codexResponse())
		}, all},
		{"completed response only", func(w http.ResponseWriter) { writeCompletedSSE(w, codexResponse(search, open, find, textItem("ok"))) }, all},
		{"both", func(w http.ResponseWriter) {
			done(w, search)
			done(w, open)
			writeCompletedSSE(w, codexResponse(search, open, find))
		}, all},
		{"a progress event and nothing else", func(w http.ResponseWriter) {
			writeSSEEvent(t, w, "response.web_search_call.searching",
				map[string]any{"type": "response.web_search_call.searching", "item_id": "ws_1", "output_index": 0})
			writeCompletedSSE(w, codexResponse(textItem("ok")))
		}, []NativeSearch{{}}},
		{"a progress event, then its item", func(w http.ResponseWriter) {
			writeSSEEvent(t, w, "response.web_search_call.in_progress",
				map[string]any{"type": "response.web_search_call.in_progress", "item_id": "ws_1", "output_index": 0})
			done(w, search)
			writeCompletedSSE(w, codexResponse())
		}, all[:1]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := nativeSearchRig(t, tc.reply)
			resp, err := p.Chat(t.Context(), []Message{{Role: "user", Content: "hi"}}, []ToolDefinition{fnDef("web_search")}, "gpt-5", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(resp.NativeSearches, tc.want) {
				t.Errorf("searches = %+v, want %+v", resp.NativeSearches, tc.want)
			}
		})
	}
}
