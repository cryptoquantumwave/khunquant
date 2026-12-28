package cognition

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// A job that waits lends its one worker: a job queued behind it runs, and the lender goes
// on only after that one has ended.
func TestScheduler_LendRunsTheQueueWhileAJobWaits(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
	waiting, userDone := make(chan struct{}), make(chan struct{})
	g := newGate()
	var ev events
	var endedFirst bool
	lender := submit(t, s, Job{
		Kind: proactive.TurnCronLegacy, Priority: PriScheduled, SessionKey: "cron",
		Run: func(ctx context.Context) (Usage, error) {
			err := Lend(ctx, func() error { close(waiting); <-userDone; return nil })
			return Usage{}, err
		},
	})
	recv(t, waiting, "the job to wait")
	user := submit(t, s, g.job(&ev, "user", PriUser, "chat"))
	recv(t, g.started, "the queued job to start")
	close(userDone) // the wait ends while the borrowed worker is still busy
	time.Sleep(100 * time.Millisecond) // time enough to go on wrongly
	select {
	case <-lender:
		endedFirst = true
	default:
	}
	close(g.release)
	if r := result(t, user); r.Err != nil {
		t.Fatalf("user job: %v", r.Err)
	}
	if endedFirst {
		t.Error("the lender went on beside the job on the borrowed worker")
	}
	if r := result(t, lender); r.Err != nil {
		t.Fatalf("lender: %v", r.Err)
	}
	waitIdle(t, s)
}

func TestLend_OutsideTheSchedulerOnlyWaits(t *testing.T) {
	want := errors.New("x")
	if err := Lend(context.Background(), func() error { return want }); !errors.Is(err, want) {
		t.Errorf("err = %v", err)
	}
}
