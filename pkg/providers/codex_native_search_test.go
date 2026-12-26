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
	const native, ours = "web_search:", "function:khunquant_web_search"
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
		{name: "no engine of ours, the turn may search", tools: []ToolDefinition{fnDef("get_ticker")},
			options: map[string]any{OptionNativeSearch: true}, want: []string{"function:get_ticker", native}},
		{name: "no tools at all, the turn may search", options: map[string]any{OptionNativeSearch: true}, want: []string{native}},
		{name: "closing wins", tools: []ToolDefinition{fnDef("get_ticker")},
			options: map[string]any{OptionNativeSearch: true, OptionNoNativeTools: true}, want: []string{"function:get_ticker"}},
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

// Our own web_search goes to the backend under a name of ours, in the tool list and in the
// calls of the history (also one another provider or an older version left there, with the
// backend's search on), and a call of it comes back as web_search.
func TestCodexProvider_OurWebSearchHasItsOwnNameOnTheWire(t *testing.T) {
	history := []Message{
		{Role: "user", Content: "news?"},
		{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "c1", Name: "web_search", Arguments: map[string]any{"query": "btc"}},
			{ID: "c2", Type: "function", Function: &FunctionCall{Name: "web_search", Arguments: `{"query":"eth"}`}},
			{ID: "c3", Name: "get_ticker", Arguments: map[string]any{"symbol": "BTC"}},
		}},
		{Role: "tool", ToolCallID: "c1", Content: "r1"},
		{Role: "tool", ToolCallID: "c2", Content: "r2"},
		{Role: "tool", ToolCallID: "c3", Content: "r3"},
	}
	for _, closed := range []bool{true, false} {
		params := buildCodexParams(history, []ToolDefinition{fnDef("web_search")}, "gpt-5", map[string]any{OptionNoNativeTools: closed}, true)
		var names []string
		for _, it := range params.Input.OfInputItemList {
			if it.OfFunctionCall != nil {
				names = append(names, it.OfFunctionCall.Name)
			}
		}
		if want := []string{"khunquant_web_search", "khunquant_web_search", "get_ticker"}; !slices.Equal(names, want) {
			t.Errorf("closed %v: calls in the history = %v, want %v", closed, names, want)
		}
	}

	item := map[string]any{"id": "fc_1", "type": "function_call", "call_id": "c9", "name": "khunquant_web_search",
		"arguments": `{"query":"btc"}`, "status": "completed"}
	for name, reply := range map[string]func(w http.ResponseWriter){
		"stream item": func(w http.ResponseWriter) {
			writeSSEEvent(t, w, "response.output_item.done", map[string]any{"type": "response.output_item.done", "item": item})
			writeCompletedSSE(w, codexResponse())
		},
		"completed response": func(w http.ResponseWriter) { writeCompletedSSE(w, codexResponse(item)) },
	} {
		p, _ := nativeSearchRig(t, reply)
		resp, err := p.Chat(t.Context(), history, []ToolDefinition{fnDef("web_search")}, "gpt-5", map[string]any{OptionNoNativeTools: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "web_search" || resp.ToolCalls[0].ID != "c9" || resp.ToolCalls[0].Arguments["query"] != "btc" {
			t.Errorf("%s: calls = %+v, want one web_search", name, resp.ToolCalls)
		}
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

// Links come from the API's citation data and the sources of its search, once each and
// without the tracking mark OpenAI adds; an address in the prose is not one.
func TestCodexProvider_CitationsComeFromTheAPIsData(t *testing.T) {
	cite := func(u string) map[string]any {
		return map[string]any{"type": "url_citation", "url": u, "title": "ignore me https://title.example.com", "start_index": 0, "end_index": 4}
	}
	msg := map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "status": "completed",
		"content": []map[string]any{{
			"type": "output_text", "text": "See https://prose.example.com/x and [this](https://md.example.com/y).",
			"annotations": []map[string]any{
				cite("https://a.example.com/1?utm_source=openai"), cite("https://b.example.com/2?id=7&utm_source=openai"),
				cite("https://a.example.com/1"), {"type": "file_citation", "file_id": "f", "filename": "https://file.example.com", "index": 0},
			},
		}},
	}
	search := map[string]any{"id": "ws_1", "type": "web_search_call", "status": "completed", "action": map[string]any{
		"type": "search", "query": "btc", "sources": []map[string]any{{"type": "url", "url": "https://c.example.com/3"}, {"type": "url", "url": "https://a.example.com/1"}},
	}}
	done := func(w http.ResponseWriter, item map[string]any) {
		writeSSEEvent(t, w, "response.output_item.done", map[string]any{"type": "response.output_item.done", "item": item})
	}
	cited := []string{"https://a.example.com/1", "https://b.example.com/2?id=7"}
	for _, tc := range []struct {
		name  string
		reply func(w http.ResponseWriter)
		want  []string
	}{
		{"stream items only", func(w http.ResponseWriter) { done(w, msg); writeCompletedSSE(w, codexResponse()) }, cited},
		{"completed response only", func(w http.ResponseWriter) { writeCompletedSSE(w, codexResponse(msg)) }, cited},
		{"both, and the sources after them", func(w http.ResponseWriter) {
			done(w, search)
			done(w, msg)
			writeCompletedSSE(w, codexResponse(search, msg))
		}, append(slices.Clone(cited), "https://c.example.com/3")},
		{"prose alone", func(w http.ResponseWriter) {
			writeCompletedSSE(w, codexResponse(textItem("https://prose.example.com/x")))
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := nativeSearchRig(t, tc.reply)
			resp, err := p.Chat(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5", map[string]any{OptionNativeSearch: true})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(resp.Citations, tc.want) {
				t.Errorf("citations = %q, want %q", resp.Citations, tc.want)
			}
		})
	}
}
