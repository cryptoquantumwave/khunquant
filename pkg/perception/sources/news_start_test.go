package sources

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// startRig runs Start with holdings that become known later, beside a watch that is known
// from the first moment.
type startRig struct {
	*rig
	known, active atomic.Bool
}

func newStartRig(t *testing.T) *startRig {
	t.Helper()
	s := &startRig{}
	s.active.Store(true)
	s.rig = newRig(t, nil, func(o *NewsOptions) {
		o.Interval = 3 * time.Hour
		o.HoldingsKnown = s.known.Load
		o.Active = func(time.Time) bool { return s.active.Load() }
		o.Assets = func(context.Context) []NewsAsset {
			as := []NewsAsset{{Symbol: "WATCH", Watched: true}}
			if s.known.Load() {
				as = append(as, NewsAsset{Symbol: "BTC", Weight: 0.9, Held: true})
			}
			return as
		}
	})
	return s
}

func (s *startRig) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.src.Start(ctx, s.out); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

// pass moves the clock minute by minute. While the source still looks for its first run it
// holds two timers, for that and for the interval; pass waits until both are set, so that
// no minute is lost.
func (s *startRig) pass(t *testing.T, d time.Duration, timers int) {
	t.Helper()
	for range int(d / time.Minute) {
		if !s.clock.WaitForTimers(timers, 5*time.Second) {
			t.Fatal("the source is not waiting")
		}
		s.clock.Advance(time.Minute)
	}
}

func (s *startRig) runs(t *testing.T, want uint64) {
	t.Helper()
	for range 1000 {
		if s.src.Stats().Runs >= want && s.src.Idle() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := s.src.Stats().Runs; n != want {
		t.Fatalf("%d runs, want %d", n, want)
	}
}

func (s *startRig) asked() []string {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	return slices.Clone(s.search.queries)
}

func TestNews_RunsSoonAfterTheHoldingsAreKnown(t *testing.T) {
	s := newStartRig(t)
	s.start(t)
	s.pass(t, 10*time.Minute, 2)
	if got := s.asked(); !slices.Equal(got, []string{"WATCH news|5"}) {
		t.Fatalf("before the holdings are known: %v, want the watch searched once", got)
	}
	if !s.clock.WaitForTimers(2, 5*time.Second) {
		t.Fatal("the source is not waiting")
	}
	s.known.Store(true)
	s.clock.Advance(time.Minute)
	s.runs(t, 2)
	want := []string{"WATCH news|5", "BTC news|5", "WATCH news|5"}
	if got := s.asked(); !slices.Equal(got, want) {
		t.Fatalf("a minute after the first snapshot: %v, want %v", got, want)
	}
	// From here on it is the interval again.
	s.pass(t, 175*time.Minute, 1)
	s.runs(t, 2)
	s.pass(t, 5*time.Minute, 1)
	s.runs(t, 3)
}

func TestNews_HoldingsNeverKnownKeepTheInterval(t *testing.T) {
	s := newStartRig(t)
	s.start(t)
	s.pass(t, 175*time.Minute, 2)
	s.runs(t, 1)
	s.pass(t, 5*time.Minute, 2)
	s.runs(t, 2)
}

// Holdings that become known at night wait for the owner's active hours, and no longer.
func TestNews_HoldingsKnownOutsideActiveHours(t *testing.T) {
	s := newStartRig(t)
	s.active.Store(false)
	s.start(t)
	s.pass(t, 5*time.Minute, 2)
	s.known.Store(true)
	s.pass(t, 5*time.Minute, 2)
	if got := s.asked(); len(got) != 0 {
		t.Fatalf("searched outside the active hours: %v", got)
	}
	if !s.clock.WaitForTimers(2, 5*time.Second) {
		t.Fatal("the source is not waiting")
	}
	s.active.Store(true)
	s.clock.Advance(time.Minute)
	s.runs(t, 1)
}
