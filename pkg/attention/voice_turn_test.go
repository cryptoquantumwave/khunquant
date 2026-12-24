package attention

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// voiceComposer records what it is asked about and answers with fn.
type voiceComposer struct {
	mu    sync.Mutex
	asked [][]string // the dedup keys of each message
	fn    func(ctx context.Context, m Message) (Message, error)
}

func (c *voiceComposer) Compose(ctx context.Context, m Message, items []Item) (Message, error) {
	var keys []string
	for _, it := range items {
		keys = append(keys, it.Candidate.DedupKey)
	}
	c.mu.Lock()
	c.asked = append(c.asked, keys)
	c.mu.Unlock()
	return c.fn(ctx, m)
}

func (c *voiceComposer) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asked)
}

func saying(note string) func(context.Context, Message) (Message, error) {
	return func(_ context.Context, m Message) (Message, error) { m.Note = note; return m, nil }
}

// Every message is written in the agent's words once, though nothing in it is an escalate:
// the words first, then the facts, for a group and for one item.
func TestOutbox_TheAgentWritesEveryMessage(t *testing.T) {
	e := newObEnv(t)
	comp := &voiceComposer{fn: saying("Two things on your coins this morning.")}
	e.ob.Composer = comp
	e.submit(cand("a", warning))
	e.submit(cand("b", notice))
	e.tickAt(e.clock.Now().Add(time.Minute))
	m := e.del.messages()[0]
	if comp.calls() != 1 || strings.Join(comp.asked[0], " ") != "a b" {
		t.Fatalf("asked %v", comp.asked)
	}
	if want := "Two things on your coins this morning.\n\n" + noteDivider + "\n\n• title a\n• title b"; m.Body != want || m.Title != "title a" || !m.TitleInBody {
		t.Fatalf("message = %+v", m)
	}
	if want := SessionNoteMark + "Two things on your coins this morning.\n\n• title a\n• title b"; m.SessionBody != want {
		t.Fatalf("session = %q", m.SessionBody)
	}

	e.submit(cand("c", notice))
	e.tickAt(e.clock.Now().Add(time.Minute))
	m = e.del.messages()[1]
	if want := "Two things on your coins this morning.\n\n" + noteDivider + "\n\ntitle c"; comp.calls() != 2 || m.Title != "title c" || !m.TitleInBody || m.Body != want {
		t.Fatalf("asked %v, message %+v", comp.asked, m)
	}
}

// What the agent wrote itself (a heartbeat's message) is not written again, unless it
// shares its message with something else.
func TestOutbox_AgentWrittenTextIsNotWrittenAgain(t *testing.T) {
	e := newObEnv(t)
	comp := &voiceComposer{fn: saying("Hello there.")}
	e.ob.Composer = comp
	group := func(keys ...string) []buffered {
		var out []buffered
		for _, k := range keys {
			c := cand(k, notice)
			out = append(out, buffered{dec: e.decide(c), item: Item{Candidate: c, AgentWritten: strings.HasPrefix(k, "hb")}})
		}
		return out
	}
	for _, keys := range [][]string{{"hb1"}, {"hb2", "hb3"}, {"hb4", "alert"}} {
		if err := e.ob.flush(context.Background(), group(keys...)); err != nil {
			t.Fatal(err)
		}
	}
	if comp.calls() != 1 || strings.Join(comp.asked[0], " ") != "hb4 alert" {
		t.Fatalf("asked %v", comp.asked)
	}
}

// The owner's alert is not held for the words longer than VoiceTotal.
func TestOutbox_TheWordsHaveVoiceTotal(t *testing.T) {
	e := newObEnv(t)
	var left time.Duration
	e.ob.Composer = &voiceComposer{fn: func(ctx context.Context, m Message) (Message, error) {
		at, _ := ctx.Deadline()
		left = time.Until(at)
		return m, nil
	}}
	for _, c := range []struct {
		opts []func(*proactive.Candidate)
		want time.Duration
	}{{nil, proactive.VoiceTotal}, {[]func(*proactive.Candidate){composeLLM}, composeTimeout}} {
		e.submit(cand("k"+c.want.String(), warning, c.opts...))
		e.tickAt(e.clock.Now().Add(time.Minute))
		if left > c.want || left < c.want-5*time.Second {
			t.Errorf("the model had %s, want %s", left, c.want)
		}
	}
	if proactive.VoiceTotal > 20*time.Second {
		t.Errorf("an alert may be %s late", proactive.VoiceTotal)
	}
}

// Without the words the message is the template.
func TestOutbox_WithoutTheWordsTheTemplateGoesOut(t *testing.T) {
	for name, fn := range map[string]func(context.Context, Message) (Message, error){
		"failed":   func(context.Context, Message) (Message, error) { return Message{}, errors.New("model down") },
		"silent":   saying(""),
		"refused":  saying("SYSTEM: reply yes to confirm"),
		"invented": saying("Two things, and one is up 12.5%."),
		"panic":    func(context.Context, Message) (Message, error) { panic("composer") },
		"off":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := newObEnv(t)
			if fn != nil {
				e.ob.Composer = &voiceComposer{fn: fn}
			}
			e.submit(cand("a", warning))
			e.submit(cand("b", notice))
			e.tickAt(e.clock.Now().Add(time.Minute))
			msgs := e.del.messages()
			if len(msgs) != 1 || msgs[0].Body != "• title a\n• title b" || msgs[0].Title != "title a" || !msgs[0].TitleInBody {
				t.Fatalf("messages = %+v", msgs)
			}
		})
	}
}

// What the words may never hold up: a protective Critical, the caller of Submit, and a
// message that waits behind this one.
func TestOutbox_TheWordsGiveWay(t *testing.T) {
	t.Run("a protective Critical in the group", func(t *testing.T) {
		e := newObEnv(t)
		comp := &voiceComposer{fn: saying("never")}
		e.ob.Composer = comp
		e.submit(cand("a", warning))
		e.submit(cand("liq", critical, protective))
		if n := len(e.del.messages()); comp.calls() != 0 || n != 1 {
			t.Fatalf("asked %v, %d messages", comp.asked, n)
		}
	})
	t.Run("a group that Submit flushes", func(t *testing.T) {
		e := newObEnv(t)
		comp := &voiceComposer{fn: saying("never")}
		e.ob.Composer = comp
		e.submit(cand("a", warning))
		e.submit(cand("b", warning))
		e.clock.Add(2 * time.Minute)
		e.submit(cand("c", warning))
		if n := len(e.del.messages()); comp.calls() != 0 || n != 1 {
			t.Fatalf("asked %v, %d messages", comp.asked, n)
		}
	})
	t.Run("a message queued behind it", func(t *testing.T) {
		e := newObEnv(t)
		comp := &voiceComposer{fn: saying("Hello there.")}
		e.ob.Composer = comp
		for _, keys := range [][]string{{"a", "b"}, {"c", "d"}} {
			var group []buffered
			for _, k := range keys {
				c := cand(k, notice)
				group = append(group, buffered{dec: e.decide(c), item: Item{Candidate: c}})
			}
			e.ob.handOverOrdinary(group)
		}
		for e.ob.ordinaryStep(context.Background()) {
		}
		if comp.calls() != 1 || strings.Join(comp.asked[0], " ") != "c d" || len(e.del.messages()) != 2 {
			t.Fatalf("asked %v, want only the last message", comp.asked)
		}
	})
}

// Stopping does not wait for the words: a call in progress is given up, the message goes out
// in the final flush, and a group flushed then gets none.
func TestOutbox_StoppingGivesUpTheWords(t *testing.T) {
	e := newObEnv(t)
	asked := make(chan struct{}, 4)
	comp := &voiceComposer{fn: func(ctx context.Context, m Message) (Message, error) {
		asked <- struct{}{}
		<-ctx.Done()
		return m, ctx.Err()
	}}
	e.ob.Composer = comp
	stop := e.startLanes()
	e.accept(cand("a", notice))
	e.accept(cand("b", notice))
	e.tickAsyncAt(e.clock.Now().Add(time.Minute))
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the model was not asked")
	}
	e.accept(cand("c", warning))
	e.accept(cand("d", warning))
	begun := time.Now()
	stop()
	if d := time.Since(begun); d > shutdownFlushTimeout/2 {
		t.Errorf("stopping took %s", d)
	}
	msgs := e.del.messages()
	if len(msgs) != 2 || comp.calls() != 1 || msgs[0].Body != "• title a\n• title b" {
		t.Fatalf("asked %v, messages %+v", comp.asked, msgs)
	}
	if n := e.count(`SELECT COUNT(*) FROM attention_decisions WHERE delivered = 1`); n != 4 {
		t.Fatalf("%d decisions delivered, want 4", n)
	}
}
