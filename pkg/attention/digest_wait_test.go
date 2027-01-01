package attention

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

const digestSays = "Two small things since yesterday."

// waiting is a composer for a queued digest of two items. Each call for the digest runs the
// next of steps, and says digestSays once they are used up.
type waiting struct {
	mu     sync.Mutex
	steps  []func(ctx context.Context, m Message) (Message, error)
	calls  int
	limits []time.Duration // QueueWait, TurnDeadline and what was left of ctx, per digest call
}

func (w *waiting) Compose(ctx context.Context, m Message, _ []Item) (Message, error) {
	w.mu.Lock()
	if !m.Digest {
		w.mu.Unlock()
		m.Note = "One thing for you."
		return m, nil
	}
	at, _ := ctx.Deadline()
	w.limits = []time.Duration{m.QueueWait, m.TurnDeadline, time.Until(at)}
	var step func(context.Context, Message) (Message, error)
	if w.calls < len(w.steps) {
		step = w.steps[w.calls]
	}
	w.calls++
	w.mu.Unlock()
	if step != nil {
		return step(ctx, m)
	}
	m.Note = digestSays
	return m, nil
}

func (w *waiting) asked() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

func failWith(err error) func(context.Context, Message) (Message, error) {
	return func(_ context.Context, m Message) (Message, error) {
		return m, fmt.Errorf("compose: %w", err)
	}
}

// newDigestDue is an outbox whose digest of two items is due at the next tick.
func newDigestDue(t *testing.T, c Composer) *obEnv {
	t.Helper()
	e := newPrimed(t)
	e.queue("i1", "i2")
	e.ob.Composer = c
	e.clock.Set(bkkAt(1, 8, 0))
	return e
}

// run ticks every ten seconds of the fake clock, for d.
func (e *obEnv) run(d time.Duration) {
	e.t.Helper()
	for end := e.clock.Now().Add(d); e.clock.Now().Before(end); {
		e.clock.Add(10 * time.Second)
		e.tick()
	}
}

// oneDigest is the only digest sent, once it is known that no other follows.
func oneDigest(t *testing.T, e *obEnv) Message {
	t.Helper()
	e.run(25 * time.Minute)
	dgs := e.digests()
	if len(dgs) != 1 {
		t.Fatalf("%d digests sent", len(dgs))
	}
	if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue WHERE flushed_ms IS NULL`); n != 0 {
		t.Fatalf("%d items still queued", n)
	}
	return dgs[0]
}

func inWords(m Message) bool { return strings.HasPrefix(m.Body, digestSays) }

// The digest waits for a model that is taken for two minutes, and says it in the agent's words.
func TestDigestWait_ForATakenModelSlot(t *testing.T) {
	w := &waiting{}
	var e *obEnv
	w.steps = []func(context.Context, Message) (Message, error){func(_ context.Context, m Message) (Message, error) {
		e.clock.Add(2 * time.Minute)
		m.Note = digestSays
		return m, nil
	}}
	e = newDigestDue(t, w)
	e.tick()
	if w.limits[0] != proactive.DigestQueueWait || w.limits[1] != proactive.DigestTurnDeadline ||
		w.limits[2] > proactive.DigestVoiceTotal || w.limits[2] < proactive.DigestVoiceTotal-5*time.Second {
		t.Errorf("limits %v", w.limits)
	}
	if m := oneDigest(t, e); !inWords(m) || m.QueueWait != 0 || w.asked() != 1 {
		t.Errorf("asked %d: %+v", w.asked(), m)
	}
}

// A turn that never got the model, or did not end in time, is asked once more, and then code
// writes the digest. Any other failure is not asked again.
func TestDigestWait_ATurnThatGivesNoWords(t *testing.T) {
	busy, slow := failWith(proactive.ErrModelBusy), failWith(context.DeadlineExceeded)
	for name, tc := range map[string]struct {
		steps []func(context.Context, Message) (Message, error)
		calls int
		words bool
	}{
		"busy once":     {[]func(context.Context, Message) (Message, error){busy}, 2, true},
		"never free":    {[]func(context.Context, Message) (Message, error){busy, busy, busy}, 2, false},
		"hung":          {[]func(context.Context, Message) (Message, error){slow, slow, slow}, 2, false},
		"budget spent":  {[]func(context.Context, Message) (Message, error){failWith(proactive.ErrBudgetSpent)}, 1, false},
		"turn skipped":  {[]func(context.Context, Message) (Message, error){failWith(proactive.ErrTurnSkipped)}, 1, false},
		"model failed":  {[]func(context.Context, Message) (Message, error){failWith(fmt.Errorf("429"))}, 1, false},
		"gives way x3":  {[]func(context.Context, Message) (Message, error){failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay)}, 4, true},
		"gives way x99": {[]func(context.Context, Message) (Message, error){failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay), failWith(proactive.ErrGaveWay)}, 4, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := &waiting{steps: tc.steps}
			e := newDigestDue(t, w)
			e.tick()
			if m := oneDigest(t, e); inWords(m) != tc.words || w.asked() != tc.calls {
				t.Errorf("asked %d: %q", w.asked(), m.Body)
			}
		})
	}
}

// All tries fit in DigestVoiceTotal: a model that is busy for the whole queue wait is asked
// again with what is left, and the digest is out in time.
func TestDigestWait_EndsInsideItsTotal(t *testing.T) {
	w := &waiting{}
	var e *obEnv
	step := func(ctx context.Context, m Message) (Message, error) {
		e.clock.Add(w.limits[0])
		return failWith(proactive.ErrModelBusy)(ctx, m)
	}
	w.steps = []func(context.Context, Message) (Message, error){step, step, step}
	e = newDigestDue(t, w)
	began := e.clock.Now()
	e.tick()
	for len(e.digests()) == 0 && e.clock.Now().Before(began.Add(digestRetry)) {
		e.run(10 * time.Second)
	}
	// The second wait is no longer than what was left.
	if took := e.clock.Now().Sub(began); len(e.digests()) != 1 || took > proactive.DigestVoiceTotal+time.Minute {
		t.Fatalf("%d digests after %s, asked %d times", len(e.digests()), took, w.asked())
	}
	oneDigest(t, e)
}

// An alert that arrives while the digest waits is delivered without waiting for it, and the
// digest still comes in words later.
func TestDigestWait_AnAlertGoesFirst(t *testing.T) {
	for _, when := range []string{"while the digest is queued", "while it is asked for"} {
		t.Run(when, func(t *testing.T) {
			asked := make(chan struct{})
			w := &waiting{}
			if when == "while it is asked for" {
				w.steps = []func(context.Context, Message) (Message, error){func(ctx context.Context, m Message) (Message, error) {
					close(asked)
					<-ctx.Done() // a model slot that stays taken
					return m, ctx.Err()
				}}
			}
			e := newDigestDue(t, w)
			if when == "while the digest is queued" {
				e.tickAsync()
				e.accept(cand("a", warning))
				e.tickAsyncAt(bkkAt(1, 8, 2))
				e.startLanes()
			} else {
				e.startLanes()
				e.tickAsync()
				<-asked
				e.accept(cand("a", warning))
				e.tickAsyncAt(bkkAt(1, 8, 2))
			}
			waitUntil(t, "the alert", func() bool { return len(e.del.messages()) == 1 })
			e.waitIdle()
			if m := e.del.messages()[0]; m.Digest || !strings.HasPrefix(m.Body, "One thing for you.") {
				t.Fatalf("first message = %+v", m)
			}
			if !e.ob.Idle() {
				t.Error("a digest put aside until later is a timer, not work")
			}
			e.tickAsyncAt(bkkAt(1, 8, 3))
			waitUntil(t, "the digest", func() bool { return len(e.digests()) == 1 })
			e.tickAsyncAt(bkkAt(1, 8, 20))
			e.waitIdle()
			if m := e.digests(); len(m) != 1 || !inWords(m[0]) || len(e.del.messages()) != 2 {
				t.Fatalf("messages = %+v", e.del.messages())
			}
		})
	}
}

// Stopping sends a digest that waits, from the template and once.
func TestDigestWait_Stop(t *testing.T) {
	for _, when := range []string{"put aside", "asked for"} {
		t.Run(when, func(t *testing.T) {
			asked := make(chan struct{})
			w := &waiting{steps: []func(context.Context, Message) (Message, error){failWith(proactive.ErrModelBusy)}}
			if when == "asked for" {
				w.steps[0] = func(ctx context.Context, m Message) (Message, error) {
					close(asked)
					<-ctx.Done()
					return m, ctx.Err()
				}
			}
			e := newDigestDue(t, w)
			stop := e.startLanes()
			e.tickAsync()
			if when == "asked for" {
				<-asked
			} else {
				e.waitIdle()
			}
			stop()
			if m := e.digests(); len(m) != 1 || inWords(m[0]) || w.asked() != 1 {
				t.Fatalf("asked %d: %+v", w.asked(), m)
			}
			if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue WHERE flushed_ms IS NULL`); n != 0 {
				t.Fatalf("%d items still queued", n)
			}
		})
	}
}

// A process that dies while the digest waits leaves it queued: the next one sends it, once.
func TestDigestWait_ARestartDuringTheWait(t *testing.T) {
	e := newDigestDue(t, &waiting{steps: []func(context.Context, Message) (Message, error){failWith(proactive.ErrModelBusy)}})
	e.tick()
	if len(e.digests()) != 0 {
		t.Fatal("sent already")
	}
	e.ob = NewOutbox(e.g, e.del, time.Minute, e.clock.Now)
	e.ob.Composer = &waiting{}
	if m := oneDigest(t, e); !inWords(m) {
		t.Errorf("%q", m.Body)
	}
}

// Words about data that has changed while they were written are not sent as they are.
func TestDigestWait_TheDataChanged(t *testing.T) {
	c := caseOf(t, false, "one item")
	for name, changes := range map[string]int{"once": 1, "every time": 9} {
		t.Run(name, func(t *testing.T) {
			e := newObEnv(t)
			live, calls := c.live, 0
			e.ob.SetDataView(func() proactive.DataView { return live })
			e.ob.Composer = &voiceComposer{fn: func(_ context.Context, m Message) (Message, error) {
				if calls++; calls <= changes {
					live = proactive.DataView{}
					if calls%2 == 0 {
						live = c.live
					}
				}
				m.Note = "I have had no market data, so I may have missed a move."
				return m, nil
			}}
			dg := *c.dg
			e.ob.digestBusy = true
			if err := e.ob.sendDigest(context.Background(), &dg); err != nil {
				t.Fatal(err)
			}
			for range 30 {
				e.run(10 * time.Second)
			}
			m := e.del.messages()
			if len(m) != 1 || calls != 2 {
				t.Fatalf("asked %d, %d messages", calls, len(m))
			}
			if words := strings.HasPrefix(m[0].Body, "I have had"); words != (changes == 1) {
				t.Errorf("%q", m[0].Body)
			}
		})
	}
}

// A later look at data that has not changed leaves the words as good as they were.
func TestDigestWait_ALaterLookIsNoChange(t *testing.T) {
	for _, thai := range []bool{false, true} {
		c := caseOf(t, thai, "the owner's at eight")
		later := c.live
		later.States = slices.Clone(c.live.States)
		for i := range later.States {
			later.States[i].Seen = later.States[i].Seen.Add(7 * time.Minute)
		}
		_, before, _, _ := c.dg.write(c.live)
		_, after, _, _ := c.dg.write(later)
		if before == after {
			t.Fatalf("the case has no time of a last look:\n%s", before)
		}
		if !sameData(before, after) {
			t.Errorf("taken for a change:\n%s\n%s", before, after)
		}
		for i := range later.States {
			later.States[i].Health = proactive.DataOK
		}
		if _, ok, _, _ := c.dg.write(later); sameData(before, ok) {
			t.Errorf("a recovery was not seen:\n%s", ok)
		}
	}
}
