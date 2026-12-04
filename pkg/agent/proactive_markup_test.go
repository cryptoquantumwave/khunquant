package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// The reply the local MLX gemma server returned as plain content on 2026-12-03.
const gemmaMarkupReply = "<|tool_call>call:get_total_value(exchange: own_default)<tool_call|>"

// A model whose reply is tool-call markup gets one corrective message inside the
// turn, and what it answers next is the turn's answer.
func TestProactiveTurn_MarkupReplyIsRetriedOnceThenAnswered(t *testing.T) {
	prov := script(
		providers.LLMResponse{Content: gemmaMarkupReply, FinishReason: "stop"},
		providers.LLMResponse{Content: "BTC is down 8%; consider reviewing the stop."},
	)
	al := proactiveLoop(t, prov)
	res := mustRun(t, al, proactiveReq(cand("c1", proactive.SeverityNotice, false)))

	if got := prov.callCount(); got != 2 {
		t.Fatalf("%d model calls, want 2 (the reply and one retry)", got)
	}
	last := prov.msgs[1][len(prov.msgs[1])-1]
	if last.Role != "user" || !strings.Contains(last.Content, "raw tool-call markup") {
		t.Errorf("the retry carried no corrective message: %+v", last)
	}
	for _, m := range prov.msgs[1] {
		if m.Role == "assistant" && strings.Contains(m.Content, "tool_call") {
			t.Errorf("the markup was kept in the context: %q", m.Content)
		}
	}
	if len(res.Decisions) != 1 || res.Decisions[0].Text != "BTC is down 8%; consider reviewing the stop." {
		t.Fatalf("decisions = %+v", res.Decisions)
	}
	if strings.Contains(res.FinalText, "<|") {
		t.Errorf("FinalText = %q", res.FinalText)
	}
}

// A second markup reply fails the turn: nothing is turned into a decision.
func TestProactiveTurn_MarkupTwiceFailsTheTurnAndDeliversNothing(t *testing.T) {
	prov := script(
		providers.LLMResponse{Content: gemmaMarkupReply},
		providers.LLMResponse{Content: gemmaMarkupReply},
	)
	al := proactiveLoop(t, prov)
	res, err := al.RunProactiveTurn(context.Background(), proactiveReq(cand("c1", proactive.SeverityNotice, false)))
	if err == nil || !errors.Is(err, errMalformedModelOutput) {
		t.Fatalf("err = %v, want errMalformedModelOutput", err)
	}
	if len(res.Decisions) != 0 {
		t.Fatalf("decisions = %+v, want none", res.Decisions)
	}
	if got := prov.callCount(); got != 2 {
		t.Errorf("%d model calls, want 2", got)
	}
}

// Markup in the reasoning field, with empty content, is read as the answer by the
// loop, so it is refused the same way.
func TestProactiveTurn_MarkupInReasoningIsNotAnAnswer(t *testing.T) {
	prov := script(
		providers.LLMResponse{ReasoningContent: gemmaMarkupReply},
		providers.LLMResponse{ReasoningContent: gemmaMarkupReply},
	)
	al := proactiveLoop(t, prov)
	if _, err := al.RunProactiveTurn(context.Background(), proactiveReq()); !errors.Is(err, errMalformedModelOutput) {
		t.Fatalf("err = %v", err)
	}
}

// settleDecisions never sees markup in practice (the loop refuses it first), but
// plain prose keeps working exactly as before.
func TestProactiveTurn_PlainProseStillBecomesANotice(t *testing.T) {
	prov := script(providers.LLMResponse{Content: "Crypto is down 8% today.\nWorth a look."})
	al := proactiveLoop(t, prov)
	res := mustRun(t, al, proactiveReq())
	if !res.ContractViolated || len(res.Decisions) != 1 || res.Decisions[0].Kind != proactive.DecideNotify {
		t.Fatalf("res = %+v", res)
	}
	if got := prov.callCount(); got != 1 {
		t.Errorf("%d model calls, want 1", got)
	}
}

// Reactive chat: a reply that is markup never comes back as the answer. The first
// markup reply is retried; a second is an error the person sees as a plain
// failure notice, not the markup.
func TestReactiveTurn_MarkupReplyIsNeverTheAnswer(t *testing.T) {
	prov := script(
		providers.LLMResponse{Content: gemmaMarkupReply},
		providers.LLMResponse{Content: "Your portfolio is worth 1,000 USD."},
	)
	al := proactiveLoop(t, prov)
	got, err := al.ProcessDirect(context.Background(), "what is my portfolio worth?", "s-markup-1")
	if err != nil || got != "Your portfolio is worth 1,000 USD." {
		t.Fatalf("got %q, %v", got, err)
	}

	prov = script(providers.LLMResponse{Content: gemmaMarkupReply}, providers.LLMResponse{Content: gemmaMarkupReply})
	al = proactiveLoop(t, prov)
	got, err = al.ProcessDirect(context.Background(), "what is my portfolio worth?", "s-markup-2")
	if !errors.Is(err, errMalformedModelOutput) || proactive.ContainsMarkup(got) || proactive.ContainsMarkup(err.Error()) {
		t.Fatalf("got %q, %v", got, err)
	}
	if msg := providers.FriendlyError(err); !strings.Contains(msg, "Something went wrong") ||
		proactive.ContainsMarkup(msg) || strings.Contains(msg, "get_total_value") {
		t.Errorf("friendly message = %q", msg)
	}
}
