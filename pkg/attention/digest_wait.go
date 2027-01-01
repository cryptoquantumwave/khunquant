package attention

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// How the daily digest gets its words and is sent.
//
// A digest is not urgent, so it waits for them far longer than another message: for the
// model slot (proactive.DigestQueueWait) and then for the turn (proactive.DigestTurnDeadline).
// Nothing may wait for it in turn. As soon as a message is queued behind it on the ordinary
// lane, or anything else wants the Composer, it gives up its wait or its turn, is put aside
// (Outbox.parked) and is asked for again later. A turn that never got the model or ran out
// of time is also asked once more. All tries fit in proactive.DigestVoiceTotal, after which
// code writes the digest. The digest is put aside in memory: a process that dies then leaves
// it queued, and it is handed out again after digestRetry.

const (
	// maxDigestGaveWay is how often a digest gives way and is asked for again.
	maxDigestGaveWay = 3
	// maxDigestAgain is how often it is asked for again because the turn never got the
	// model, ran out of time, or wrote of data that has changed since.
	maxDigestAgain = 1
	// digestAgainAfter is the least time a digest is put aside.
	digestAgainAfter = 30 * time.Second
)

// digestWait is how far a digest handed out has got with its words.
type digestWait struct {
	began, next    time.Time
	gaveWay, again int
	why            wording.Reason // why it was last put aside
	id             string         // the intervention ID, the same at every try
}

// queuedBehindLocked ends the wait of a digest for its words: something has been queued
// behind it. The caller holds o.mu.
func (o *Outbox) queuedBehindLocked() {
	if o.yield != nil {
		o.yield(proactive.ErrGaveWay)
	}
}

// parkedDueLocked reports whether the digest put aside is to be taken up again: its time
// has come and nothing else is about to be said, or it has waited all it may. The caller
// holds o.mu.
func (o *Outbox) parkedDueLocked(now time.Time) bool {
	w := o.parked.wait
	if now.Sub(w.began) >= proactive.DigestVoiceTotal {
		return true
	}
	return !now.Before(w.next) && len(o.buf) == 0 && len(o.hand.ord) == 0
}

// resumeDigest takes up a digest put aside, once it is due.
func (o *Outbox) resumeDigest(ctx context.Context, now time.Time, handOver bool) error {
	o.mu.Lock()
	if o.parked == nil || !o.parkedDueLocked(now) {
		o.mu.Unlock()
		return nil
	}
	dg := o.parked
	o.parked = nil
	if handOver {
		o.hand.ord = append(o.hand.ord, laneJob{digest: dg})
		signal(o.hand.ordWake)
		o.mu.Unlock()
		return nil
	}
	o.mu.Unlock()
	return o.sendDigest(ctx, dg)
}

// park puts dg aside to be asked for again, and reports whether it did: not when the
// outbox is stopping, and not when it has been put aside often enough for this cause.
func (o *Outbox) park(dg *Digest, count *int, most int, why wording.Reason, cause string) bool {
	now := o.clock()
	w := &dg.wait
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.closing.Err() != nil || *count >= most || now.Sub(w.began) >= proactive.DigestVoiceTotal-proactive.VoiceTotal {
		return false
	}
	*count++
	w.why, w.next = why, now.Add(digestAgainAfter)
	o.parked = dg
	logger.InfoCF("attention", "the digest waits for the agent's words",
		map[string]any{"intervention_id": w.id, "cause": cause})
	return true
}

// digestInWords has the agent write m, the digest dg as w was made of it, when the digest
// is the agent's to write. A digest handed out again after a send that failed is written by
// code: once it has its answer the day's model is not asked again. parked says that there
// is nothing to send yet.
//
// Whose words it is in is the setting of the digest. What is in it of a kind the owner gave
// to the template stays unknown to the agent, as text from outside does.
func (o *Outbox) digestInWords(ctx context.Context, m Message, dg *Digest, w digestWords) (out Message, composed, parked bool) {
	if !o.Desk.AgentWrites(wording.Digest) {
		return m, false, false
	}
	if w.own != "" { // the agent has written it already: no model is asked
		m.agentKinds = []wording.Kind{wording.Digest}
		return w.leadOwn(m), false, false
	}
	for i := range w.items {
		if it := &w.items[i]; !o.Desk.AgentWrites(wording.Kind(it.Candidate.TriggerID)) {
			it.Candidate.Trust, it.Say = proactive.TrustUntrusted, nil
		}
	}
	template := func(why wording.Reason) (Message, bool, bool) {
		sayTemplate(m.InterventionID, why)
		m.agentKinds, m.byTemplate = []wording.Kind{wording.Digest}, why
		return m, false, false
	}
	o.mu.Lock()
	asked := o.digestAsked == dg.Day && dg.wait.began.IsZero()
	o.mu.Unlock()
	switch {
	case o.Composer == nil:
		return template(wording.ReasonOff)
	case o.Desk.Obstacle() != "":
		return template(o.Desk.Obstacle())
	case len(w.items) == 0:
		return template(wording.ReasonUnsuitable)
	case asked:
		return template(wording.ReasonAtOnce)
	}

	now := o.clock()
	if dg.wait.began.IsZero() {
		dg.wait.began = now
		logger.InfoCF("attention", "asking the agent to write the digest; it is not urgent and may wait for the model",
			map[string]any{"intervention_id": m.InterventionID, "up_to": proactive.DigestVoiceTotal.String()})
	}
	left := proactive.DigestVoiceTotal - now.Sub(dg.wait.began)
	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(o.closing, func() { cancel(context.Canceled) })
	defer stop()

	o.mu.Lock()
	closed, behind := o.closed || o.closing.Err() != nil, len(o.hand.ord) > 0
	ask := !closed && !behind && left >= proactive.VoiceTotal
	if ask {
		o.yield = cancel
	}
	o.mu.Unlock()
	if !ask {
		if behind && o.park(dg, &dg.wait.gaveWay, maxDigestGaveWay, wording.ReasonBusy, "a message is queued behind it") {
			return m, false, true
		}
		why := dg.wait.why
		if why == "" {
			why = wording.ReasonBusy
		}
		o.setDigestAsked(dg.Day)
		return template(why)
	}

	patient := m
	patient.QueueWait, patient.TurnDeadline = min(proactive.DigestQueueWait, left), proactive.DigestTurnDeadline
	got, err := o.compose(cctx, patient, w.items, left)
	o.mu.Lock()
	o.yield = nil
	o.mu.Unlock()
	if err != nil {
		switch {
		case errors.Is(err, proactive.ErrGaveWay) || errors.Is(context.Cause(cctx), proactive.ErrGaveWay):
			if o.park(dg, &dg.wait.gaveWay, maxDigestGaveWay, wording.ReasonBusy, "gave way to another message") {
				return m, false, true
			}
		case errors.Is(err, proactive.ErrModelBusy):
			if o.park(dg, &dg.wait.again, maxDigestAgain, wording.ReasonBusy, "the model was busy") {
				return m, false, true
			}
		case errors.Is(err, context.DeadlineExceeded):
			if o.park(dg, &dg.wait.again, maxDigestAgain, wording.ReasonSlow, "the model did not answer in time") {
				return m, false, true
			}
		}
		o.setDigestAsked(dg.Day)
		noWords(err)
		m.agentKinds, m.byTemplate = []wording.Kind{wording.Digest}, wording.ReasonOf(err)
		return m, false, false
	}
	o.setDigestAsked(dg.Day)
	out, why, composed := o.takeWords(m, w.items, got, func(note string) Message { return w.lead(m, note) })
	out.agentKinds, out.byTemplate = []wording.Kind{wording.Digest}, why
	return out, composed, false
}

// reLookedAt is the time at which a digest last looked at something that has not changed
// ("as of 07:55"): it moves with every look (digest_sources.go).
var reLookedAt = regexp.MustCompile(`(as of|back to normal by|ณ|เมื่อดูตอน) [^)\n,;]*?\d\d:\d\d`)

// sameData reports whether two renderings of a digest say the same, the times of the last
// look apart.
func sameData(a, b string) bool {
	return reLookedAt.ReplaceAllString(a, "$1") == reLookedAt.ReplaceAllString(b, "$1")
}

func (o *Outbox) setDigestAsked(day string) {
	o.mu.Lock()
	o.digestAsked = day
	o.mu.Unlock()
}

// digestMessage is dg as code writes it now.
func (o *Outbox) digestMessage(dg *Digest) (Message, digestWords) {
	title, body, sessionBody, w := dg.write(liveData(&o.dataView))
	if dg.wait.id == "" {
		dg.wait.id = proactive.NewID()
	}
	m := Message{
		InterventionID: dg.wait.id,
		Severity:       proactive.SeverityInfo,
		Title:          title,
		Body:           body,
		DedupKey:       "digest:" + dg.Day,
		Silent:         true,
		Digest:         true,
		Decisions:      dg.Items,
	}
	if sessionBody != "" {
		m.SessionRestricted, m.SessionBody = true, sessionBody
	}
	return m, w
}

// sendDigest delivers dg and reports the outcome to the governor, or puts it aside while it
// waits for its words. The outbox is busy with a digest until it is sent, put aside or not:
// only here is that ended.
func (o *Outbox) sendDigest(ctx context.Context, dg *Digest) error {
	aside := false
	defer func() {
		if !aside {
			o.digestDone()
		}
	}()
	before, w := o.digestMessage(dg)
	m, composed, parked := o.digestInWords(ctx, before, dg, w)
	if parked {
		aside = true
		return nil
	}
	// The words may have been waited for a long time: what is sent says what is so now.
	if now, _ := o.digestMessage(dg); now.Title != before.Title || !sameData(before.Body, now.Body) {
		if composed && m.byTemplate == "" &&
			o.park(dg, &dg.wait.again, maxDigestAgain, wording.ReasonSlow, "its data changed while it was written") {
			aside = true
			return nil
		}
		if composed && m.byTemplate == "" {
			sayTemplate(now.InterventionID, wording.ReasonSlow)
			m.byTemplate = wording.ReasonSlow
		}
		now.agentKinds, now.byTemplate = m.agentKinds, m.byTemplate
		m, composed = now, false
	}
	ok, derr := o.deliver(ctx, m)
	if derr != nil || !ok {
		fields := map[string]any{"items": len(dg.Items), "retry_after": digestRetry.String()}
		if derr != nil {
			fields["error"] = derr.Error()
		}
		logger.WarnCF("attention", "digest not delivered; it stays queued", fields)
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepTimeout)
	defer cancel()
	err := o.g.CompleteDigest(bctx, dg, Delivery{Delivered: ok, InterventionID: m.InterventionID})
	if ok && len(m.agentKinds) > 0 {
		o.Desk.Note(m.byTemplate, m.agentKinds...)
	}
	o.observe(Outcome{Message: m, Delivered: ok, Composed: composed, At: o.clock()})
	return err
}
