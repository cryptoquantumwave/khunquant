package attention

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// digestAt asks for the digest at the given time.
func (e *env) digestAt(at time.Time) *Digest {
	e.t.Helper()
	e.clock.Set(at)
	dg, err := e.g.PendingDigest(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return dg
}

func keysOf(dg *Digest) string {
	if dg == nil {
		return ""
	}
	var ks []string
	for _, d := range dg.Items {
		ks = append(ks, d.Candidate.DedupKey)
	}
	return strings.Join(ks, " ")
}

// A decision whose message never went out (the process died with it in memory, or the outbox
// had stopped): the alert that made it is switched off, so the digest is the only one left to
// tell the owner. Only what the owner asked for is brought back.
func TestOwnerAlert_LostDecisionReachesTheDigest(t *testing.T) {
	e := newEnvMode(t, "live", digestCfg())
	e.digestAt(bkkAt(0, 12, 0)) // the day's digest is done
	e.decide(cand("alert", notice, ownerRequested))
	e.decide(cand("system", notice))
	e.mark(e.decide(cand("released", notice, ownerRequested)), false)
	e.send(cand("told", notice, ownerRequested))
	e.decide(cand("told later", notice, ownerRequested))
	e.clock.Add(time.Hour)
	e.send(cand("told later", notice, ownerRequested))

	dg := e.digestAt(bkkAt(1, 8, 0))
	if keysOf(dg) != "alert" {
		t.Fatalf("digest = %q, want the lost alert alone", keysOf(dg))
	}
	if _, body := RenderDigest(dg.Items); !strings.Contains(body, "title alert (delayed: raised at 12:00, could not be delivered on time)") {
		t.Fatalf("body = %q", body)
	}
	if err := e.g.CompleteDigest(context.Background(), dg, Delivery{Delivered: true}); err != nil {
		t.Fatal(err)
	}
	if dg := e.digestAt(bkkAt(2, 8, 0)); dg != nil {
		t.Fatalf("told again: %q", keysOf(dg))
	}
}

// A message that is still on its way is not lost.
func TestOwnerAlert_InFlightIsNotLost(t *testing.T) {
	e := newEnvMode(t, "live", digestCfg())
	e.clock.Set(bkkAt(0, 7, 55))
	e.decide(cand("alert", notice, ownerRequested))
	if dg := e.digestAt(bkkAt(0, 8, 0)); dg != nil {
		t.Fatalf("digest = %q", keysOf(dg))
	}
}

// With the digest switched off, an alert that could not be delivered still reaches the owner
// at digest time, and nothing else does.
func TestOwnerAlert_ReachesTheOwnerWithTheDigestOff(t *testing.T) {
	cfg := digestCfg()
	cfg.Digest = false
	e := newEnvMode(t, "live", cfg)
	expect(t, e.decide(cand("info", info)), proactive.DispDigest, ReasonInfoToDigest)
	if dg := e.digestAt(bkkAt(0, 12, 0)); dg != nil {
		t.Fatalf("digest = %q", keysOf(dg))
	}
	if err := e.g.DeferToDigest(context.Background(), e.decide(cand("alert", notice, ownerRequested))); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(e.digestAt(bkkAt(0, 12, 1))); got != "alert" {
		t.Fatalf("digest = %q", got)
	}
}

// With the digest off nothing in the queue was ever sent; what is a week old stays there.
func TestOwnerAlert_DigestOffDoesNotSendOldItems(t *testing.T) {
	cfg := digestCfg()
	cfg.Digest = false
	e := newEnvMode(t, "live", cfg)
	for _, k := range []string{"old", "recent"} {
		if err := e.g.DeferToDigest(context.Background(), e.decide(cand(k, notice, ownerRequested))); err != nil {
			t.Fatal(err)
		}
		e.clock.Add(8 * 24 * time.Hour)
	}
	if got := keysOf(e.digestAt(bkkAt(9, 12, 0))); got != "recent" {
		t.Fatalf("digest = %q, want the recent alert alone", got)
	}
}

// An alert the owner set is listed before the system's items of its severity, so that a long
// digest does not leave it among the "and N more".
func TestOwnerAlert_IsListedInALongDigest(t *testing.T) {
	var items []Decision
	for i := range 20 {
		c := cand(strings.Repeat("k", i+1), notice)
		c.Salience, c.Subject = 0.9, c.DedupKey
		items = append(items, Decision{ID: c.DedupKey, Candidate: c})
	}
	alert := cand("alert", notice, ownerRequested)
	alert.Salience = 0.5
	items = append(items, Decision{ID: "z", Candidate: alert, Reason: ReasonDeferred})
	if _, body := RenderDigest(items); !strings.Contains(body, "title alert") || !strings.Contains(body, "and 9 more") {
		t.Fatalf("body = %q", body)
	}
}

// What the owner heard, or has queued, from before they set the alert is no answer to it.
func TestOwnerAlert_ANoticeFromBeforeItWasSetIsNoRepeat(t *testing.T) {
	setAt := func(at time.Time) func(*proactive.Candidate) {
		return func(c *proactive.Candidate) { c.OwnerRequested, c.AskedAt = true, at }
	}
	for name, before := range map[string]func(*env){
		"delivered": func(e *env) { e.send(cand("k", notice)) },
		"in flight": func(e *env) { e.decide(cand("k", notice)) },
		"queued": func(e *env) {
			if err := e.g.DeferToDigest(context.Background(), e.decide(cand("k", notice))); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			first := e.clock.Now()
			before(e)
			e.clock.Add(5 * time.Minute)
			if d := e.decide(cand("k", notice, setAt(first))); d.Disposition != proactive.DispDrop || d.Unheard() {
				t.Fatalf("set at the time of the notice: %s/%s", d.Disposition, d.Reason)
			}
			expect(t, e.decide(cand("k", notice, setAt(first.Add(time.Minute)))), proactive.DispNotify, ReasonTemplate)
		})
	}
}

// More than a day later the time alone would be taken for the last one.
func TestDelayedNote_NamesTheDayWhenItIsOld(t *testing.T) {
	d := Decision{Reason: ReasonDeferred, At: bkkAt(0, 14, 5)}
	for _, c := range []struct {
		now  time.Time
		thai bool
		want string
	}{
		{bkkAt(1, 8, 0), false, "raised at 14:05,"},
		{bkkAt(3, 8, 0), false, "raised at 10 Mar 14:05,"},
		{bkkAt(3, 8, 0), true, "เกิดเมื่อ 10 มี.ค. 14:05 "},
	} {
		if got := delayedNote(d, c.now, c.thai); !strings.Contains(got, c.want) {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}
