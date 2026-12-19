package openai_compat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func chatWithContent(t *testing.T, content string, tools []ToolDefinition) *LLMResponse {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message":       map[string]any{"role": "assistant", "content": content},
				"finish_reason": "stop",
			}},
		})
	}))
	defer server.Close()
	out, err := NewProvider("", server.URL, "").Chat(
		t.Context(), []Message{{Role: "user", Content: "hi"}}, tools, "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func toolDefs(names ...string) []ToolDefinition {
	var out []ToolDefinition
	for _, n := range names {
		out = append(out, ToolDefinition{Type: "function", Function: ToolFunctionDefinition{Name: n}})
	}
	return out
}

// The reply the local MLX gemma server returned as plain content on 2026-12-03.
func TestProviderChat_RecoversGemmaToolCallWrittenAsText(t *testing.T) {
	const reply = "<|tool_call>call:get_total_value(exchange: own_default)<tool_call|>"
	for name, content := range map[string]string{
		"parenthesis form": reply,
		"brace form":       `<|tool_call>call:get_total_value{exchange:<|"|>own_default<|"|>}<tool_call|>`,
	} {
		t.Run(name, func(t *testing.T) {
			out := chatWithContent(t, content, toolDefs("get_profile", "get_total_value"))
			if len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "get_total_value" ||
				out.ToolCalls[0].Arguments["exchange"] != "own_default" {
				t.Fatalf("tool calls = %+v", out.ToolCalls)
			}
			if out.Content != "" || out.FinishReason != "tool_calls" {
				t.Fatalf("content=%q finish=%q", out.Content, out.FinishReason)
			}
		})
	}
}

// A tool that was not offered is never recovered, and the markup is not turned
// into anything: it stays in Content for the caller to refuse.
func TestProviderChat_DoesNotRecoverAToolThatWasNotOffered(t *testing.T) {
	const reply = "<|tool_call>call:get_total_value(exchange: own_default)<tool_call|>"
	for name, tools := range map[string][]ToolDefinition{
		"other tools": toolDefs("get_profile"),
		"no tools":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			out := chatWithContent(t, reply, tools)
			if len(out.ToolCalls) != 0 || out.Content != reply {
				t.Fatalf("calls=%+v content=%q", out.ToolCalls, out.Content)
			}
		})
	}
}

func TestProviderChat_LeavesPlainTextAlone(t *testing.T) {
	out := chatWithContent(t, "BTC is down 8% today.", toolDefs("get_total_value"))
	if len(out.ToolCalls) != 0 || out.Content != "BTC is down 8% today." || out.FinishReason != "stop" {
		t.Fatalf("resp = %+v", out)
	}
}
