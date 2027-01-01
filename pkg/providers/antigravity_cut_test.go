package providers

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// An answer that the token limit ended before it began is named as that, and is not asked
// for again as it was. The stream is as a thinking model sends it: thoughts alone.
func TestAntigravity_AnAnswerCutBeforeItBegan(t *testing.T) {
	const cut = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"","thoughtSignature":"c2ln"}]}}]}}` + "\n\n" +
		`data: {"response":{"candidates":[{"content":{"role":"model"},"finishReason":"MAX_TOKENS"}],` +
		`"usageMetadata":{"promptTokenCount":40,"thoughtsTokenCount":4090,"totalTokenCount":4130}}}` + "\n\n"
	searched := strings.Replace(cut, `"finishReason":"MAX_TOKENS"`,
		`"finishReason":"MAX_TOKENS","groundingMetadata":{"webSearchQueries":["XRP news"]}`, 1)

	for name, body := range map[string]string{"thoughts only": cut, "searched, no page yet": searched} {
		resp, err := (&AntigravityProvider{}).parseSSEResponse(body)
		if resp != nil || !errors.Is(err, ErrAnswerCut) || strings.Contains(err.Error(), "invalid or restricted") {
			t.Fatalf("%s: %+v, %v", name, resp, err)
		}
		// Neither from one model nor from a chain, and not taken for a prompt that is too long.
		chain := NewFallbackChain(NewCooldownTracker())
		_, chained := chain.Execute(context.Background(), []FallbackCandidate{{Provider: "antigravity", Model: "m"}},
			func(context.Context, string, string) (*LLMResponse, error) { return nil, err })
		for path, e := range map[string]error{"direct": err, "chain": chained} {
			if _, _, again := NextTry(context.Background(), e, 0); again {
				t.Errorf("%s, %s: tried again unchanged", name, path)
			}
		}
		if c := ClassifyError(err, "antigravity", "m"); c != nil {
			t.Errorf("%s: classified %v", name, c)
		}
	}

	// With some of the answer it is a cut answer, not a failed call.
	some := strings.Replace(cut, `"text":""`, `"text":"XRP"`, 1)
	if resp, err := (&AntigravityProvider{}).parseSSEResponse(some); err != nil || resp.FinishReason != "length" {
		t.Errorf("a part of an answer: %+v, %v", resp, err)
	}
}
