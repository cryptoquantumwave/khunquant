package proactive

import (
	"strings"
	"testing"
)

func TestMarkupToken(t *testing.T) {
	for _, s := range []string{
		"<|tool_call>call:get_total_value(exchange: own_default)<tool_call|>",
		"<|tool_call>", "x <tool_call|> y", "<start_of_turn>user", "<END_OF_TURN>",
		"<|im_start|>assistant", "<|eot_id|>", `<|"|>x<|"|>`, "<tool_call>{}</tool_call>", "[TOOL_CALLS][{}]",
		"<|channel>thought", "hi <bos>",
	} {
		if MarkupToken(s) == "" {
			t.Errorf("%q: not recognised as markup", s)
		}
	}
	for _, s := range []string{
		"", "BTC is down 8% today. Consider reviewing the stop.",
		"a <b and c> d", "x |> f", "price < 5 and > 3", "use the tool_call feature", "คริปโตลง 8%",
		"first part<|[SPLIT]|>second part", "see [1] and [2]",
	} {
		if tok := MarkupToken(s); tok != "" {
			t.Errorf("%q: flagged as markup (%q)", s, tok)
		}
	}
	if tok := MarkupToken("<|" + strings.Repeat("a", 100) + "|>"); len(tok) > 24 {
		t.Errorf("token %q is too long to log", tok)
	}
}
