package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

var errBusyForAMinute = errors.New("API request failed:\n  Status: 503 (retry after 60s)\n  Body:   later")

// A scheduled job's turn sits out a minute, and the owner is answered meanwhile although
// cognition runs one model turn at a time.
func TestModelBusy_AWaitingJobDoesNotHoldTheOwnersChat(t *testing.T) {
	prov := failing(answers("fine"), errBusyForAMinute)
	al, _, _ := scheduledOwnerLoop(t, prov, cogCfg(1))
	var waited []time.Duration
	answered := false
	al.waitToRetry = func(ctx context.Context, d time.Duration) error {
		waited = append(waited, d)
		done := make(chan error, 1)
		go func() {
			_, err := al.ProcessDirectWithChannel(context.Background(), "hello", "owner-session", "test", "chat", false)
			done <- err
		}()
		select {
		case err := <-done:
			answered = err == nil
		case <-time.After(3 * time.Second):
		}
		return nil
	}

	ctx := providers.WithPatience(tools.WithToolOrigin(context.Background(), tools.OriginCron))
	got, err := al.ProcessDirectWithChannel(ctx, "report", "agent:main:cron:j1", "test", "chat", true)
	if err != nil || got != "fine" {
		t.Fatalf("answer = %q, %v", got, err)
	}
	if len(waited) != 1 || waited[0] < time.Minute {
		t.Errorf("waits = %v, want one of at least 1m", waited)
	}
	if !answered {
		t.Error("the owner's message waited behind the sleeping job")
	}
}
