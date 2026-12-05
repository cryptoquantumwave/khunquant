package proactive

import (
	"regexp"
	"strings"
)

// Chat-template markup is text a model's own template reserves for structure:
// special tokens (<|im_start|>, <start_of_turn>) and tool-call wrappers
// (<|tool_call>...<tool_call|>). A server that cannot parse a tool call returns
// it as plain content, and that content must never be taken for prose for a
// person to read. This package holds the check because every path that turns
// model text into a message (the heartbeat, the composer, respond_proactive, the
// agent loop) can import it; it has no dependencies.

// markupLiterals are reserved tokens matched case-insensitively.
var markupLiterals = []string{
	"<|tool_call>", "<tool_call|>", "<tool_call>", "</tool_call>",
	"<tool_response>", "</tool_response>", "<|tool_response>", "<tool_response|>",
	"<start_of_turn>", "<end_of_turn>", "<bos>", "<eos>",
	"<function_call>", "</function_call>", "[tool_calls]",
}

// markupPatterns catch the families the literals do not name: <|im_start|>,
// <|eot_id|>, <|"|>, <|channel>, ... and <tool_call|>-style closers. The channel
// layer's own <|[SPLIT]|> marker does not match (it opens with "[").
var markupPatterns = []*regexp.Regexp{
	regexp.MustCompile(`<\|[A-Za-z_"]`),
	regexp.MustCompile(`<[A-Za-z_/]+\|>`),
}

// MarkupToken returns the first chat-template token found in s, or "" when s has
// none. The token is short and of fixed form, so it is safe to log; the text
// around it is not returned.
func MarkupToken(s string) string {
	if !strings.ContainsAny(s, "<[") {
		return ""
	}
	lower := strings.ToLower(s)
	for _, lit := range markupLiterals {
		if strings.Contains(lower, lit) {
			return lit
		}
	}
	for _, re := range markupPatterns {
		if loc := re.FindStringIndex(s); loc != nil {
			tok := s[loc[0]:loc[1]]
			if len(tok) > 24 {
				tok = tok[:24]
			}
			return tok
		}
	}
	return ""
}

// ContainsMarkup reports whether s contains chat-template markup.
func ContainsMarkup(s string) bool { return MarkupToken(s) != "" }
