package common

import (
	"reflect"
	"testing"
)

func offeredTools(names ...string) []ToolDefinition {
	out := make([]ToolDefinition, 0, len(names))
	for _, n := range names {
		out = append(out, ToolDefinition{Type: "function", Function: ToolFunctionDefinition{Name: n}})
	}
	return out
}

// The exact reply observed from the local MLX gemma model on 2026-12-03.
const observedGemmaReply = "<|tool_call>call:get_total_value(exchange: own_default)<tool_call|>"

func TestRecoverMarkupToolCalls_ObservedParenthesisForm(t *testing.T) {
	calls, rest, ok := RecoverMarkupToolCalls(observedGemmaReply, offeredTools("get_profile", "get_total_value"))
	if !ok || len(calls) != 1 || rest != "" {
		t.Fatalf("ok=%v calls=%+v rest=%q", ok, calls, rest)
	}
	c := calls[0]
	if c.Name != "get_total_value" || !reflect.DeepEqual(c.Arguments, map[string]any{"exchange": "own_default"}) {
		t.Fatalf("call = %+v", c)
	}
	if c.ID == "" || c.Function == nil || c.Function.Arguments != `{"exchange":"own_default"}` {
		t.Fatalf("call not fully formed: %+v", c)
	}
}

func TestRecoverMarkupToolCalls_BraceForms(t *testing.T) {
	tools := offeredTools("create_note", "get_ticker", "noop")
	cases := []struct {
		name, in string
		want     map[string]any
		tool     string
	}{
		{
			"gemma string delimiters",
			`<|tool_call>call:create_note{title:<|"|>Hi, there: {x}<|"|>,count:3,done:false}<tool_call|>`,
			map[string]any{"title": "Hi, there: {x}", "count": 3.0, "done": false}, "create_note",
		},
		{
			"nested and array",
			`<|tool_call>call:get_ticker{symbols:[<|"|>BTC/USDT<|"|>,<|"|>ETH/USDT<|"|>],opts:{depth:5}}<tool_call|>`,
			map[string]any{"symbols": []any{"BTC/USDT", "ETH/USDT"}, "opts": map[string]any{"depth": 5.0}}, "get_ticker",
		},
		{
			"json quoted",
			`<|tool_call>call:get_ticker{"symbol":"BTC/USDT"}<tool_call|>`,
			map[string]any{"symbol": "BTC/USDT"}, "get_ticker",
		},
		{"no arguments", `<|tool_call>call:noop{}<tool_call|>`, map[string]any{}, "noop"},
		{"no argument text", `<|tool_call>call:noop<tool_call|>`, map[string]any{}, "noop"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, _, ok := RecoverMarkupToolCalls(tc.in, tools)
			if !ok || len(calls) != 1 || calls[0].Name != tc.tool || !reflect.DeepEqual(calls[0].Arguments, tc.want) {
				t.Fatalf("ok=%v calls=%+v", ok, calls)
			}
		})
	}
}

func TestRecoverMarkupToolCalls_SeveralBlocksAndSurroundingProse(t *testing.T) {
	in := "Checking.\n<|tool_call>call:a{x:1}<tool_call|>\n<|tool_call>call:b(y: z)<tool_call|>"
	calls, rest, ok := RecoverMarkupToolCalls(in, offeredTools("a", "b"))
	if !ok || len(calls) != 2 || calls[0].Name != "a" || calls[1].Name != "b" || rest != "Checking." {
		t.Fatalf("ok=%v calls=%+v rest=%q", ok, calls, rest)
	}
	if calls[0].ID == calls[1].ID {
		t.Fatal("recovered calls share an ID")
	}
}

func TestRecoverMarkupToolCalls_RefusesWhatItCannotTrust(t *testing.T) {
	tools := offeredTools("get_total_value")
	for name, in := range map[string]string{
		"tool not offered":       `<|tool_call>call:delete_everything{a:1}<tool_call|>`,
		"one of two not offered": `<|tool_call>call:get_total_value{}<tool_call|><|tool_call>call:other{}<tool_call|>`,
		"args do not parse":      `<|tool_call>call:get_total_value{exchange:<tool_call|>`,
		"args are not an object": `<|tool_call>call:get_total_value[1,2]<tool_call|>`,
		"unterminated block":     `<|tool_call>call:get_total_value{exchange:own_default}`,
		"trailing garbage":       `<|tool_call>call:get_total_value{a:1} extra<tool_call|>`,
		"leftover markup":        `<|tool_call>call:get_total_value{}<tool_call|> <start_of_turn>`,
		"no call prefix":         `<|tool_call>get_total_value{}<tool_call|>`,
		"plain prose":            `call:get_total_value(exchange: own_default)`,
		"empty":                  ``,
	} {
		t.Run(name, func(t *testing.T) {
			if calls, _, ok := RecoverMarkupToolCalls(in, tools); ok || calls != nil {
				t.Fatalf("recovered %+v from %q", calls, in)
			}
		})
	}
	if _, _, ok := RecoverMarkupToolCalls(observedGemmaReply, nil); ok {
		t.Fatal("recovered with no tools offered")
	}
}

func TestRecoverResponseToolCalls(t *testing.T) {
	tools := offeredTools("get_total_value")
	resp := &LLMResponse{Content: observedGemmaReply, FinishReason: "stop"}
	RecoverResponseToolCalls(resp, tools)
	if len(resp.ToolCalls) != 1 || resp.Content != "" || resp.FinishReason != "tool_calls" {
		t.Fatalf("resp = %+v", resp)
	}

	// Not offered: the response is left exactly as it was, for the caller to refuse.
	resp = &LLMResponse{Content: observedGemmaReply, FinishReason: "stop"}
	RecoverResponseToolCalls(resp, offeredTools("other"))
	if len(resp.ToolCalls) != 0 || resp.Content != observedGemmaReply {
		t.Fatalf("resp = %+v", resp)
	}

	// Structured calls win: the content is not read.
	resp = &LLMResponse{Content: observedGemmaReply, ToolCalls: []ToolCall{{Name: "x"}}}
	RecoverResponseToolCalls(resp, tools)
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "x" {
		t.Fatalf("resp = %+v", resp)
	}
}
