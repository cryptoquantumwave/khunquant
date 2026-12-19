package tokenizer

import (
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

func TestEstimateTextTokens_ScriptWeights(t *testing.T) {
	if got := EstimateTextTokens(""); got != 0 {
		t.Errorf("empty = %d, want 0", got)
	}
	ascii := EstimateTextTokens(strings.Repeat("a", 3200))
	if ascii < 990 || ascii > 1010 {
		t.Errorf("3200 ASCII chars = %d tokens, want ~1000 (3.2 chars/token)", ascii)
	}
	thai := EstimateTextTokens(strings.Repeat("ก", 2500))
	if thai < 990 || thai > 1010 {
		t.Errorf("2500 Thai chars = %d tokens, want ~1000 (2.5 chars/token)", thai)
	}
	han := EstimateTextTokens(strings.Repeat("字", 1250))
	if han < 990 || han > 1010 {
		t.Errorf("1250 Han chars = %d tokens, want ~1000 (1.25 chars/token)", han)
	}
}

func TestEstimatePromptMessageTokens_Parts(t *testing.T) {
	plain := EstimatePromptMessageTokens(providers.Message{Role: "assistant", Content: "hello"})
	withCall := EstimatePromptMessageTokens(providers.Message{
		Role: "assistant", Content: "hello",
		ToolCalls: []providers.ToolCall{{
			ID: "call_1", Type: "function", Name: "read_file",
			Function: &providers.FunctionCall{Name: "read_file", Arguments: strings.Repeat(`{"path":"x"}`, 50)},
		}},
	})
	if withCall <= plain+100 {
		t.Errorf("tool call arguments must be counted: %d vs %d", withCall, plain)
	}
	withMedia := EstimatePromptMessageTokens(providers.Message{Role: "user", Content: "hello", Media: []string{"a", "b"}})
	if withMedia < plain+2*256 {
		t.Errorf("media must cost 256 each: %d vs %d", withMedia, plain)
	}
}

func TestEstimatePromptToolDefsTokens(t *testing.T) {
	if EstimatePromptToolDefsTokens(nil) != 0 {
		t.Error("no tools must cost nothing")
	}
	def := providers.ToolDefinition{Type: "function", Function: providers.ToolFunctionDefinition{
		Name: "get_ticker", Description: strings.Repeat("price ", 100),
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"symbol": map[string]any{"type": "string"}}},
	}}
	one := EstimatePromptToolDefsTokens([]providers.ToolDefinition{def})
	three := EstimatePromptToolDefsTokens([]providers.ToolDefinition{def, def, def})
	if one < 150 || three != 3*one {
		t.Errorf("one=%d three=%d", one, three)
	}
}
