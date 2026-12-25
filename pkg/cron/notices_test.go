package cron

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A missed job that could not be told of is told of at the next start, and not after that; one
// that was switched on again is not old news any more.
func TestStart_MissedJobIsOwedUntilTold(t *testing.T) {
	clock := newFakeClock(time.Date(2025, 6, 2, 9, 0, 0, 0, time.UTC))
	cs := storedSvc(t, clock, nil, atJob("old", clock.Now().Add(-3*time.Hour).UnixMilli()), atJob("again", clock.Now().Add(-3*time.Hour).UnixMilli()))
	start := func(cs *CronService, fail bool) (told map[string]bool) {
		t.Helper()
		cs.now = clock.Now
		cs.SetOptions(Options{MisfireGrace: time.Hour})
		told = map[string]bool{} // by job: whether it was said to be a second time
		cs.SetOnMissed(func(_ context.Context, j CronJob, again bool) error {
			told[j.ID] = again
			if fail {
				return errors.New("bus is full")
			}
			return nil
		})
		startOrFail(t, cs)
		waitFor(t, "the notices", cs.Idle)
		cs.Stop()
		return told
	}
	if told := start(cs, true); len(told) != 2 || told["old"] || told["again"] {
		t.Fatalf("first start: %v", told)
	}
	cs = NewCronService(cs.storePath, nil)
	j := cs.GetJob("again")
	late := clock.Now().Add(time.Hour).UnixMilli()
	j.Enabled, j.Schedule.AtMS = true, &late
	if err := cs.UpdateJob(j); err != nil {
		t.Fatal(err)
	}
	if told := start(cs, false); len(told) != 1 || !told["old"] {
		t.Fatalf("second start: %v", told)
	}
	if told := start(NewCronService(cs.storePath, nil), false); len(told) != 0 {
		t.Fatalf("third start: %v", told)
	}
}

// Start does not wait for what is said at it, Stop ends the wait of the one who says it, and
// nothing of a stopped service is written over the store of the next.
func TestStart_NoticesDoNotHoldAnything(t *testing.T) {
	clock := newFakeClock(time.Date(2025, 6, 2, 9, 0, 0, 0, time.UTC))
	cs := storedSvc(t, clock, nil, atJob("later", clock.Now().Add(time.Hour).UnixMilli()))
	cs.SetOptions(Options{StopTimeout: 5 * time.Second})
	var ended atomic.Bool
	began := make(chan struct{})
	cs.SetOnStarted(func(ctx context.Context) {
		close(began)
		<-ctx.Done()
		if err := cs.MarkCeilingNotified("later"); err != nil {
			t.Errorf("what was sent while the service stops is not recorded: %v", err)
		}
		ended.Store(true)
	})
	at := time.Now()
	startOrFail(t, cs)
	<-began
	if cs.Idle() {
		t.Error("idle while something is being said")
	}
	cs.Stop()
	if !ended.Load() || time.Since(at) > 4*time.Second {
		t.Fatalf("ended %v after %s", ended.Load(), time.Since(at))
	}
	if err := cs.MarkCeilingNotified("later"); err == nil {
		t.Error("a stopped service wrote the store")
	}
	if j := NewCronService(cs.storePath, nil).GetJob("later"); !j.State.NotifiedCeilingV1 {
		t.Error("the mark is lost")
	}
}
