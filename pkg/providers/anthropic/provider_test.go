package anthropicprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicoption "github.com/anthropics/anthropic-sdk-go/option"
)

func TestBuildParams_BasicMessage(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "Hello"},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{
		"max_tokens": 1024,
	})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}
	if params.Model != "claude-sonnet-4-6" {
		t.Errorf("Model = %q, want %q", params.Model, "claude-sonnet-4-6")
	}
	if params.MaxTokens != 1024 {
		t.Errorf("MaxTokens = %d, want 1024", params.MaxTokens)
	}
	if len(params.Messages) != 1 {
		t.Fatalf("len(Messages) = %d, want 1", len(params.Messages))
	}
}

// Newer Claude models answer 400 to a request that sets temperature.
func TestBuildParams_TemperatureOnlyWhereItIsTaken(t *testing.T) {
	for model, want := range map[string]bool{"claude-sonnet-4.6": true, "claude-sonnet-5.5": false, "claude-opus-4-7": false} {
		params, err := buildParams([]Message{{Role: "user", Content: "hi"}}, nil, model, map[string]any{"temperature": 0.0})
		if err != nil {
			t.Fatal(err)
		}
		if got := params.Temperature.Valid(); got != want {
			t.Errorf("%s: temperature sent = %v, want %v", model, got, want)
		}
	}
}

func TestBuildParams_SystemMessage(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "You are helpful"},
		{Role: "user", Content: "Hi"},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}
	if len(params.System) != 1 {
		t.Fatalf("len(System) = %d, want 1", len(params.System))
	}
	if params.System[0].Text != "You are helpful" {
		t.Errorf("System[0].Text = %q, want %q", params.System[0].Text, "You are helpful")
	}
	if len(params.Messages) != 1 {
		t.Fatalf("len(Messages) = %d, want 1", len(params.Messages))
	}
}

func TestBuildParams_ToolCallMessage(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "What's the weather?"},
		{
			Role:    "assistant",
			Content: "",
			ToolCalls: []ToolCall{
				{
					ID:        "call_1",
					Name:      "get_weather",
					Arguments: map[string]any{"city": "SF"},
				},
			},
		},
		{Role: "tool", Content: `{"temp": 72}`, ToolCallID: "call_1"},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}
	if len(params.Messages) != 3 {
		t.Fatalf("len(Messages) = %d, want 3", len(params.Messages))
	}
}

func TestBuildParams_WithTools(t *testing.T) {
	tools := []ToolDefinition{
		{
			Type: "function",
			Function: ToolFunctionDefinition{
				Name:        "get_weather",
				Description: "Get weather for a city",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"city": map[string]any{"type": "string"},
					},
					"required": []any{"city"},
				},
			},
		},
	}
	params, err := buildParams([]Message{{Role: "user", Content: "Hi"}}, tools, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}
	if len(params.Tools) != 1 {
		t.Fatalf("len(Tools) = %d, want 1", len(params.Tools))
	}
}

func TestParseResponse_TextOnly(t *testing.T) {
	resp := &anthropic.Message{
		Content: []anthropic.ContentBlockUnion{},
		Usage: anthropic.Usage{
			InputTokens:  10,
			OutputTokens: 20,
		},
	}
	result := parseResponse(resp)
	if result.Usage.PromptTokens != 10 {
		t.Errorf("PromptTokens = %d, want 10", result.Usage.PromptTokens)
	}
	if result.Usage.CompletionTokens != 20 {
		t.Errorf("CompletionTokens = %d, want 20", result.Usage.CompletionTokens)
	}
	if result.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", result.FinishReason, "stop")
	}
}

func TestParseResponse_StopReasons(t *testing.T) {
	tests := []struct {
		stopReason anthropic.StopReason
		want       string
	}{
		{anthropic.StopReasonEndTurn, "stop"},
		{anthropic.StopReasonMaxTokens, "length"},
		{anthropic.StopReasonToolUse, "tool_calls"},
	}
	for _, tt := range tests {
		resp := &anthropic.Message{
			StopReason: tt.stopReason,
		}
		result := parseResponse(resp)
		if result.FinishReason != tt.want {
			t.Errorf("StopReason %q: FinishReason = %q, want %q", tt.stopReason, result.FinishReason, tt.want)
		}
	}
}

func TestProvider_ChatRoundTrip(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		var reqBody map[string]any
		json.NewDecoder(r.Body).Decode(&reqBody)

		resp := map[string]any{
			"id":          "msg_test",
			"type":        "message",
			"role":        "assistant",
			"model":       reqBody["model"],
			"stop_reason": "end_turn",
			"content": []map[string]any{
				{"type": "text", "text": "Hello! How can I help you?"},
			},
			"usage": map[string]any{
				"input_tokens":  15,
				"output_tokens": 8,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	provider := NewProviderWithClient(createAnthropicTestClient(server.URL, "test-token"))
	messages := []Message{{Role: "user", Content: "Hello"}}
	resp, err := provider.Chat(t.Context(), messages, nil, "claude-sonnet-4.6", map[string]any{"max_tokens": 1024})
	if err != nil {
		t.Fatalf("Chat() error: %v", err)
	}
	if resp.Content != "Hello! How can I help you?" {
		t.Errorf("Content = %q, want %q", resp.Content, "Hello! How can I help you?")
	}
	if resp.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", resp.FinishReason, "stop")
	}
	if resp.Usage.PromptTokens != 15 {
		t.Errorf("PromptTokens = %d, want 15", resp.Usage.PromptTokens)
	}
}

func TestProvider_GetDefaultModel(t *testing.T) {
	p := NewProvider("test-token")
	if got := p.GetDefaultModel(); got != "claude-sonnet-4.6" {
		t.Errorf("GetDefaultModel() = %q, want %q", got, "claude-sonnet-4.6")
	}
}

func TestProvider_NewProviderWithBaseURL_NormalizesV1Suffix(t *testing.T) {
	p := NewProviderWithBaseURL("token", "https://api.anthropic.com/v1/")
	if got := p.BaseURL(); got != "https://api.anthropic.com" {
		t.Fatalf("BaseURL() = %q, want %q", got, "https://api.anthropic.com")
	}
}

func TestProvider_ChatUsesTokenSource(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		atomic.AddInt32(&requests, 1)

		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		var reqBody map[string]any
		json.NewDecoder(r.Body).Decode(&reqBody)

		resp := map[string]any{
			"id":          "msg_test",
			"type":        "message",
			"role":        "assistant",
			"model":       reqBody["model"],
			"stop_reason": "end_turn",
			"content": []map[string]any{
				{"type": "text", "text": "ok"},
			},
			"usage": map[string]any{
				"input_tokens":  1,
				"output_tokens": 1,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	p := NewProviderWithTokenSourceAndBaseURL("stale-token", func() (string, error) {
		return "refreshed-token", nil
	}, server.URL)

	_, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{},
	)
	if err != nil {
		t.Fatalf("Chat() error: %v", err)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestProvider_ChatStreamingRoundTrip(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer refreshed-token")
		}
		if got := r.Header.Get("Anthropic-Beta"); got != anthropicBetaHeader {
			t.Errorf("Anthropic-Beta = %q, want %q", got, anthropicBetaHeader)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stream\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-6\",\"stop_reason\":null,\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\" world\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, e := range events {
			w.Write([]byte(e))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	p := NewProviderWithTokenSourceAndBaseURL("stale-token", func() (string, error) {
		return "refreshed-token", nil
	}, server.URL)

	resp, err := p.Chat(
		t.Context(),
		[]Message{{Role: "user", Content: "Hello"}},
		nil,
		"claude-sonnet-4.6",
		map[string]any{},
	)
	if err != nil {
		t.Fatalf("Chat() error: %v", err)
	}
	if resp.Content != "Hello world" {
		t.Errorf("Content = %q, want %q", resp.Content, "Hello world")
	}
	if resp.FinishReason != "stop" {
		t.Errorf("FinishReason = %q, want %q", resp.FinishReason, "stop")
	}
	if resp.Usage.CompletionTokens != 5 {
		t.Errorf("CompletionTokens = %d, want 5", resp.Usage.CompletionTokens)
	}
}

func TestBuildParams_ToolCallMessage_FreshNameDoesNotRegress(t *testing.T) {
	messages := []Message{
		{Role: "user", Content: "Call the tool"},
		{
			Role:    "assistant",
			Content: "",
			ToolCalls: []ToolCall{
				{
					ID:        "call_1",
					Name:      "get_weather",
					Arguments: map[string]any{"city": "SF"},
				},
			},
		},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}

	if len(params.Messages) != 2 {
		t.Fatalf("len(Messages) = %d, want 2", len(params.Messages))
	}

	// Marshal to JSON to inspect the content blocks reliably
	msgJSON, err := json.Marshal(params.Messages[1])
	if err != nil {
		t.Fatalf("failed to marshal message: %v", err)
	}

	msgStr := string(msgJSON)
	if !strings.Contains(msgStr, "get_weather") {
		t.Errorf("tool_use block with name 'get_weather' not found in message: %s", msgStr)
	}
	if !strings.Contains(msgStr, "tool_use") {
		t.Errorf("tool_use type not found in message: %s", msgStr)
	}
	if !strings.Contains(msgStr, "call_1") {
		t.Errorf("tool call ID not found in message: %s", msgStr)
	}
}

func TestBuildParams_ToolCallMessage_RoundTripRecovery(t *testing.T) {
	// This test simulates a persisted tool call where Name and Arguments
	// were not serialized (json:"-"), but Function contains the data.
	messages := []Message{
		{Role: "user", Content: "Call the tool"},
		{
			Role:    "assistant",
			Content: "",
			ToolCalls: []ToolCall{
				{
					ID:        "call_1",
					Name:      "",
					Arguments: nil,
					Function: &FunctionCall{
						Name:      "get_weather",
						Arguments: `{"city":"SF"}`,
					},
				},
			},
		},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}

	if len(params.Messages) != 2 {
		t.Fatalf("len(Messages) = %d, want 2", len(params.Messages))
	}

	// Verify the tool_use block is included despite empty Name and Arguments
	msgJSON, err := json.Marshal(params.Messages[1])
	if err != nil {
		t.Fatalf("failed to marshal message: %v", err)
	}

	msgStr := string(msgJSON)
	if !strings.Contains(msgStr, "get_weather") {
		t.Errorf("tool_use block with name 'get_weather' not found in round-tripped message: %s", msgStr)
	}
	if !strings.Contains(msgStr, "tool_use") {
		t.Errorf("tool_use type not found in round-tripped message: %s", msgStr)
	}
	if !strings.Contains(msgStr, "SF") {
		t.Errorf("arguments with 'SF' not found in round-tripped message: %s", msgStr)
	}
}

func TestBuildParams_ToolCallMessage_BothNamesEmptyPlaceholder(t *testing.T) {
	// Both Name and Function.Name empty => the tool_use block must NOT be
	// dropped (T5-2): it gets the "unknown_tool" placeholder name instead,
	// so a paired tool_result for the same ID isn't left orphaned.
	messages := []Message{
		{Role: "user", Content: "Call the tool"},
		{
			Role:    "assistant",
			Content: "Using a tool",
			ToolCalls: []ToolCall{
				{
					ID:        "call_empty",
					Name:      "",
					Arguments: map[string]any{"some": "arg"},
					Function: &FunctionCall{
						Name:      "",
						Arguments: `{}`,
					},
				},
				{
					ID:        "call_valid",
					Name:      "valid_tool",
					Arguments: map[string]any{"arg": "value"},
				},
			},
		},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}

	if len(params.Messages) != 2 {
		t.Fatalf("len(Messages) = %d, want 2", len(params.Messages))
	}

	// Verify both tool calls are included, the empty-named one under the placeholder.
	msgJSON, err := json.Marshal(params.Messages[1])
	if err != nil {
		t.Fatalf("failed to marshal message: %v", err)
	}

	msgStr := string(msgJSON)
	if !strings.Contains(msgStr, "call_empty") {
		t.Errorf("empty-named tool call's ID must still be present (not dropped): %s", msgStr)
	}
	if !strings.Contains(msgStr, "unknown_tool") {
		t.Errorf("empty-named tool call should use the unknown_tool placeholder: %s", msgStr)
	}
	if !strings.Contains(msgStr, "valid_tool") {
		t.Errorf("valid_tool not found in message: %s", msgStr)
	}
	// Message content should be included
	if !strings.Contains(msgStr, "Using a tool") {
		t.Errorf("text content not found in message: %s", msgStr)
	}
}

func TestBuildParams_OrphanedToolResult_Paired(t *testing.T) {
	// T5-2: an assistant ToolCall with empty Name and nil Function, paired
	// with a "tool"-role message carrying the same ID, must produce exactly
	// one tool_use and one tool_result block with matching IDs — never an
	// orphaned tool_result that the Anthropic API would reject with 400.
	messages := []Message{
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{ID: "call_orphan", Name: "", Arguments: nil, Function: nil},
			},
		},
		{Role: "tool", ToolCallID: "call_orphan", Content: "result"},
	}
	params, err := buildParams(messages, nil, "claude-sonnet-4.6", map[string]any{})
	if err != nil {
		t.Fatalf("buildParams() error: %v", err)
	}
	if len(params.Messages) != 2 {
		t.Fatalf("len(Messages) = %d, want 2", len(params.Messages))
	}

	assistantJSON, err := json.Marshal(params.Messages[0])
	if err != nil {
		t.Fatalf("failed to marshal assistant message: %v", err)
	}
	toolJSON, err := json.Marshal(params.Messages[1])
	if err != nil {
		t.Fatalf("failed to marshal tool message: %v", err)
	}

	assistantStr := string(assistantJSON)
	toolStr := string(toolJSON)

	if got := strings.Count(assistantStr, `"type":"tool_use"`); got != 1 {
		t.Errorf("expected exactly one tool_use block, got %d in %s", got, assistantStr)
	}
	if got := strings.Count(toolStr, `"type":"tool_result"`); got != 1 {
		t.Errorf("expected exactly one tool_result block, got %d in %s", got, toolStr)
	}
	if !strings.Contains(assistantStr, "call_orphan") {
		t.Errorf("tool_use block missing matching ID call_orphan: %s", assistantStr)
	}
	if !strings.Contains(toolStr, "call_orphan") {
		t.Errorf("tool_result block missing matching ID call_orphan: %s", toolStr)
	}
	if !strings.Contains(assistantStr, "unknown_tool") {
		t.Errorf("tool_use block should use the unknown_tool placeholder: %s", assistantStr)
	}
}

func createAnthropicTestClient(baseURL, token string) *anthropic.Client {
	c := anthropic.NewClient(
		anthropicoption.WithAuthToken(token),
		anthropicoption.WithBaseURL(baseURL),
	)
	return &c
}
