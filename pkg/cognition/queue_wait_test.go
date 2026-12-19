package cognition

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// A job that waits longer than MaxQueueWait is dropped unrun, with ErrQueueWait,
// and its Fallback does not run; the queue no longer holds it.
func TestScheduler_MaxQueueWaitDropsAJobUnrun(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
	var ev events
	g := newGate()
	submit(t, s, g.job(&ev, "blocker", PriUser, "s0"))
	recv(t, g.started, "the blocker to start")

	ran, fell := make(chan struct{}, 1), make(chan struct{}, 1)
	ch := submit(t, s, Job{
		ID: "waiter", Kind: proactive.TurnProactive, Priority: PriProactive, MaxQueueWait: 50 * time.Millisecond,
		Run:      func(context.Context) (Usage, error) { ran <- struct{}{}; return Usage{}, nil },
		Fallback: func(context.Context, string) error { fell <- struct{}{}; return nil },
	})
	r := result(t, ch)
	if !errors.Is(r.Err, ErrQueueWait) || r.Fallback {
		t.Fatalf("Result = %+v, want ErrQueueWait and no fallback", r)
	}
	if n := s.Stats().Queued["proactive"]; n != 0 {
		t.Errorf("%d job(s) still queued", n)
	}
	close(g.release)
	waitIdle(t, s)
	select {
	case <-ran:
		t.Error("the dropped job ran")
	case <-fell:
		t.Error("the dropped job's Fallback ran")
	default:
	}
}

// The wait is not part of the job's Deadline: a job that waited longer than its
// Deadline still gets all of it once it starts.
func TestScheduler_DeadlineStartsWhenTheJobDoes(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
	var ev events
	g := newGate()
	submit(t, s, g.job(&ev, "blocker", PriUser, "s0"))
	recv(t, g.started, "the blocker to start")

	ch := submit(t, s, Job{
		ID: "late", Kind: proactive.TurnProactive, Priority: PriProactive,
		Deadline: 100 * time.Millisecond, MaxQueueWait: 5 * time.Second,
		Run: func(ctx context.Context) (Usage, error) {
			select {
			case <-time.After(60 * time.Millisecond): // within its own 100ms
				return Usage{}, nil
			case <-ctx.Done():
				return Usage{}, ctx.Err()
			}
		},
	})
	time.Sleep(250 * time.Millisecond) // more than twice its Deadline, queued
	close(g.release)
	if r := result(t, ch); r.Err != nil {
		t.Fatalf("Result = %+v: the queue wait was charged to the Deadline", r)
	}
}

// A job that starts before its wait runs out is not dropped afterwards, and the
// expiry racing a start never runs the job twice or loses its Result.
func TestScheduler_MaxQueueWaitNeverDropsAStartedJob(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
	for i := 0; i < 50; i++ {
		ch := submit(t, s, Job{
			Kind: proactive.TurnProactive, Priority: PriProactive, MaxQueueWait: time.Millisecond,
			Run: func(context.Context) (Usage, error) { time.Sleep(2 * time.Millisecond); return Usage{}, nil },
		})
		r := result(t, ch)
		if r.Err != nil && !errors.Is(r.Err, ErrQueueWait) {
			t.Fatalf("round %d: Result = %+v", i, r)
		}
	}
	waitIdle(t, s)
}

// ShouldYield is true only inside a job that named a kind, and only while a job
// of that kind waits.
func TestScheduler_ShouldYield(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
	if ShouldYield(context.Background()) {
		t.Fatal("ShouldYield on a ctx outside the scheduler")
	}
	probe, answer := make(chan struct{}), make(chan bool)
	done := submit(t, s, Job{
		Kind: proactive.TurnHeartbeatLegacy, Priority: PriProactive, YieldTo: []proactive.TurnKind{proactive.TurnProactive},
		Run: func(ctx context.Context) (Usage, error) {
			for range probe {
				answer <- ShouldYield(ctx)
			}
			return Usage{}, nil
		},
	})
	ask := func() bool {
		select {
		case probe <- struct{}{}:
		case <-time.After(waitFor):
			t.Fatal("the job did not take the probe")
		}
		return <-answer
	}
	idle := func(context.Context) (Usage, error) { return Usage{}, nil }

	if ask() {
		t.Error("ShouldYield with nothing waiting")
	}
	submit(t, s, Job{Kind: proactive.TurnReflection, Priority: PriReflection, Run: idle})
	if ask() {
		t.Error("ShouldYield for a kind the job did not name")
	}
	gone, goneCancel := context.WithCancel(context.Background())
	if _, err := s.Submit(gone, Job{Kind: proactive.TurnProactive, Priority: PriProactive, Run: idle}); err != nil {
		t.Fatal(err)
	}
	if !ask() {
		t.Error("no ShouldYield with a compose turn waiting")
	}
	goneCancel()
	if ask() {
		t.Error("ShouldYield for a job whose submitter gave up")
	}
	close(probe)
	if r := result(t, done); r.Err != nil {
		t.Fatalf("Result = %+v", r)
	}
	waitIdle(t, s)
}

func waitIdle(t *testing.T, s *Scheduler) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for s.Pending() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("scheduler did not go idle")
		}
		time.Sleep(time.Millisecond)
	}
}
