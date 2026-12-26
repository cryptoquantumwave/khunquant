package agent

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// These tests are the one-slot case seen live: a heartbeat sweep wakes the model
// for minutes (several iterations), and the model's note on an escalated alert,
// submitted a minute later, has to get the slot. The scheduler never interrupts a
// running job, so the sweep stands down itself between two model calls; the
// note's deadline starts when its turn does, not while it queued.

// sweepRig is a one-slot loop whose provider answers a sweep turn with a tool call
// on every call but the last, so a sweep has several iterations, and a compose turn
// with a respond_proactive note.
type sweepRig struct {
	al    *AgentLoop
	sched *cognition.Scheduler
	prov  *routedProvider

	firstSweepCall *signal // the sweep's first model call is in flight
	releaseFirst   *signal // lets that call return its tool call
	toolRuns       atomic.Int32
	composeEnds    atomic.Int64 // unix nanos: the deadline the compose turn's model call runs under

	mu    sync.Mutex
	order []string // the turns whose model calls began, in order, other than the sweep's
}

func (r *sweepRig) note(s string) {
	r.mu.Lock()
	r.order = append(r.order, s)
	r.mu.Unlock()
}

func (r *sweepRig) started() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

const (
	sweepToken   = "SWEEP_TOKEN"
	composeToken = "COMPOSE_TOKEN"
)

func newSweepRig(t *testing.T, sweepCalls int) *sweepRig {
	t.Helper()
	r := &sweepRig{firstSweepCall: newSignal(), releaseFirst: newSignal()}
	r.prov = newRoutedProvider().
		on(sweepToken, func(ctx context.Context, call int, _ []providers.Message) (*providers.LLMResponse, error) {
			if call == 1 {
				r.firstSweepCall.fire()
				select {
				case <-r.releaseFirst.fired():
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if call < sweepCalls {
				return toolCallResponse(tools.NameGetTicker, map[string]any{})
			}
			return textResponse("HEARTBEAT_OK")
		}).
		on(composeToken, func(ctx context.Context, call int, _ []providers.Message) (*providers.LLMResponse, error) {
			if call == 1 {
				r.note("compose")
				if d, ok := ctx.Deadline(); ok {
					r.composeEnds.Store(d.UnixNano())
				}
				return toolCallResponse(tools.NameRespondProactive, map[string]any{
					"decision": "notify", "severity": "warning", "text": "Drawdown crossed the 30-day tier.",
					"dedup_key": "dd:30d", "candidate_ids": []any{"c1"},
				})
			}
			return textResponse("done")
		}).
		on("USER_TOKEN", func(context.Context, int, []providers.Message) (*providers.LLMResponse, error) {
			r.note("user")
			return textResponse("user reply")
		})
	r.al, r.sched, _ = scheduledOwnerLoop(t, r.prov, cogCfg(1))
	readTool(r.al, tools.NameGetTicker, func(context.Context) *tools.ToolResult {
		r.toolRuns.Add(1)
		return tools.SilentResult("tick")
	})
	return r
}

type turnOutcome struct {
	res ProactiveTurnResult
	err error
}

func (r *sweepRig) runSweep() <-chan turnOutcome {
	ch := make(chan turnOutcome, 1)
	go func() {
		res, err := r.al.RunProactiveTurn(context.Background(), ProactiveTurnRequest{
			Kind: proactive.TurnHeartbeatLegacy, Prompt: sweepToken, Deadline: 30 * time.Second,
			Tools: []string{AllProactiveTools},
		})
		ch <- turnOutcome{res, err}
	}()
	return ch
}

func (r *sweepRig) runCompose(deadline time.Duration) <-chan turnOutcome {
	ch := make(chan turnOutcome, 1)
	go func() {
		res, err := r.al.RunProactiveTurn(context.Background(), ProactiveTurnRequest{
			Kind: proactive.TurnProactive, Prompt: composeToken, Deadline: deadline,
			Candidates: []proactive.Candidate{cand("c1", proactive.SeverityWarning, false)},
		})
		ch <- turnOutcome{res, err}
	}()
	return ch
}

func receive(t *testing.T, what string, ch <-chan turnOutcome) turnOutcome {
	t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(testWait):
		t.Fatalf("timed out waiting for %s", what)
		return turnOutcome{}
	}
}

func queuedAt(sched *cognition.Scheduler, priority string) int { return sched.Stats().Queued[priority] }

// The scenario of the live miss, shortened: the sweep holds the only slot with a
// model call in flight, the compose turn queues behind it, and gets the slot and writes
// its note, because the sweep stands down after the call in flight. Its deadline is the
// whole of it from the moment it starts: nothing of it went on the wait in the queue.
func TestComposeTurn_NotStarvedBySweep(t *testing.T) {
	r := newSweepRig(t, 4)
	sweep := r.runSweep()
	r.firstSweepCall.wait(t, "the sweep's first model call")

	const deadline = 30 * time.Second // roomy: how fast the turn runs is not the question
	compose := r.runCompose(deadline)
	waitUntil(t, "the compose job to queue", func() bool { return queuedAt(r.sched, "proactive") == 1 })
	if got := r.prov.callCount(sweepToken); got != 1 {
		t.Fatalf("sweep model calls = %d while waiting, want 1 (a call in flight is never cut)", got)
	}

	released := time.Now()
	r.releaseFirst.fire() // the call in flight returns its tool call
	c := receive(t, "the compose turn", compose)
	if c.err != nil {
		t.Fatalf("compose turn: %v", c.err)
	}
	if len(c.res.Decisions) != 1 || c.res.Decisions[0].Text != "Drawdown crossed the 30-day tier." {
		t.Fatalf("compose decisions = %+v, want the model's note", c.res.Decisions)
	}
	if ends := time.Unix(0, r.composeEnds.Load()); ends.Before(released.Add(deadline)) {
		t.Errorf("the compose turn could run until %s after the slot was free, want its whole %s: the deadline must start when it starts, not while it queued",
			ends.Sub(released), deadline)
	}

	s := receive(t, "the sweep", sweep)
	if !errors.Is(s.err, proactive.ErrTurnYielded) {
		t.Errorf("sweep err = %v, want ErrTurnYielded in the chain (the log must not blame the budget)", s.err)
	}
	if !errors.Is(s.err, proactive.ErrTurnSkipped) {
		t.Errorf("sweep err = %v, want ErrTurnSkipped: it stood down and keeps its mark", s.err)
	}
	if got := r.prov.callCount(sweepToken); got != 1 {
		t.Errorf("sweep model calls = %d, want 1: it must stand down before the next call, not after it", got)
	}
	if got := r.toolRuns.Load(); got != 1 {
		t.Errorf("sweep tool runs = %d, want 1: the tool call of the finished model call still got its result", got)
	}
	waitUntil(t, "the scheduler to be idle", func() bool { return r.sched.Pending() == 0 })
}

// A wait in the queue that outlasts the compose turn's own deadline does not end the turn.
// What it does with so short a deadline once it runs is not asked here.
func TestComposeTurn_QueuesPastItsOwnDeadline(t *testing.T) {
	r := newSweepRig(t, 4)
	sweep := r.runSweep()
	r.firstSweepCall.wait(t, "the sweep's first model call")
	const deadline = 50 * time.Millisecond
	compose := r.runCompose(deadline)
	waitUntil(t, "the compose job to queue", func() bool { return queuedAt(r.sched, "proactive") == 1 })
	select {
	case o := <-compose:
		t.Errorf("the compose turn ended while it was still queued: %+v", o)
	case <-time.After(5 * deadline):
	}
	r.releaseFirst.fire()
	receive(t, "the sweep", sweep)
	waitUntil(t, "the scheduler to be idle", func() bool { return r.sched.Pending() == 0 })
}

// With no compose turn waiting, nothing changes for a sweep: it runs to the end.
func TestSweep_RunsToTheEndWhenNothingWaits(t *testing.T) {
	r := newSweepRig(t, 3)
	r.releaseFirst.fire()
	o := receive(t, "the sweep", r.runSweep())
	if o.err != nil {
		t.Fatalf("sweep: %v", o.err)
	}
	if got, runs := r.prov.callCount(sweepToken), r.toolRuns.Load(); got != 3 || runs != 2 {
		t.Errorf("sweep made %d model calls and %d tool runs, want 3 and 2", got, runs)
	}
}

// A user turn is not made slower: it waits behind a running sweep exactly as it
// did (the sweep does not stand down for it, so its work is not thrown away), and
// when a compose turn is queued too it still goes first by priority.
func TestUserTurn_NotDelayedBySweepYield(t *testing.T) {
	t.Run("alone it waits for the sweep to finish, as before", func(t *testing.T) {
		r := newSweepRig(t, 3)
		sweep := r.runSweep()
		r.firstSweepCall.wait(t, "the sweep's first model call")
		user := make(chan error, 1)
		go func() { _, err := r.al.ProcessDirect(context.Background(), "USER_TOKEN", "cli:user"); user <- err }()
		waitUntil(t, "the user job to queue", func() bool { return queuedAt(r.sched, "user") == 1 })
		r.releaseFirst.fire()
		if o := receive(t, "the sweep", sweep); o.err != nil {
			t.Fatalf("sweep: %v (a user turn must not make it stand down)", o.err)
		}
		if got := r.prov.callCount(sweepToken); got != 3 {
			t.Errorf("sweep made %d model calls, want all 3", got)
		}
		select {
		case err := <-user:
			if err != nil {
				t.Fatalf("user turn: %v", err)
			}
		case <-time.After(testWait):
			t.Fatal("the user turn never ran")
		}
	})

	t.Run("with a compose turn queued too it still goes first", func(t *testing.T) {
		r := newSweepRig(t, 3)
		sweep := r.runSweep()
		r.firstSweepCall.wait(t, "the sweep's first model call")
		compose := r.runCompose(20 * time.Second)
		waitUntil(t, "the compose job to queue", func() bool { return queuedAt(r.sched, "proactive") == 1 })
		userDone := make(chan struct{})
		go func() {
			r.al.ProcessDirect(context.Background(), "USER_TOKEN", "cli:user") //nolint:errcheck // the order is what is asserted
			close(userDone)
		}()
		waitUntil(t, "the user job to queue", func() bool { return queuedAt(r.sched, "user") == 1 })
		r.releaseFirst.fire()
		<-userDone
		if o := receive(t, "the compose turn", compose); o.err != nil {
			t.Fatalf("compose: %v", o.err)
		}
		receive(t, "the sweep", sweep)
		if got := r.started(); len(got) != 2 || got[0] != "user" || got[1] != "compose" {
			t.Errorf("model calls began in order %v, want the user turn before the compose turn", got)
		}
	})
}

// A compose turn that cannot get the slot within its bound is dropped unrun: the
// error says so (the composer then sends its template), the model is never asked,
// and no job is left queued to run later.
func TestComposeTurn_GivesUpAfterTheQueueWait(t *testing.T) {
	old := proactiveQueueWait
	proactiveQueueWait = 120 * time.Millisecond
	t.Cleanup(func() { proactiveQueueWait = old })

	holding, release := newSignal(), newSignal()
	prov := newRoutedProvider().
		on("HOLD", func(ctx context.Context, _ int, _ []providers.Message) (*providers.LLMResponse, error) {
			holding.fire()
			select {
			case <-release.fired():
				return textResponse("held")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).
		on(composeToken, func(context.Context, int, []providers.Message) (*providers.LLMResponse, error) {
			return textResponse("HEARTBEAT_OK")
		})
	al, sched, _ := scheduledOwnerLoop(t, prov, cogCfg(1))
	defer release.fire()
	go al.ProcessDirect(context.Background(), "HOLD", "cli:hold") //nolint:errcheck // released at cleanup
	holding.wait(t, "the user turn to hold the worker")

	start := time.Now()
	_, err := al.RunProactiveTurn(context.Background(), ProactiveTurnRequest{
		Kind: proactive.TurnProactive, Prompt: composeToken, Deadline: 20 * time.Second,
		Candidates: []proactive.Candidate{cand("c1", proactive.SeverityWarning, false)},
	})
	if !errors.Is(err, cognition.ErrQueueWait) {
		t.Fatalf("err = %v, want ErrQueueWait", err)
	}
	if errors.Is(err, proactive.ErrTurnSkipped) {
		t.Errorf("a missed slot is a failure the composer logs, not a budget skip: %v", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 3*time.Second {
		t.Errorf("gave up after %s, want about the 120ms bound", d)
	}
	if got := queuedAt(sched, "proactive"); got != 0 {
		t.Errorf("%d proactive job(s) still queued after the caller gave up", got)
	}
	release.fire()
	waitUntil(t, "the scheduler to be idle", func() bool { return sched.Pending() == 0 })
	if n := prov.callCount(composeToken); n != 0 {
		t.Errorf("the model was called %d time(s) for a compose turn that was dropped unrun", n)
	}
}

// The caller's own context (the outbox's composeTimeout) still bounds the wait and
// the turn together, whatever the queue wait is: the lease arithmetic rests on it.
func TestComposeTurn_CallersContextBoundsWaitAndRunTogether(t *testing.T) {
	holding, release := newSignal(), newSignal()
	prov := newRoutedProvider().
		on("HOLD", func(ctx context.Context, _ int, _ []providers.Message) (*providers.LLMResponse, error) {
			holding.fire()
			select {
			case <-release.fired():
				return textResponse("held")
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).
		on(composeToken, func(context.Context, int, []providers.Message) (*providers.LLMResponse, error) {
			return textResponse("HEARTBEAT_OK")
		})
	al, sched, _ := scheduledOwnerLoop(t, prov, cogCfg(1))
	defer release.fire()
	go al.ProcessDirect(context.Background(), "HOLD", "cli:hold") //nolint:errcheck // released at cleanup
	holding.wait(t, "the user turn to hold the worker")

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := al.RunProactiveTurn(ctx, ProactiveTurnRequest{
		Kind: proactive.TurnProactive, Prompt: composeToken,
		Candidates: []proactive.Candidate{cand("c1", proactive.SeverityWarning, false)},
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline (the queue wait is %s)", err, proactiveQueueWait)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("returned after %s, want about the caller's 150ms", d)
	}
	release.fire()
	waitUntil(t, "the scheduler to be idle", func() bool { return sched.Pending() == 0 })
	if n := prov.callCount(composeToken); n != 0 {
		t.Errorf("the model was called %d time(s) for a compose turn whose caller gave up", n)
	}
}

// The agent's bounds are the figures pkg/proactive shares with the outbox.
func TestComposeBounds_AreTheAgentsFigures(t *testing.T) {
	if proactiveQueueWait != proactive.ComposeQueueWait || DefaultProactiveDeadline != proactive.DefaultTurnDeadline {
		t.Fatalf("agent bounds %s + %s differ from pkg/proactive's %s + %s",
			proactiveQueueWait, DefaultProactiveDeadline, proactive.ComposeQueueWait, proactive.DefaultTurnDeadline)
	}
}
