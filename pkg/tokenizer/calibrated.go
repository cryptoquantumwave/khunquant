package tokenizer

import (
	"encoding/json"
	"unicode"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// This file is the estimate the agent loop uses to decide whether a request
// fits the model's context window. It is separate from EstimateMessageTokens
// (estimator.go) on purpose: that function also prices rows persisted by the
// seahorse store, and changing it would make stored counts disagree with
// new ones.
//
// Calibration. The old estimate was a flat 2.5 characters per token. Measured
// against the real Gemma 4 26B tokenizer (the owner's local model) on the real
// request, that overcounted by about 1.45x (system prompt 165,719 chars =
// 45,792 tokens, 3.6 chars/token; 77 tool definitions 64,243 chars = 15,509
// tokens, 4.1 chars/token), so a request that fit the window was judged to
// exceed it and the conversation was dropped. Measured on the same tokenizer:
//
//	English prose       4.9 chars/token
//	markdown prompt     3.6
//	JSON tool schemas   4.1
//	short JSON args     2.9
//	Thai                3.0 - 3.3
//	Chinese             1.6
//
// The ratios below are deliberately a little below those measurements (more
// tokens per character), because OpenAI and Anthropic tokenizers are weaker
// than Gemma's 262k vocabulary on Thai and CJK. They are an estimate, not a
// count: an overshoot is still caught by the provider's context error and the
// loop's retry.
const (
	// milliTokensASCII is 1/3.2 token per ASCII character.
	milliTokensASCII = 312
	// milliTokensWide is 1/1.25 token per CJK or Hangul character.
	milliTokensWide = 800
	// milliTokensOther is 1/2.5 token per other non-ASCII character (Thai,
	// accented Latin, Cyrillic, symbols).
	milliTokensOther = 400

	// messageOverheadTokens covers the role label and separators of one message.
	messageOverheadTokens = 5
	// toolOverheadTokens covers the type field and JSON structure of one tool.
	toolOverheadTokens = 8
	// mediaTokensPerItem is a flat charge per image or file; the real cost
	// depends on resolution and the provider.
	mediaTokensPerItem = 256
)

// EstimateTextTokens estimates the tokens of s, weighting each character by
// its script. See the calibration notes above.
func EstimateTextTokens(s string) int {
	return int(milliTokens(s)+999) / 1000
}

// milliTokens is the estimate in thousandths of a token, so a message's parts
// can be summed before rounding once.
func milliTokens(s string) int64 {
	var m int64
	for _, r := range s {
		switch {
		case r < 0x80:
			m += milliTokensASCII
		case isWide(r):
			m += milliTokensWide
		default:
			m += milliTokensOther
		}
	}
	return m
}

func isWide(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

// EstimatePromptMessageTokens estimates one message as it is sent to the
// model: content (or the structured system blocks, whichever is larger),
// reasoning, tool calls and their arguments, the tool-call id, and media.
func EstimatePromptMessageTokens(msg providers.Message) int {
	content := milliTokens(msg.Content)

	// SystemParts carry the same text as Content in separate blocks, so they
	// are an alternative representation, not an addition.
	var parts int64
	for _, p := range msg.SystemParts {
		parts += milliTokens(p.Text)
	}
	parts += int64(len(msg.SystemParts)) * 20 * milliTokensASCII // per-block JSON
	if parts > content {
		content = parts
	}

	m := content + milliTokens(msg.ReasoningContent)
	for _, tc := range msg.ToolCalls {
		m += milliTokens(tc.ID) + milliTokens(tc.Type)
		if tc.Function != nil {
			// tc.Name mirrors tc.Function.Name: count it once.
			m += milliTokens(tc.Function.Name) + milliTokens(tc.Function.Arguments)
		} else {
			m += milliTokens(tc.Name)
		}
	}
	m += milliTokens(msg.ToolCallID)

	return int(m+999)/1000 + messageOverheadTokens + len(msg.Media)*mediaTokensPerItem
}

// EstimatePromptToolDefsTokens estimates the tool definitions of a request:
// each tool's name, description and JSON-schema parameters.
func EstimatePromptToolDefsTokens(defs []providers.ToolDefinition) int {
	total := 0
	for _, d := range defs {
		m := milliTokens(d.Function.Name) + milliTokens(d.Function.Description)
		if d.Function.Parameters != nil {
			if b, err := json.Marshal(d.Function.Parameters); err == nil {
				m += milliTokens(string(b))
			}
		}
		total += int(m+999)/1000 + toolOverheadTokens
	}
	return total
}
