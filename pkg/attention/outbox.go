package attention

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// The outbox turns decisions into messages: it owns "decision -> message".
//
// A notify or escalate decision is buffered for the group window so that
// several things firing together reach the owner as one message; a protective
// Critical flushes at once with everything already buffered; the daily digest
// is sent from here too, once PendingDigest says it is due. The governor does
// not know how a message is delivered, so delivery goes through the Deliverer
// interface, which the gateway adapts to pkg/notify (attention must not import
// it).
//
// Nothing here holds a lock while it calls the governor or the deliverer: the
// deliverer does network I/O and the governor opens transactions.
//
// Crash behaviour. Buffered decisions live in memory only. If the process dies
// before a flush, their rows are in-flight reservations that expire after
// pendingLease (10 minutes) and then stop counting against the budget and dedup;
// nothing is delivered twice and nothing is stuck. An alert the owner set is then put in
// the next digest (queueLostAlerts), because the alert itself may be spent. On an orderly
// stop, Run flushes the buffer once.
//
// Failed deliveries. A message the deliverer did not take is not given up on: it
// is tried again after a short wait, a bounded number of times (see retry.go),
// while its decisions stay reserved. When the tries run out, or the outbox stops
// with a retry pending, each decision is moved to the digest (DeferToDigest) so
// the owner hears of it late instead of never. A protective Critical cannot be
// moved there: it is retried for up to an hour, then released. Retries are in
// memory, like the buffer: after a crash the reservation lapses as described
// above.

const (
	// tickEvery is how often Run calls Tick.
	tickEvery = time.Second

	// deliverTimeout bounds one Deliver call, comfortably under pendingLease: a
	// delivery still running when its reservation lapses could be double-counted.
	deliverTimeout = 90 * time.Second
	// bookkeepTimeout bounds the MarkDelivered calls that follow a Deliver. They
	// run on a context that outlives cancellation: the owner may already have the
	// message.
	bookkeepTimeout = 10 * time.Second
	// shutdownFlushTimeout bounds the final flush when Run's context ends.
	shutdownFlushTimeout = 5 * time.Second
	// tickWarnEvery limits how often Run logs a failing Tick.
	tickWarnEvery = time.Minute

	// maxBuffered caps the decisions held for one message. A Submit that would
	// exceed it flushes the buffered group first.
	maxBuffered = 64

	maxLineRunes = 200
	// maxDetailLineRunes is what a trigger may put in a whole Detail or Quote, so that no
	// line of one is cut here.
	maxDetailLineRunes = max(proactive.MaxDetailRunes, proactive.MaxQuoteRunes)
)

// Item is a candidate to put in front of the owner, with optional model text.
type Item struct {
	Candidate proactive.Candidate
	// TitleRest is what follows Candidate.Title on its line, leading space included, when
	// the line was too long to be a title (see SplitTitle). It is not trusted either.
	TitleRest string
	// Prose is optional model text shown under the title. It is not trusted:
	// the deliverer cleans it.
	Prose string
	// AgentWritten says the item's text is already the agent's own words (a heartbeat's
	// message), so a message of such items alone is not written a second time.
	AgentWritten bool
	// Say is what words about the item may not leave out: each entry has the forms one of
	// which is enough. Only the digest and the messages about orders ask for it.
	Say [][]string

	untold bool // the agent may not hear of it, so it may not write the message (see toldItems)
}

// Message is what the deliverer sends. It carries no actions and no footer: the
// control path that would answer a "/snooze" does not exist yet, and a footer
// would reach the model as ordinary chat.
type Message struct {
	// InterventionID is shared by every decision in the message.
	InterventionID string
	// Severity is the highest in the group; Info for a digest.
	Severity proactive.Severity
	// Title is the headline sentence of the message, or of its highest-ranked item: never
	// the model's note.
	Title string
	// TitleInBody says that Body already has Title where it belongs: in the list of a
	// message of several items, or under the model's note (LeadWithNote). A Deliverer then
	// sends Body alone.
	TitleInBody bool
	Body        string
	// Note is the model's note, with its label, that a Composer asks to be put first. A
	// Composer sets it and leaves Title and Body as the template had them; the outbox
	// lays the message out (LeadWithNote) and clears it, so a Deliverer never sees one.
	Note string
	// Why is what a Composer that leaves Note empty gives as the reason. The outbox counts it
	// and clears it.
	Why wording.Reason
	// DedupKey is the audit identity of the message.
	DedupKey string
	// Silent asks the channel not to buzz the owner (the digest).
	Silent bool
	// Digest marks the daily digest.
	Digest bool
	// Decisions are the decisions that make up the message, ranked as rendered.
	Decisions []Decision
	// SessionRestricted says that some member's Quote is not to be kept in the owner's
	// session (see SessionWithheld): the session copy then carries SessionBody in
	// place of Body. When it is false the session copy carries Body, as it always did.
	SessionRestricted bool
	SessionBody       string

	// agentKinds are the kinds in a message that was the agent's to write, nil for any other,
	// and byTemplate is why code wrote it after all. They are counted when it is delivered.
	agentKinds []wording.Kind
	byTemplate wording.Reason
}

// SessionWithheld stands in the owner's session for the quoted text of a message.
// The session is what the model reads on the owner's next turn, a turn with the
// owner's own tools, so text that did not originate in this process (see
// proactive.Candidate.Quote) is shown to the owner in the chat and not kept there.
const SessionWithheld = "(quoted text was shown to you in the message and is not kept in this conversation)"

// hasQuote reports whether a member carries quoted text.
func hasQuote(c proactive.Candidate) bool {
	return strings.TrimSpace(c.Quote) != ""
}

// Deliverer sends one message to the owner. delivered=false with a nil error
// means the message could not or must not be sent right now; it is then treated
// as for an error: tried again later, and in the end moved to the digest.
//
// A message is sent again only after a false or an error, so Deliver must not
// report false or an error for a message it did send. The same Message, with the
// same InterventionID, is passed on every try.
type Deliverer interface {
	Deliver(ctx context.Context, m Message) (delivered bool, err error)
}

// Gate is what the outbox needs from the governor. *Governor satisfies it, and
// so does attentiontest.Fake, which lets other packages test against an outbox
// without a database.
type Gate interface {
	Decider
	PendingDigest(ctx context.Context) (*Digest, error)
	CompleteDigest(ctx context.Context, dg *Digest, r Delivery) error
}

var _ Gate = (*Governor)(nil)

// Composer is the extension point for the LLM composer: it writes, in the agent's voice, the
// words a message opens with (Message.Note). With no Composer, or when it returns an error, the
// message is delivered with the template rendering.
//
// Who writes is the owner's setting for the kind of each item (Outbox.Desk). A message is one
// text, so it is the agent's only when every kind in it is: one item the owner wants from the
// template keeps the whole message, and what it says, away from the model. That holds for an
// explanation too: where the template writes, an escalate decision is not explained.
//
// Its words on a message with an escalate decision are worth waiting for: attention asked for
// an explanation. On any other message they are only the better wording of a message that is
// complete without them, so they give way to everything else: they are not asked for while
// another message waits behind this one or the outbox is stopping, they are cut short when
// it stops, and they get proactive.VoiceTotal in all. A message whose every item the agent
// wrote itself (Item.AgentWritten) is not written again.
//
// Compose receives the template message m and the items in the order of
// m.Decisions (for the digest, Message.Digest, the items are its lines: see
// digest_words.go), and returns the message to send in its place. The outbox keeps
// the intervention ID and the decisions of m whatever the result says.
//
// A Composer that has words of its own to add sets Message.Note and leaves the rest as
// m had it: the outbox then checks the note (CheckVoice; one that could pass for system text
// or a card, or that says what the facts do not, is dropped and the message goes out as the
// code wrote it), puts it first with one line of facts per item under it (withVoice), and
// marks it as the model's in the session copy.
// A Composer that returns anything else in Body replaces the body; the session copy then
// stays the template's.
//
// The Composer is never consulted for a message that has a protective Critical
// among its decisions, even though attention decides such a candidate "escalate"
// when it asks for composition: that message is delivered with the template
// rendering at once, and no explanation follows (one breach, one message). It also
// runs under composeTimeout, and a panic in it is an error.
type Composer interface {
	Compose(ctx context.Context, m Message, items []Item) (Message, error)
}

type buffered struct {
	dec  Decision
	item Item
}

// Outbox buffers, groups and delivers. It is safe for concurrent use.
type Outbox struct {
	// Composer is the optional LLM composer; see Composer. Set it before Run and Submit
	// are first used.
	Composer Composer
	// Desk says for which kinds of message the Composer may be asked, and keeps count; nil
	// means for all, uncounted. Set it before Run and Submit are first used.
	Desk *wording.Desk
	// Thai, when set, says whether the owner is written to in Thai: the words code writes
	// around a group of items (how many are not listed) are Thai then. The triggers word
	// their own titles. Nil means English. It must be cheap and do no I/O. Set it before
	// Run and Submit are first used.
	Thai func() bool

	g      Gate
	d      Deliverer
	window time.Duration
	clock  func() time.Time
	// timers, when set (SetTimerClock), paces Run instead of a wall ticker.
	timers interface {
		After(d time.Duration) <-chan time.Time
	}

	dataView atomic.Pointer[func() proactive.DataView] // see SetDataView

	mu            sync.Mutex
	buf           []buffered
	windowStart   time.Time // when the first buffered decision arrived
	closed        bool
	lastDigestMin int64
	digestBusy    bool
	digestAsked   string // the day whose digest the model was last asked to write
	lastTickWarn  time.Time
	ticking       atomic.Int32 // tick passes running, for Idle: a due group is in no queue between its take and its hand-over

	// The hand-over side (Accept and the delivery lanes; see handoff.go). All of
	// it is guarded by mu.
	tickEvery time.Duration
	ordSlots  int
	hand      *handoffState

	// closing ends when Run stops: words in progress that nobody asked an explanation of are
	// given up then, so that the final flush can still deliver their message.
	closing    context.Context
	closingNow context.CancelFunc

	// obs reports each finished message to the Observer (see observer.go).
	obs *observerState
}

// NewOutbox builds an outbox over g and d. A groupWindow of zero or less means
// no grouping: buffered decisions go out on the next Tick. It should equal
// AttentionConfig.GroupWindowSeconds, which the governor's budget uses to count
// decisions in flight. A nil clock means time.Now.
func NewOutbox(g Gate, d Deliverer, groupWindow time.Duration, clock func() time.Time) *Outbox {
	if clock == nil {
		//simclock:wall the default when no clock is injected
		clock = time.Now
	}
	o := &Outbox{
		g: g, d: d, window: groupWindow, clock: clock, lastDigestMin: -1,
		tickEvery: tickEvery, ordSlots: ordinaryLaneSlots, hand: newHandoffState(), obs: newObserverState(),
	}
	o.closing, o.closingNow = context.WithCancel(context.Background())
	return o
}

// SetDataView gives the outbox what the digest asks, at the moment it is written, about the
// data sources and the accounts. Without it the digest says what the notices last said, as
// last known. f must be cheap and do no I/O. It may be set while Run is running.
//
// The gate is given it too, when it takes one: *Governor asks it whether a digest is due.
func (o *Outbox) SetDataView(f func() proactive.DataView) {
	o.dataView.Store(&f)
	if g, ok := o.g.(interface {
		SetDataView(f func() proactive.DataView)
	}); ok {
		g.SetDataView(f)
	}
}

// Submit asks the governor to decide it and, for a notify or escalate decision,
// buffers it for the next message. Other decisions are returned as they are (a
// digest decision is already queued). A protective Critical is flushed before
// Submit returns, together with everything already buffered. A failure to deliver
// is not an error of Submit: it is logged and the message is retried or its
// decisions moved to the digest (see the file comment); the returned error is the
// governor's.
func (o *Outbox) Submit(ctx context.Context, it Item) (Decision, error) {
	keepOwnText(&it) // a digest is made from the decision alone
	d, err := o.g.Decide(ctx, it.Candidate)
	if err != nil {
		return d, err
	}
	if d.Disposition != proactive.DispNotify && d.Disposition != proactive.DispEscalate {
		return d, nil
	}
	it.Candidate = d.Candidate // normalised: ID and time filled in

	now := o.clock()
	var expired, out []buffered
	o.mu.Lock()
	if len(o.buf) > 0 && o.window > 0 && !now.Before(o.windowStart.Add(o.window)) {
		// The window closed before a Tick got to it. The new decision opens the
		// next one rather than joining a group that is already due.
		expired = o.takeLocked()
	}
	if len(o.buf) >= maxBuffered && expired == nil {
		// Belt and braces: nothing may grow without bound if ticks stop. The
		// full group goes out now and the new decision opens the next one.
		expired = o.takeLocked()
	}
	if len(o.buf) == 0 {
		o.windowStart = now
	}
	o.buf = append(o.buf, buffered{dec: d, item: it})
	if isProtectiveCritical(d.Candidate) || o.closed {
		out = o.takeLocked()
	}
	o.mu.Unlock()

	// out first: it holds the protective Critical, which must not wait on the other
	// group's delivery or model call.
	for _, group := range [][]buffered{out, expired} {
		if group == nil {
			continue
		}
		// Submit's caller is made to wait on a model for an explanation only.
		if err := o.flushWith(ctx, group, onlyExplanation); err != nil {
			logger.WarnCF("attention", "immediate flush failed", map[string]any{"error": err.Error()})
		}
	}
	return d, nil
}

// The most of a message's further text that is kept with its decision: what one text and one
// question of a proactive turn can hold (tools.MaxProactiveTextRunes each).
const (
	maxKeptRestRunes  = 1200
	maxKeptProseRunes = 2*1200 + 1
)

// keepOwnText puts on the candidate what a digest needs of a message the agent wrote.
func keepOwnText(it *Item) {
	c := &it.Candidate
	c.AgentWritten, c.TitleRest, c.Prose = it.AgentWritten, "", ""
	if it.AgentWritten {
		c.TitleRest, c.Prose = clampRunes(it.TitleRest, maxKeptRestRunes), clampRunes(it.Prose, maxKeptProseRunes)
	}
}

// takeLocked empties the buffer. The caller holds o.mu.
func (o *Outbox) takeLocked() []buffered {
	out := o.buf
	o.buf = nil
	return out
}

// Tick flushes the buffer when its window has elapsed and sends the daily digest
// when one is due. The window opens at the first buffered decision and later
// ones do not extend it. It is safe to call concurrently with Submit and itself.
//
// Tick delivers on the caller's goroutine. Run does not use it: it hands the
// same work to the delivery lanes (see handoff.go), so that its own goroutine
// never waits on a channel.
func (o *Outbox) Tick(ctx context.Context) error { return o.tick(ctx, false) }

// tick is Tick, or with handOver its non-blocking form: a due group and the
// digest are queued for the delivery lanes instead of being delivered here.
func (o *Outbox) tick(ctx context.Context, handOver bool) error {
	o.ticking.Add(1)
	defer o.ticking.Add(-1)
	now := o.clock()
	var out []buffered
	o.mu.Lock()
	if len(o.buf) > 0 && (o.window <= 0 || !now.Before(o.windowStart.Add(o.window))) {
		out = o.takeLocked()
	}
	o.mu.Unlock()

	var errs []error
	if out != nil {
		if handOver {
			o.handOverOrdinary(out)
		} else {
			errs = append(errs, o.flush(ctx, out))
		}
	}
	if handOver {
		o.handOverDueRetries(now)
	} else {
		for _, r := range o.takeDueRetries(now) {
			errs = append(errs, o.attemptRetry(ctx, r))
		}
	}
	errs = append(errs, o.processDeferrals(ctx))
	if handOver {
		errs = append(errs, o.handOverDigest(ctx, now))
	} else {
		errs = append(errs, o.tickDigest(ctx, now))
	}
	return errors.Join(errs...)
}

// SetTimerClock makes Run wait on c.After(tick interval) instead of a wall-clock
// ticker, so a simulated clock paces the outbox. Call it before Run; never calling
// it keeps the ticker.
func (o *Outbox) SetTimerClock(c interface {
	After(d time.Duration) <-chan time.Time
}) {
	o.mu.Lock()
	o.timers = c
	o.mu.Unlock()
}

// Run drives the outbox until ctx ends: it starts the delivery lanes (one
// ordinary worker, one protective worker), calls tick every tick interval (one
// second unless SetTickInterval changed it) and, when ctx ends, delivers what is
// buffered and queued once, with a short timeout of its own. It returns after
// that, and only once both workers have exited (or, for a deliverer that ignores
// its context, after a bounded wait).
func (o *Outbox) Run(ctx context.Context) {
	o.mu.Lock()
	every, timers := o.tickEvery, o.timers
	o.mu.Unlock()
	lanes := o.startLanes()
	var next func() <-chan time.Time
	if timers != nil {
		next = func() <-chan time.Time { return timers.After(every) }
	} else {
		//simclock:wall no timer clock was set: the wall ticker
		t := time.NewTicker(every)
		defer t.Stop()
		next = func() <-chan time.Time { return t.C }
	}
	for {
		select {
		case <-ctx.Done():
			o.shutdown(ctx, lanes)
			return
		case <-next():
			if err := o.tick(ctx, true); err != nil && ctx.Err() == nil {
				o.warnTick(err)
			}
		}
	}
}

// warnTick logs a failing Tick at most once per tickWarnEvery: a database that
// is down would otherwise log every second.
func (o *Outbox) warnTick(err error) {
	now := o.clock()
	o.mu.Lock()
	due := o.lastTickWarn.IsZero() || now.Sub(o.lastTickWarn) >= tickWarnEvery
	if due {
		o.lastTickWarn = now
	}
	o.mu.Unlock()
	if due {
		logger.WarnCF("attention", "outbox tick failed", map[string]any{"error": err.Error()})
	}
}

// deliver calls the deliverer under deliverTimeout and folds its two failure
// shapes into one.
func (o *Outbox) deliver(ctx context.Context, m Message) (ok bool, err error) {
	// A deliverer that panics has not delivered: the members are released like
	// for any other failure, and the process survives.
	defer func() {
		if r := recover(); r != nil {
			o.notePanic("deliverer", r)
			ok, err = false, fmt.Errorf("deliverer panicked: %v", r)
		}
	}()
	dctx, cancel := context.WithTimeout(ctx, deliverTimeout)
	defer cancel()
	ok, err = o.d.Deliver(dctx, m)
	if err != nil {
		return false, err
	}
	return ok, nil
}

// compose calls the Composer under limit. A composer that panics is an error like any
// other, so the template message goes out.
func (o *Outbox) compose(ctx context.Context, m Message, items []Item, limit time.Duration) (out Message, err error) {
	defer func() {
		if r := recover(); r != nil {
			o.notePanic("composer", r)
			err = fmt.Errorf("composer panicked: %v", r)
		}
	}()
	// Bounded here, whatever the Composer does: a queued message must still be
	// inside its lease when it is delivered (see maxQueueAge).
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return o.Composer.Compose(cctx, m, items)
}

// flush renders group as one message, delivers it and reports the outcome for
// every member, whatever it was.
func (o *Outbox) flush(ctx context.Context, group []buffered) error {
	return o.flushWith(ctx, group, always)
}

// composing says what the Composer may be asked for.
type composing int

const (
	// neverCompose is the protective lane's: a model turn must never stand between a
	// protective Critical and the owner.
	neverCompose    composing = iota
	onlyExplanation           // a message with an escalate decision
	always                    // and every other message, when it can wait
)

// flushWith is flush; may says what the Composer may be consulted for.
func (o *Outbox) flushWith(ctx context.Context, group []buffered, may composing) error {
	sort.SliceStable(group, func(i, j int) bool { return ranksBefore(group[i].dec, group[j].dec) })

	items := make([]Item, len(group))
	decs := make([]Decision, len(group))
	escalate, composedOK, written := false, false, true
	for i, b := range group {
		items[i], decs[i] = b.item, b.dec
		escalate = escalate || b.dec.Disposition == proactive.DispEscalate
		written = written && b.item.AgentWritten
		// A message with a protective Critical in it is never held for the
		// composer, whichever path flushes it: attention's rule 4 turns a protective
		// Critical that asks for composition into an escalate, and a liquidation-class
		// alert must not wait on a model call. It goes out as the template, once.
		if isProtectiveCritical(b.dec.Candidate) {
			may = neverCompose
		}
	}
	m := renderGroup(items, o.thai())
	m.InterventionID = proactive.NewID()
	m.Decisions = decs

	kinds, byAgent := o.agentWrites(items)
	if may != neverCompose && (escalate || !written) && byAgent {
		why := wording.Reason("")
		switch {
		case o.Composer == nil:
			why = wording.ReasonOff
		case escalate:
		case may != always || !o.voiceFits():
			why = wording.ReasonBusy
		default:
			why = o.Desk.Obstacle() // an explanation does not need what this asks for
		}
		if why == "" {
			m, why, composedOK = o.withWords(ctx, m, items, escalate, func(note string) Message {
				return withVoice(m, items, note, o.thai())
			})
		} else {
			sayTemplate(m.InterventionID, why)
		}
		m.agentKinds, m.byTemplate = kinds, why
	}

	// Only a message the deliverer did not take is ever tried again: once it has
	// taken it, nothing below can send it a second time.
	if ok, derr := o.deliver(ctx, m); !ok {
		return o.deliveryFailed(ctx, m, composedOK, 1, time.Time{}, derr)
	}
	return o.delivered(ctx, m, composedOK)
}

// agentWrites reports whether a message of items is the agent's to write, and the kinds it is
// made of. What the agent wrote itself (AgentWritten) has no say.
func (o *Outbox) agentWrites(items []Item) (kinds []wording.Kind, ok bool) {
	for _, it := range items {
		if it.AgentWritten {
			continue
		}
		k := wording.OfCandidate(it.Candidate)
		if !o.Desk.AgentWrites(k) {
			return nil, false
		}
		if !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	return kinds, true
}

// withWords asks the Composer for m, which lead lays out behind its words. It returns the
// message to send, why it is still the template's ("" when it is not), and whether the
// Composer ran to its end.
func (o *Outbox) withWords(ctx context.Context, m Message, items []Item, escalate bool, lead func(note string) Message) (Message, wording.Reason, bool) {
	cctx, done, limit := ctx, func() {}, composeTimeout
	if !escalate {
		cctx, done = o.untilClosing(ctx)
		limit = proactive.VoiceTotal
	}
	composed, err := o.compose(cctx, m, items, limit)
	done()
	if err != nil {
		log := logger.WarnCF
		if errors.Is(err, proactive.ErrTurnSkipped) {
			log = logger.InfoCF // no budget for it: the plain message was the plan
		}
		log("attention", "no words from the model; delivering the template message",
			map[string]any{"reason": string(wording.ReasonOf(err)), "error": err.Error()})
		return m, wording.ReasonOf(err), false
	}
	// The compose step ran: a refused note leaves the template, as a silent turn does.
	note, why := strings.TrimSpace(composed.Note), composed.Why
	if err := CheckVoice(note, items); err != nil {
		// A note that could pass for system text or a card, or that says what the facts do
		// not, never reaches the owner, whatever the composer was: the message goes out as
		// the code wrote it.
		logger.WarnCF("attention", "composer note refused; delivering the template message",
			map[string]any{"intervention_id": m.InterventionID, "reason": string(wording.ReasonRefused), "rule": string(BrokenRule(err))})
		return m, wording.ReasonRefused, true
	}
	if note != "" {
		// The note leads and the facts follow it, written by code whatever else the composer
		// did to the message.
		return lead(note), "", true
	}
	if why == "" && composed.Body == m.Body && composed.Title == m.Title {
		why = wording.ReasonSilent
	}
	if why != "" && why != wording.ReasonRefused { // a Composer that refused its own words has logged it
		sayTemplate(m.InterventionID, why)
	}
	composed.Note, composed.Why = "", ""
	composed.InterventionID, composed.Decisions = m.InterventionID, m.Decisions
	composed.Digest = m.Digest
	// The session copy of a restricted message keeps its withheld form. A composer that
	// rewrote the body leaves the session with the template alone.
	composed.SessionRestricted, composed.SessionBody = m.SessionRestricted, m.SessionBody
	return composed, why, true
}

// sayTemplate logs why a message that was the agent's to write goes out as code wrote it.
// Never any of its text.
func sayTemplate(interventionID string, why wording.Reason) {
	logger.InfoCF("attention", "the agent did not write this message; delivering the template message",
		map[string]any{"intervention_id": interventionID, "reason": string(why)})
}

// withVoice is the template message m of items as it goes out in the agent's words: the note
// first, then the items by their facts. m.Title stays the template's.
func withVoice(m Message, items []Item, note string, thai bool) Message {
	facts := make([]Item, len(items))
	for i, it := range items {
		facts[i] = factsItem(it)
	}
	title := m.Title
	r := renderGroup(facts, thai)
	m.Title, m.TitleInBody, m.Body, m.SessionBody = r.Title, r.TitleInBody, r.Body, r.SessionBody
	m = LeadWithNote(m, note)
	m.Title = title
	return m
}

// factsItem is it with its Facts line in place of the title, and without the Detail when the
// line covers it. An item with no Facts is shown as it is.
func factsItem(it Item) Item {
	line := oneLine(it.Candidate.Facts, proactive.MaxFactsRunes)
	if line == "" {
		return it
	}
	it.Candidate.Title, it.TitleRest = line, ""
	if it.Candidate.FactsWhole {
		it.Candidate.Detail = ""
	}
	return it
}

// voiceFits reports whether a message may wait for the agent's words now: nothing is queued
// behind it on the ordinary lane, and the outbox is not stopping.
func (o *Outbox) voiceFits() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.closed && len(o.hand.ord) == 0
}

// untilClosing is ctx, ended early when the outbox starts to stop.
func (o *Outbox) untilClosing(ctx context.Context) (context.Context, func()) {
	cctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(o.closing, cancel)
	return cctx, func() { stop(); cancel() }
}

// delivered records that the deliverer took m: every member is marked delivered
// in m's intervention, and the Observer is told.
func (o *Outbox) delivered(ctx context.Context, m Message, composed bool) error {
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bookkeepTimeout)
	defer cancel()
	var errs []error
	for _, d := range m.Decisions {
		if err := o.g.MarkDelivered(bctx, d, Delivery{Delivered: true, InterventionID: m.InterventionID}); err != nil {
			errs = append(errs, fmt.Errorf("decision %s: %w", d.ID, err))
		}
	}
	if len(m.agentKinds) > 0 {
		o.Desk.Note(m.byTemplate, m.agentKinds...)
	}
	o.observe(Outcome{Message: m, Delivered: true, Composed: composed, At: o.clock()})
	return errors.Join(errs...)
}

// tickDigest sends the daily digest when the governor says it is due. It asks at
// most once per clock minute (a digest time has minute granularity) and never
// from two goroutines at once.
func (o *Outbox) tickDigest(ctx context.Context, now time.Time) error {
	dg, err := o.pendingDigest(ctx, now)
	if err != nil || dg == nil {
		return err
	}
	defer o.digestDone()
	return o.sendDigest(ctx, dg)
}

// pendingDigest asks the governor whether a digest is due. A nil digest with a
// nil error means none is due (or one is already being sent). A non-nil digest
// leaves the outbox busy: the caller must call digestDone once it has sent it.
func (o *Outbox) pendingDigest(ctx context.Context, now time.Time) (*Digest, error) {
	minute := now.Unix() / 60
	o.mu.Lock()
	if o.digestBusy || minute == o.lastDigestMin {
		o.mu.Unlock()
		return nil, nil
	}
	o.lastDigestMin, o.digestBusy = minute, true
	o.mu.Unlock()

	dg, err := o.g.PendingDigest(ctx)
	if err != nil {
		o.mu.Lock()
		o.lastDigestMin = -1 // a failed check is retried on the next tick
		o.digestBusy = false
		o.mu.Unlock()
		return nil, err
	}
	if dg == nil {
		o.digestDone()
		return nil, nil
	}
	return dg, nil
}

func (o *Outbox) digestDone() {
	o.mu.Lock()
	o.digestBusy = false
	o.mu.Unlock()
}

// digestInWords has the agent write m, the digest of day, when the digest is the agent's to
// write: once a day at most. A digest that could not be sent goes out as code writes it the
// next time, made of what is known then: words of ten minutes ago may no longer be true.
//
// Whose words it is in is the setting of the digest. What is in it of a kind the owner gave
// to the template stays unknown to the agent, as text from outside does.
func (o *Outbox) digestInWords(ctx context.Context, m Message, day string, w digestWords) (Message, bool) {
	if !o.Desk.AgentWrites(wording.Digest) {
		return m, false
	}
	if w.own != "" { // the agent has written it already: no model is asked
		m.agentKinds = []wording.Kind{wording.Digest}
		return w.leadOwn(m), false
	}
	for i := range w.items {
		if it := &w.items[i]; !o.Desk.AgentWrites(wording.Kind(it.Candidate.TriggerID)) {
			it.Candidate.Trust, it.Say = proactive.TrustUntrusted, nil
		}
	}
	o.mu.Lock()
	asked := o.digestAsked == day
	o.mu.Unlock()
	why, composed, called := o.Desk.Obstacle(), false, false
	switch {
	case o.Composer == nil:
		why = wording.ReasonOff
	case why != "":
	case len(w.items) == 0:
		why = wording.ReasonUnsuitable
	case asked:
		why = wording.ReasonAtOnce
	case !o.voiceFits():
		why = wording.ReasonBusy
	default:
		o.mu.Lock()
		o.digestAsked = day
		o.mu.Unlock()
		called = true
		m, why, composed = o.withWords(ctx, m, w.items, false, func(note string) Message { return w.lead(m, note) })
	}
	if !called {
		sayTemplate(m.InterventionID, why)
	}
	m.agentKinds, m.byTemplate = []wording.Kind{wording.Digest}, why
	return m, composed
}

// sendDigest delivers dg and reports the outcome to the governor.
func (o *Outbox) sendDigest(ctx context.Context, dg *Digest) error {
	title, body, sessionBody, words := dg.write(liveData(&o.dataView))
	m := Message{
		InterventionID: proactive.NewID(),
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
	m, composed := o.digestInWords(ctx, m, dg.Day, words)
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

// renderGroup renders ranked items as one message. One item keeps its own
// title, Detail, Quote (as "> " lines) and prose; several are listed by groupBody, with
// nothing before them, under the title of the first (TitleInBody). Severity is the highest
// in the group. Every title is reduced to a single clean line here, so a newline in one
// cannot pass for another item.
//
// An item's own Prose is text that continues its title (the heartbeat's model message is
// its first line as the title and the rest as the prose), so it stays after them. The
// model's note on a group of code-written items is another thing: the Composer returns
// it in Message.Note and LeadWithNote puts it first.
//
// The Quote is text from outside, shown to the owner here and not kept in the
// session the model reads: when any member has one, the message also carries the
// session form of its body, in which the quoted lines are replaced by one
// SessionWithheld sentence. A message with no Quote is not restricted at all.
func renderGroup(items []Item, thai bool) Message {
	m := Message{}
	for _, it := range items {
		m.Severity = max(m.Severity, it.Candidate.Severity)
		m.SessionRestricted = m.SessionRestricted || hasQuote(it.Candidate)
	}
	if len(items) == 0 {
		return m
	}
	m.DedupKey = items[0].Candidate.DedupKey
	m.Title = itemTitle(items[0].Candidate)

	if len(items) == 1 {
		c := items[0].Candidate
		rest, prose := strings.TrimSpace(titleRest(items[0])), strings.TrimSpace(items[0].Prose)
		m.Body = joinBlocks(rest, detailBlock(c), quoteBlock(c), prose)
		if m.SessionRestricted {
			m.SessionBody = joinBlocks(rest, detailBlock(c), SessionWithheld, prose)
		}
		return m
	}
	m.TitleInBody = true
	var session string
	m.Body, session = groupBody(items, thai)
	if m.SessionRestricted {
		m.SessionBody = session + "\n" + SessionWithheld
	}
	return m
}

// LeadWithNote lays a message out with the model's note first, as plain message text, and
// the code's part (the title, then the rest) under it after a divider line, so that it
// reads as the assistant writing with the facts attached. The title moves into the body
// (TitleInBody): a Deliverer writes a title above the body, and the note must come before
// it. The note carries no label in the owner's chat; CheckNote is what keeps it from
// passing for system text, and the divider is made of characters CheckNote refuses in a note.
//
// The session copy is set whenever a note leads: it carries the note under SessionNoteMark,
// so the model that reads the session knows which paragraph was the model's, then the same
// title and body as the message, from the body that withholds the quote when the message is
// restricted. The session copy has no divider.
//
// Nothing of the template changes but its order: every figure is still the code's.
func LeadWithNote(m Message, note string) Message {
	note = strings.TrimSpace(note)
	if note == "" {
		return m
	}
	title := m.Title
	if m.TitleInBody {
		title = "" // it is in m.Body
	}
	out := m
	out.Note = ""
	out.Body = LayWords(note, title, m.Body)
	session := m.Body
	if m.SessionRestricted {
		session = m.SessionBody
	}
	out.SessionBody = joinBlocks(SessionNoteMark+note, title, session)
	out.TitleInBody = true
	return out
}

// thai reports whether the owner is written to in Thai.
func (o *Outbox) thai() bool { return o.Thai != nil && o.Thai() }

// quoteLines cleans a candidate's Quote into at most max "> " lines, each cut at
// maxDetailLineRunes. The trigger has cleaned it already; it is text from outside, so
// each line goes through the same cleaning as a title all the same.
func quoteLines(c proactive.Candidate, max int) []string {
	var out []string
	for _, raw := range strings.Split(c.Quote, "\n") {
		if len(out) >= max {
			break
		}
		if l := oneLine(raw, maxDetailLineRunes); l != "" {
			out = append(out, "> "+l)
		}
	}
	return out
}

// LayWords is a message in the agent's words: the words, the divider, then the parts code
// wrote, a blank line apart. It is the layout LeadWithNote gives a message of the outbox.
func LayWords(words string, under ...string) string {
	return joinBlocks(append([]string{strings.TrimSpace(words), noteDivider}, under...)...)
}

// QuoteLines shows text from outside as the quoted lines a candidate's Quote is shown as.
func QuoteLines(text string) string { return quoteBlock(proactive.Candidate{Quote: text}) }

// quoteBlock is the lines of a single message's Quote, one per line.
func quoteBlock(c proactive.Candidate) string {
	return strings.Join(quoteLines(c, proactive.MaxQuoteLines), "\n")
}

// detailLines cleans a candidate's Detail into at most max single lines, each cut
// at maxDetailLineRunes. The Detail is built by code, but it may quote text from outside
// (an alert's own message), so each line goes through the same cleaning as a
// title: no control character survives and a newline cannot pass for another line.
func detailLines(detail string, max int) []string {
	var out []string
	for _, raw := range strings.Split(detail, "\n") {
		if len(out) >= max {
			break
		}
		if l := oneLine(raw, maxDetailLineRunes); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// detailBlock is the lines of a single message's Detail, one per line.
func detailBlock(c proactive.Candidate) string {
	return strings.Join(detailLines(c.Detail, proactive.MaxDetailLines), "\n")
}

// joinBlocks puts the non-empty blocks of a message body one blank line apart.
func joinBlocks(blocks ...string) string {
	var out []string
	for _, b := range blocks {
		if b != "" {
			out = append(out, b)
		}
	}
	return strings.Join(out, "\n\n")
}

// itemTitle is the headline of an item: at most maxLineRunes characters of its title, the
// remainder of which titleRest gives.
func itemTitle(c proactive.Candidate) string {
	if t, _ := SplitTitle(oneLine(c.Title, math.MaxInt)); t != "" {
		return t
	}
	if t := oneLine(c.DedupKey, maxLineRunes); t != "" {
		return t
	}
	return "(no title)"
}

// titleRest is what of an item's title line itemTitle does not show, leading space included.
func titleRest(it Item) string {
	_, over := SplitTitle(oneLine(it.Candidate.Title, math.MaxInt))
	rest := oneLine(it.TitleRest, math.MaxInt)
	if rest != "" && strings.HasPrefix(it.TitleRest, " ") {
		rest = " " + rest
	}
	return over + rest
}
