package providers

import (
	"context"
	"strings"
	"testing"
)

func TestAntigravity_AnEmptyStreamIsMomentary(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		again bool
	}{
		"nothing at all":        {"", true},
		"no finish reason":      {sse(`{"candidates":[{"content":{"role":"model","parts":[]}}]}`), true},
		"stop with no text":     {sse(`{"candidates":[{"content":{"role":"model"},"finishReason":"STOP"}]}`), true},
		"unspecified":           {sse(`{"candidates":[{"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`), true},
		"safety":                {sse(`{"candidates":[{"finishReason":"SAFETY"}]}`), false},
		"recitation":            {sse(`{"candidates":[{"finishReason":"RECITATION"}]}`), false},
		"max tokens":            {sse(`{"candidates":[{"finishReason":"MAX_TOKENS"}]}`), false},
		"malformed tool call":   {sse(`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`), false},
		"blocked prompt":        {sse(`{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`), false},
		"an error in the stream": {"data: {\"error\":{\"code\":400,\"message\":\"x\"}}\r\n\r\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			b := newScriptedBackend(t, "text/event-stream", tc.body)
			_, err := antigravityAt(b.URL).Chat(t.Context(), searchPrompt, nil, "gemini-4-hydrogen-medium", nil)
			if err == nil || !strings.Contains(err.Error(), "empty response") {
				t.Fatalf("err = %v", err)
			}
			// The error as the loop sees it, from one model and from a fallback chain.
			chain := NewFallbackChain(NewCooldownTracker())
			_, chained := chain.Execute(context.Background(), []FallbackCandidate{{Provider: "antigravity", Model: "m"}},
				func(context.Context, string, string) (*LLMResponse, error) { return nil, err })
			for path, e := range map[string]error{"direct": err, "chain": chained} {
				_, _, again := NextTry(context.Background(), e, 0)
				if again != tc.again {
					t.Errorf("%s: again = %v, want %v (%v)", path, again, tc.again, e)
				}
				if _, _, third := NextTry(context.Background(), e, MaxRetries); third {
					t.Errorf("%s: more than the two tries", path)
				}
			}
			if tc.again {
				if got := FriendlyError(err); got != "⚠️ The model is busy right now. Please try again in a moment." {
					t.Errorf("the owner reads %q", got)
				}
			}
		})
	}
}
