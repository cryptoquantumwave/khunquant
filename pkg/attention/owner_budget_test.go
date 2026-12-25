package attention

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func (e *env) budget(n int) {
	e.prof.set(func(p *intent.Profile) { p.NotificationBudgetPerDay = n })
}

// The owner's case: the day's messages are used up, and the alert they set goes off.
func TestOwnerAlert_GoesOutWithTheBudgetUsedUp(t *testing.T) {
	for _, budget := range []int{0, 2} {
		e := newEnv(t)
		e.budget(budget)
		for i := range budget {
			expect(t, e.send(cand("sys"+strconv.Itoa(i), notice)), proactive.DispNotify, ReasonTemplate)
		}
		expect(t, e.send(cand("alert", notice, ownerRequested)), proactive.DispNotify, ReasonTemplate)
		expect(t, e.send(cand("alert2", notice, ownerRequested, composeLLM)), proactive.DispEscalate, ReasonComposeLLM)
		expect(t, e.decide(cand("later", notice)), proactive.DispDigest, ReasonBudget)
	}
}

func TestOwnerAlert_LeavesTheBudgetToTheSystemsNotices(t *testing.T) {
	e := newEnv(t)
	e.budget(1)
	for i := range 3 {
		e.send(cand("alert"+strconv.Itoa(i), notice, ownerRequested)) // delivered
	}
	e.decide(cand("in flight", notice, ownerRequested))
	if n, err := sendsTodayFor(t, e); err != nil || n != 0 {
		t.Fatalf("sends today = %d, %v; want 0", n, err)
	}
	expect(t, e.send(cand("sys", notice)), proactive.DispNotify, ReasonTemplate)
	expect(t, e.decide(cand("sys2", notice)), proactive.DispDigest, ReasonBudget)
}

// A message that also carries a notice of the system's own is one of the day's messages.
func TestOwnerAlert_AMixedMessageCosts(t *testing.T) {
	e := newObEnv(t) // 60 s window
	e.budget(1)
	e.submit(cand("alert", notice, ownerRequested))
	e.clock.Add(10 * time.Second)
	expect(t, e.submit(cand("sys", notice)), proactive.DispNotify, ReasonTemplate)
	if n, _ := sendsTodayFor(t, e.env); n != 1 {
		t.Fatalf("pending = %d, want 1", n)
	}
	// It is open and already paid for, so another notice may join it.
	e.clock.Add(10 * time.Second)
	expect(t, e.submit(cand("sys2", notice)), proactive.DispNotify, ReasonTemplate)
	e.tickAt(e.clock.Now().Add(time.Minute))
	if m := e.del.messages(); len(m) != 1 || len(m[0].Decisions) != 3 {
		t.Fatalf("messages = %+v", m)
	}
	if n, _ := sendsTodayFor(t, e.env); n != 1 {
		t.Fatalf("delivered = %d, want 1", n)
	}
}

// An owner's alert that waits for its window is not a way past a budget that is spent.
func TestOwnerAlert_IsNoRideForASystemNotice(t *testing.T) {
	e := newObEnv(t)
	e.budget(1)
	e.submit(cand("sys", notice))
	e.tickAt(e.clock.Now().Add(time.Minute))
	e.clock.Add(time.Minute)
	expect(t, e.submit(cand("alert", notice, ownerRequested)), proactive.DispNotify, ReasonTemplate)
	e.clock.Add(10 * time.Second)
	expect(t, e.submit(cand("sys2", notice)), proactive.DispDigest, ReasonBudget)
}

// The alert opens the message the outbox makes, so it decides where the next one starts.
func TestOwnerAlert_PendingMessagesAreCountedAsTheOutboxMakesThem(t *testing.T) {
	e := newObEnv(t)
	t0 := e.clock.Now()
	e.submit(cand("alert", notice, ownerRequested))
	for _, at := range []time.Duration{50 * time.Second, 70 * time.Second} {
		e.clock.Set(t0.Add(at))
		e.submit(cand("sys"+at.String(), notice))
	}
	if n, _ := sendsTodayFor(t, e.env); n != 2 {
		t.Fatalf("pending = %d, want 2: the first message closed at 60 s", n)
	}
}

// The guard against a badly set recurring alert: at most ownerAlertsPerDay messages a day
// from one alert, the last of them says so, and the digest gets one line about the rest.
func TestOwnerAlert_StormIsHeldAndToldOnce(t *testing.T) {
	for _, thai := range []bool{false, true} {
		e := newEnv(t)
		e.clock.Set(bkkAt(0, 7, 0))
		if thai {
			e.prof.set(func(p *intent.Profile) { p.Language = intent.LanguageThai })
		}
		fire := func(i int) Decision {
			e.clock.Add(2 * time.Minute)
			return e.send(cand("price_cross:b:btc:above:70k", notice, ownerRequested, func(c *proactive.Candidate) {
				c.DedupWindow, c.Title, c.Detail = time.Minute, "at "+strconv.Itoa(i), "Your note (set with the alert):"
			}))
		}
		told := 0
		for i := 1; i <= ownerAlertsPerDay; i++ {
			d := fire(i)
			expect(t, d, proactive.DispNotify, ReasonTemplate)
			if d.Candidate.Detail == "Your note (set with the alert):" {
				continue
			}
			told++
			want := lastAlertText(thai) + "\nYour note (set with the alert):"
			if i != ownerAlertsPerDay || d.Candidate.Detail != want {
				t.Fatalf("message %d: detail %q", i, d.Candidate.Detail)
			}
		}
		if told != 1 || !strings.Contains(lastAlertText(thai), strconv.Itoa(ownerAlertsPerDay)) {
			t.Fatalf("told %d times: %q", told, lastAlertText(thai))
		}
		expect(t, fire(0), proactive.DispDigest, ReasonOwnerAlertLimit)
		for range 50 {
			expect(t, fire(0), proactive.DispDrop, ReasonDedupQueued)
		}
		if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue`); n != 1 {
			t.Fatalf("%d digest items, want 1", n)
		}
		// Another alert is not affected, and this one speaks again the next day.
		expect(t, e.decide(cand("other", notice, ownerRequested)), proactive.DispNotify, ReasonTemplate)
		e.clock.Set(bkkAt(1, 9, 0))
		expect(t, e.decide(cand("price_cross:b:btc:above:71k", notice, ownerRequested, withTrigger("trig:price_cross:b:btc:above:70k"))),
			proactive.DispNotify, ReasonTemplate)
	}
}

// Every firing of a repeating reminder has a dedup key of its own; past the limit the digest
// still gets one line about it.
func TestOwnerAlert_StormOfAReminderIsOneDigestItem(t *testing.T) {
	e := newEnv(t)
	e.clock.Set(bkkAt(0, 7, 0))
	for i := range ownerAlertsPerDay + 30 {
		e.clock.Add(time.Minute)
		e.send(cand("time_at:r:"+strconv.Itoa(i), notice, ownerRequested, withTrigger("time_at:r")))
	}
	if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue`); n != 1 {
		t.Fatalf("%d digest items, want 1", n)
	}
	// Another reminder at its own limit is told of too.
	for i := range ownerAlertsPerDay + 5 {
		e.clock.Add(time.Minute)
		e.send(cand("time_at:s:"+strconv.Itoa(i), notice, ownerRequested, withTrigger("time_at:s")))
	}
	if n := e.count(`SELECT COUNT(*) FROM attention_digest_queue`); n != 2 {
		t.Fatalf("%d digest items, want 2", n)
	}
}

// A message that was not delivered is no message: it does not count towards the limit.
func TestOwnerAlert_FailedSendsDoNotCountTowardsTheLimit(t *testing.T) {
	e := newEnv(t)
	for i := range ownerAlertsPerDay + 5 {
		d := e.decide(cand("k"+strconv.Itoa(i), notice, ownerRequested, withTrigger("time_at:1")))
		expect(t, d, proactive.DispNotify, ReasonTemplate)
		e.mark(d, false)
	}
}
