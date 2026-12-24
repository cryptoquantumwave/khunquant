package cognition

import (
	"context"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Optional jobs stop at half of either budget, whoever spent it, so what is left is always
// there for a job that is not optional.
func TestScheduler_OptionalJobsLeaveHalfOfTheBudget(t *testing.T) {
	optional := func(ev *events, id string, in, out int) Job {
		j := budgeted(ev, id, "s", in, out)
		j.Optional = true
		return j
	}
	t.Run("wakes", func(t *testing.T) {
		cfg := cfgOf(1)
		cfg.WakesPerHour = 6
		clock := newClock(t0)
		s := start(t, cfg, clock, nil)
		var ev events
		ran := 0
		for range 10 {
			if r := result(t, submit(t, s, optional(&ev, "opening", 1, 1))); !r.Fallback {
				ran++
			}
		}
		if ran != 3 {
			t.Fatalf("%d optional jobs ran, want 3 of 6 wakes", ran)
		}
		for i := range 3 {
			if r := result(t, submit(t, s, budgeted(&ev, "alert", "s", 1, 1))); r.Fallback {
				t.Fatalf("alert %d was refused: the optional jobs used up its budget", i+1)
			}
		}
	})
	t.Run("tokens", func(t *testing.T) {
		cfg := cfgOf(1)
		cfg.TokensPerDay = 100
		s := start(t, cfg, newClock(t0), nil)
		var ev events
		if r := result(t, submit(t, s, budgeted(&ev, "alert", "s", 30, 20))); r.Fallback {
			t.Fatal("the first job was refused")
		}
		if r := result(t, submit(t, s, optional(&ev, "opening", 1, 1))); !r.Fallback {
			t.Fatal("an optional job ran on the second half of the day's tokens")
		}
		if r := result(t, submit(t, s, budgeted(&ev, "alert", "s", 1, 1))); r.Fallback {
			t.Fatal("the other half was not there for the alert")
		}
	})
}

// A sweep stands down for an alert's note, never for an optional job of the same kind.
func TestScheduler_NothingYieldsToAnOptionalJob(t *testing.T) {
	s := start(t, cfgOf(1), nil, nil)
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
	submit(t, s, Job{Kind: proactive.TurnProactive, Priority: PriProactive, Optional: true, Run: idle})
	if ask() {
		t.Error("the sweep yields to an optional job")
	}
	submit(t, s, Job{Kind: proactive.TurnProactive, Priority: PriProactive, Run: idle})
	if !ask() {
		t.Error("the sweep does not yield to an alert's note queued behind an optional job")
	}
	close(probe)
	result(t, done)
}
