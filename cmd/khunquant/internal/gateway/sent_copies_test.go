package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/notify/notifytest"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
)

const copyOwnerSession = "agent:main:telegram:direct:1001"

// copyRig is a real notify service over a recorded session store, and the copies the DCA
// gate hands to it.
type copyRig struct {
	copies *sentCopies
	svc    *notify.Service
	app    *notifytest.Appender
}

func newCopyRig(t *testing.T) *copyRig {
	t.Helper()
	cfg := config.DefaultConfig()
	withOwner("1001")(cfg)
	c := &copyRig{copies: &sentCopies{}, app: &notifytest.Appender{}}
	svc, err := notify.New(cfg, &notifytest.Sender{}, c.app, sqlitextest.Open(t), "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	c.svc = svc
	c.copies.attach(svc)
	return c
}

// written is what the sessions got, once the service has written everything: "key|text"
// for each, without the header line.
func (c *copyRig) written(t *testing.T) []string {
	t.Helper()
	waitUntil(t, "the session writes", c.svc.Idle)
	var out []string
	for _, a := range c.app.Appends() {
		_, body, _ := strings.Cut(a.Content, "\n")
		out = append(out, a.SessionKey+"|"+body)
	}
	return out
}

// assertCopied: every message the owner was sent is in the owner's session once, as sent.
func (c *copyRig) assertCopied(t *testing.T, sent []string, want int) {
	t.Helper()
	got := c.written(t)
	if len(sent) != want || len(got) != want {
		t.Fatalf("sent %q, written %q, want %d of each", sent, got, want)
	}
	for i := range sent {
		if got[i] != copyOwnerSession+"|"+sent[i] {
			t.Errorf("written %q, sent %q", got[i], sent[i])
		}
	}
}

// Each kind of message about a plan is written into the owner's session once.
func TestDCACopies_EveryMessageAboutAPlan(t *testing.T) {
	for name, tc := range map[string]struct {
		max  int
		set  func(*testing.T, *quietRig)
		want string
	}{
		"receipt of a capped plan":    {1, nil, "Execution 1 of 1"},
		"receipt of an uncapped plan": {0, nil, "sold 12.5 SUI"},
		"no order": {2, func(t *testing.T, r *quietRig) { r.uses(t, deadModel{r.model}) },
			"no order was placed"},
		"turned off": {1, func(t *testing.T, r *quietRig) {
			r.planSQL(t, fmt.Sprintf(`UPDATE dca_plans SET enabled = 0, fail_streak = %d, off_notice = 'InsufficientFunds'`, dca.FailedAttemptsLimit))
		}, "turned itself off"},
		"run that did not finish": {2, func(t *testing.T, r *quietRig) {
			r.planSQL(t, fmt.Sprintf(`INSERT INTO dca_claims (plan_id, claimed_ms, state) VALUES (1, %d, 'open')`, r.now.AddDate(0, 0, -1).UnixMilli()))
			r.planSQL(t, `UPDATE dca_plans SET enabled = 0`)
		}, "did not finish"},
		"order that was not recorded": {0, func(t *testing.T, r *quietRig) {
			r.planSQL(t, `CREATE TRIGGER no_rows BEFORE INSERT ON dca_executions BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
		}, "could not be recorded"},
	} {
		t.Run(name, func(t *testing.T) {
			r, c := newQuietRigOf(t, "copies", tc.max), newCopyRig(t)
			r.job.Payload.To, r.deps.copies = "1001", c.copies
			if tc.set != nil {
				tc.set(t, r)
			}
			r.check()
			if tc.max > 0 { // without a cap the next check is another order
				r.check()
			}
			c.assertCopied(t, r.sink.texts, 1)
			if !strings.Contains(r.sink.texts[0], tc.want) {
				t.Errorf("not the message under test: %q", r.sink.texts[0])
			}
		})
	}

	t.Run("plan not linked to its schedule", func(t *testing.T) {
		r, c := newReceiptRig(t, "copies", 1), newCopyRig(t)
		r.job.Payload.To = "1001"
		forgetNotice(t, r.job.ID)
		for range 2 {
			notifyDCAJobNotPlanOwned(r.sink, c.copies, nil, r.job, notPlanOwned(1, "once"))
		}
		c.assertCopied(t, r.sink.texts, 1)
	})
}

func (r *receiptRig) planSQL(t *testing.T, q string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(r.dir, "memory", "dca", "dca.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// Nothing is written while the publish fails, and one copy once it went through.
func TestDCACopies_NotWhileThePublishFails(t *testing.T) {
	r, c := newReceiptRig(t, "copies-retry", 1), newCopyRig(t)
	r.job.Payload.To, r.copies = "1001", c.copies
	r.sink.fail = true
	r.tick(false)
	r.tick(false)
	c.assertCopied(t, r.sink.texts, 0)
	r.sink.fail = false
	r.tick(false)
	r.tick(false)
	c.assertCopied(t, r.sink.texts, 1)

	n := newQuietRig(t, "copies-retry")
	n.uses(t, deadModel{n.model})
	n.job.Payload.To, n.deps.copies, n.sink.fail = "1001", c.copies, true
	n.check()
	if got := c.written(t); len(got) != 1 {
		t.Errorf("written %q after a failed notice", got)
	}
}

// A receipt that was sent and could not be marked so is sent again, and is still written
// once. The next receipt is written.
func TestDCACopies_OnceForAMessageSentAgain(t *testing.T) {
	r, c := newReceiptRig(t, "copies-mark", 0), newCopyRig(t)
	r.job.Payload.To, r.copies = "1001", c.copies
	r.planSQL(t, `CREATE TRIGGER keep BEFORE UPDATE OF receipt ON dca_executions WHEN NEW.receipt = '' BEGIN SELECT RAISE(ABORT, 'locked'); END`)
	r.venue.orderErr = nil
	r.tick(false)
	first := append([]string(nil), r.sink.texts...)
	if len(first) != 1 {
		t.Fatalf("sent %q", first)
	}
	r.cron = nil // only the report of the next ticks
	r.tick(false)
	r.tick(false)
	if n := len(r.sink.texts); n != 3 {
		t.Fatalf("the unmarked receipt was sent %d times, want 3: %q", n, r.sink.texts)
	}
	if got := c.written(t); len(got) != 1 || got[0] != copyOwnerSession+"|"+first[0] {
		t.Fatalf("written %q", got)
	}
	r.planSQL(t, `DROP TRIGGER keep`)
	r.tick(false)
	if got := c.written(t); len(got) != 1 {
		t.Fatalf("written again once it could be marked: %q", got)
	}
	if len(c.copies.unmarked) != 0 {
		t.Errorf("still remembered: %v", c.copies.unmarked)
	}
}

// A plan that reports to a group, or to somebody else, writes into no session: not the
// owner's, and not that chat's.
func TestDCACopies_NoSessionOfAnotherChat(t *testing.T) {
	for _, chat := range []string{"-100777", "2002"} {
		r, c := newReceiptRig(t, "copies-group", 1), newCopyRig(t)
		r.job.Payload.To, r.copies = chat, c.copies
		r.tick(false)
		if got := c.written(t); len(r.sink.texts) != 1 || len(got) != 0 {
			t.Errorf("chat %s: sent %q, written %q", chat, r.sink.texts, got)
		}
	}
}

// Jobs run before the notify service is built and after it stopped. What they send then is
// written by the next service, and forgotten when the generation has none.
func TestSentCopies_AcrossGenerations(t *testing.T) {
	c := newCopyRig(t)
	early := &sentCopies{}
	early.add("", "telegram", "1001", "sent before the service")
	early.attach(c.svc)
	early.detach()
	early.add("", "telegram", "1001", "sent between two services")
	early.attach(c.svc)
	early.detach()
	early.add("", "telegram", "1001", "sent before a generation without one")
	early.attach(nil)
	early.add("", "telegram", "1001", "sent in a generation without one")
	early.attach(c.svc)
	early.detach()
	for i := range maxWaitingCopies + 5 {
		early.add("", "telegram", "1001", fmt.Sprint(i))
	}
	if n := len(early.waiting); n != maxWaitingCopies {
		t.Errorf("%d wait, want at most %d", n, maxWaitingCopies)
	}
	if got := c.written(t); len(got) != 2 {
		t.Fatalf("written %q", got)
	}
	var none *sentCopies
	none.add("k", "telegram", "1001", "x")
	none.settled("k")
	none.detach()
}

// The assembled gateway: what the gate hands over reaches the agent's own session store,
// over a reload too, and with proactive off nothing is written or kept.
func TestSentCopies_InTheAssembledGateway(t *testing.T) {
	f := newAssemblyFixture(t, withOwner("1001"))
	history := func() string {
		var b strings.Builder
		for _, m := range f.al.GetRegistry().GetDefaultAgent().Sessions.GetHistory(copyOwnerSession) {
			b.WriteString(m.Role + ":" + m.Content + "\n")
		}
		return b.String()
	}
	f.shared.copies.add("", "telegram", "1001", "DCA plan 1: bought one")
	waitUntil(t, "the first copy", func() bool { return strings.Contains(history(), "bought one") })

	f.duringReload = func() { f.shared.copies.add("", "telegram", "1001", "DCA plan 1: bought two") }
	if err := f.reload(withOwner("1001")); err != nil {
		t.Fatal(err)
	}
	f.duringReload = nil
	waitUntil(t, "the copy of a message sent during the reload", func() bool { return strings.Contains(history(), "bought two") })
	if n := strings.Count(history(), "assistant:[proactive"); n != 2 {
		t.Errorf("history: %q", history())
	}

	if err := f.reload(nil); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.shared.copies.add("", "telegram", "1001", "DCA plan 1: bought three")
	if len(f.shared.copies.waiting) != 0 || !f.shared.copies.off {
		t.Error("a gateway with proactive off keeps copies for later")
	}
}
