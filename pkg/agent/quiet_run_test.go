package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// A scheduled run that code reports on puts nothing on the bus, not even the notice
// that the model's context was too long. Its caller gets the stand-in for an empty
// answer as the constant the cron tool knows it by.
func TestQuietScheduledRun_SendsNothingItself(t *testing.T) {
	for _, quiet := range []bool{true, false} {
		calls := 0
		prov := &scriptProvider{fn: func(context.Context, int, []providers.Message, string) (*providers.LLMResponse, error) {
			if calls++; calls == 1 {
				return nil, errors.New("context_length_exceeded: too many tokens")
			}
			return &providers.LLMResponse{}, nil
		}}
		al, msgBus := newTurnTestLoop(t, prov, false)
		ctx := tools.WithAutomationScope(tools.WithToolOrigin(context.Background(), tools.OriginCron),
			tools.AutomationScope{JobName: "dca:1:once", DCAPlanID: 1, Quiet: quiet})
		reply, err := al.ProcessDirectWithChannel(ctx, "run", "agent:main:cron:j", "telegram", "chat-1", true)
		if err != nil || reply != tools.EmptyReply {
			t.Fatalf("quiet %v: %q, %v", quiet, reply, err)
		}
		if n := len(msgBus.OutboundChan()); (n == 0) != quiet {
			t.Errorf("quiet %v: %d message(s) sent", quiet, n)
		}
	}
}
