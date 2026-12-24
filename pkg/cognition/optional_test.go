package cognition

import (
	"context"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
)

// spend submits one job of kind that costs tokens, and says whether it ran.
func spend(t *testing.T, s *Scheduler, kind proactive.TurnKind, optional bool, tokens int) bool {
	t.Helper()
	var ev events
	j := budgeted(&ev, string(kind), "s", tokens, 0)
	j.Kind, j.Optional = kind, optional
	return !result(t, submit(t, s, j)).Fallback
}

// The owner's day: heartbeats of 30,000 tokens every hour against 200,000. Before notices
// had a share, seven heartbeats used up the day and no later notice had words. Now the heartbeats stop first, the words of notices go on, and when those have used
// their part an explanation still runs.
func TestScheduler_HeartbeatsLeaveNoticesTheirShare(t *testing.T) {
	const heartbeat, words, explanation = 30_000, 2_000, 8_000
	cfg := cfgOf(1)
	cfg.WakesPerHour, cfg.TokensPerDay = 6, 200_000
	clock := newClock(t0.Add(-12 * time.Hour)) // midnight
	db := sqlitextest.Open(t)
	s, err := New(cfg, db, clock, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.ReserveForNotices()
	stopSched(t, s)

	ran := 0
	for range 10 {
		if spend(t, s, proactive.TurnHeartbeatLegacy, false, heartbeat) {
			ran++
		}
		clock.Advance(time.Hour)
	}
	if ran != 5 {
		t.Errorf("%d heartbeats ran, want 5: 150,000 tokens are theirs", ran)
	}
	said := 0
	for range 40 {
		if spend(t, s, proactive.TurnProactive, true, words) {
			said++
		}
		clock.Advance(12 * time.Minute)
	}
	if said != 15 {
		t.Errorf("%d notices had words, want 15", said)
	}
	if !spend(t, s, proactive.TurnProactive, false, explanation) {
		t.Error("an escalated notice got no explanation: the words of the others took its place")
	}
	st := s.Stats()
	if hb, n := st.Budget["heartbeat_legacy"], st.Budget["proactive"]; hb.Skipped != 5 || n.Skipped != 25 || n.Wakes != 16 {
		t.Errorf("heartbeats %+v, notices %+v", hb, n)
	}
	// A new day starts with the budget whole. What the heartbeat usually costs is known.
	clock.Advance(12 * time.Hour)
	if !spend(t, s, proactive.TurnHeartbeatLegacy, false, heartbeat) || s.Stats().Budget["heartbeat_legacy"].Skipped != 0 {
		t.Error("the first heartbeat of the next day did not run")
	}
}

// The hour's wakes are shared the same way, and what notices have not used of their share is
// all that is kept from the rest.
func TestScheduler_WakesAreShared(t *testing.T) {
	setup := func(reserve bool) (*Scheduler, func(proactive.TurnKind, bool) int) {
		cfg := cfgOf(1)
		cfg.WakesPerHour, cfg.TokensPerDay = 6, 1_000_000
		s, err := New(cfg, sqlitextest.Open(t), newClock(t0), nil)
		if err != nil {
			t.Fatal(err)
		}
		if reserve {
			s.ReserveForNotices()
		}
		stopSched(t, s)
		return s, func(kind proactive.TurnKind, optional bool) int {
			for n := 0; ; n++ {
				if !spend(t, s, kind, optional, 1) {
					return n
				}
			}
		}
	}
	_, until := setup(true)
	if hb, words, notes := until(proactive.TurnHeartbeatLegacy, false), until(proactive.TurnProactive, true), until(proactive.TurnProactive, false); hb != 4 || words != 1 || notes != 1 {
		t.Errorf("heartbeats %d, words %d, explanations %d; want 4, 1, 1 of 6", hb, words, notes)
	}
	s, until := setup(true)
	if words := until(proactive.TurnProactive, true); words != 5 {
		t.Errorf("%d notices alone had words, want 5 of 6", words)
	}
	if !spend(t, s, proactive.TurnHeartbeatLegacy, false, 1) {
		t.Error("notices had more than their share, and the heartbeat was refused the last wake")
	}
	// Without notices in the agent's voice nothing is kept from anyone.
	_, until = setup(false)
	if hb := until(proactive.TurnHeartbeatLegacy, false); hb != 6 {
		t.Errorf("%d heartbeats, want 6", hb)
	}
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
