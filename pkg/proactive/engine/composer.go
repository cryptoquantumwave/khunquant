package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

const (
	// composeProseRunes caps the prose a model turn may add to a message.
	composeProseRunes = attention.MaxNoteRunes

	// maxForcedSkills and maxSkillNameRunes bound the skills a compose turn
	// carries in full.
	maxForcedSkills   = 4
	maxSkillNameRunes = 64

	// voicePrompt is the task of every turn that words a message. The runtime adds its own
	// contract before it and the candidate list after it. The rules about figures and names
	// are the ones attention.CheckVoice holds the answer to.
	voicePrompt = "The system is about to send the owner one chat message about the candidates below. That is " +
		"decided: do not answer silent. You write the message, the way you, with the character SOUL.md gives " +
		"you, would tell this owner in chat: one to three sentences that say what happened and, when the " +
		"candidates or the owner's profile show it, why it matters to them. Right under your words the system " +
		"puts a line of facts for each candidate, so with several do not go through them one by one: say what " +
		"matters. " + voiceRules

	// digestPrompt is the same for the daily digest, whose candidates are its lines.
	digestPrompt = "The system is about to send the owner the daily digest: what happened since the last one, in the " +
		"candidates below. That is decided: do not answer silent. You write it, the way you, with the character " +
		"SOUL.md gives you, would tell this owner in chat what they missed, as one short story in the order you " +
		"find right: a sentence or two for one candidate, at most six short sentences and 500 characters for " +
		"many. No title, and do not say how many things there are. Right under your words the system puts the " +
		"facts in short lines, so leave out what does not matter, but name the subject of every candidate that " +
		"has one: it is an alert the owner set, or an account or a source of data that cannot be read. " +
		"All of it is hours old: write in the past tense, except for what a candidate says is still so. A time " +
		"without a date is today's, or yesterday evening's when it is later than now; write times as the " +
		"candidates do, or leave them out. " + voiceRules

	voiceRules = "The figures you may use are those in the title and facts of the candidates, written in " +
		"digits and rounded if you like. Use no other figure, work none out, not even a difference, and name no asset, pair or " +
		"exchange the candidates do not name. What a candidate calls already so did not just happen. One plain paragraph: no heading, list, link, bracket or label, " +
		"and do not ask the owner to approve, confirm or answer anything."

	// explainPrompt is what the turn is told besides when attention asked for an explanation.
	explainPrompt = " At least one of them was judged worth an explanation: say as well why it matters or what " +
		"the owner could look at next. You may first read what you need for that with the tools you have; what " +
		"you read is for your judgement, and its figures do not go in the message."

	// voiceInThai and voiceInEnglish tell the turn the owner's language and tone, so that it
	// has no reason to look the profile up.
	voiceInThai = " Write it in Thai, as polite and plain as the titles are, with the polite particles they " +
		"use. The owner's profile is already in your context; you do not need get_profile for the language or tone."
	voiceInEnglish = " Write it in English, in a calm, plain, personal tone. The owner's profile is already in " +
		"your context; you do not need get_profile for the language or tone."

	// againPrompt is added for the second try, with the phrase of the rule the first broke.
	againPrompt = " You have written this message once and it was not sent: %s. Write it again without that."

	// Titles that stand for a candidate's own when its text may not be given to a model.
	withheldOutside = "(something from an outside source; its text is shown to the owner and not to you)"
	withheldOwn     = "(a message you wrote earlier; the owner is shown it as you wrote it)"
)

// prompt is the task of a turn, with the owner's language and tone.
func (c *Composer) prompt(digest, explain bool) string {
	p := voicePrompt
	if digest {
		p = digestPrompt
	}
	if explain {
		p += explainPrompt
	}
	if c.Thai != nil && c.Thai() {
		return p + voiceInThai
	}
	return p + voiceInEnglish
}

// wantsExplanation reports whether attention asked for a model's explanation of something
// in m: whether any decision behind it is an escalate.
func wantsExplanation(m attention.Message) bool {
	for _, d := range m.Decisions {
		if d.Disposition == proactive.DispEscalate {
			return true
		}
	}
	return false
}

// forModel is the items' candidates as the turn is given them. Quoted text did not originate
// here and is never given to a model. A turn that only words the message is not given the
// headline of an untrusted candidate either: those come from an outside source or from a
// turn that may have read one. told is how many candidates still say something.
func forModel(items []attention.Item, explain bool) (cands []proactive.Candidate, told int) {
	cands = make([]proactive.Candidate, len(items))
	for i, it := range items {
		c := it.Candidate
		c.Quote, c.TitleRest, c.Prose = "", "", ""
		if !explain && c.Trust == proactive.TrustUntrusted {
			c.Subject, c.Facts, c.Title = "", "", withheldOutside
			if it.AgentWritten {
				c.Title = withheldOwn
			}
		} else {
			told++
		}
		cands[i] = c
	}
	return cands, told
}

// TurnRequest is one request for a proactive model turn. It mirrors what the
// agent's RunProactiveTurn takes; the gateway adapts *agent.AgentLoop to
// TurnRunner, so this package never imports the agent.
type TurnRequest struct {
	Kind       proactive.TurnKind
	Prompt     string
	Candidates []proactive.Candidate
	// ForcedSkills is the de-duplicated, capped union of the candidates' forced
	// skills.
	ForcedSkills []string
	// Deadline and QueueWait are set for a message that may wait (attention.Message
	// QueueWait and TurnDeadline) and left zero otherwise, as Model is: the turn's
	// defaults apply.
	Deadline  time.Duration
	QueueWait time.Duration
	Model     proactive.ModelTier
	// DeliverNow is true when every decision behind the message is a notify or an
	// escalate, in a message that is not the digest: attention has decided to put
	// it in front of the owner now, so quiet hours were respected. InterventionID is
	// that message's ID. They are set by the Composer from the attention message,
	// never from anything a model said.
	DeliverNow     bool
	InterventionID string
	// Voice asks for the wording of a message and nothing else. The turn is offered
	// respond_proactive only, and DeliverNow and ForcedSkills are not set with it.
	Voice bool
}

// deliveredNow reports whether m is a message attention decided to deliver now:
// not the digest, with at least one decision, every one a notify or an escalate.
func deliveredNow(m attention.Message) bool {
	if m.Digest || len(m.Decisions) == 0 {
		return false
	}
	for _, d := range m.Decisions {
		if d.Disposition != proactive.DispNotify && d.Disposition != proactive.DispEscalate {
			return false
		}
	}
	return true
}

// TurnResult is what a proactive turn decided. Nothing in it has been delivered.
type TurnResult struct {
	Decisions        []proactive.Decision
	FinalText        string
	ContractViolated bool
}

// TurnRunner runs one proactive turn. It is read-only by construction (the
// agent's turn can call read tools and respond_proactive, nothing else), and it
// clamps every decision's severity to the candidates it was given.
type TurnRunner interface {
	RunProactiveTurn(ctx context.Context, req TurnRequest) (TurnResult, error)
}

// ComposerStats counts what the composer did with the groups it was given.
type ComposerStats struct {
	Composed uint64 // the message went out in the model's words
	Silent   uint64 // the model had nothing to add: the template went out as it was
	Failed   uint64 // the turn failed: the template went out as it was
	Refused  uint64 // the model's words failed validation twice: the template went out as it was
	Retried  uint64 // the model was asked a second time, because its words failed validation
	Skipped  uint64 // no turn was run: no budget, cognition off, or nothing it may be told
	// Protective counts groups with a protective Critical, handed over without a turn.
	Protective uint64
}

// Composer is the attention outbox's Composer. It asks one proactive turn to write the
// message in the agent's voice and hands the answer back as a note (Message.Note), which the
// outbox puts first, with the facts the code rendered under it. For a message with an
// escalate decision the turn also explains; for any other it may do nothing but word it
// (TurnRequest.Voice).
//
// What stays with the code: the facts, the severity, the dedup key, the intervention ID and
// the decisions of the message. The model's text leads the message as plain text, with no
// label, and so it must not be able to pass for system or product text or for an approval
// card, nor say what the facts do not. It is validated by attention.CheckVoice and refused,
// not repaired, when it fails; the outbox checks it again before it lays the message out.
// A refused text gets one more turn, in the same time limit and out of the same budget: a turn
// for the words alone (Voice), whatever the first one was, that is told by a fixed phrase
// which rule was broken and never sees the refused text.
//
// Every way the turn can fail leaves the template message to be delivered, so
// nothing is lost: an error, a timeout, a cancelled context, a turn the budget skipped, a
// model that answered in free text and said nothing, and a model that answered "silent".
// That last one is deliberate. The governor has already decided that the owner should hear
// about this; a model that finds nothing to say cannot veto it.
//
// A group with a protective Critical in it is never composed: it is delivered with
// the template at once, and Compose does not call the runner for it (the outbox
// does not even ask; this is the second lock on the same door). Attention decides
// a protective Critical that asks for composition "escalate", and a liquidation-
// class alert must not wait on a model call, nor be followed by a second message.
//
// One turn runs at a time: a second group waits for the first (and gives up if its
// context ends first), whichever goroutine of the outbox it comes from. A turn that may
// wait (attention.Message.QueueWait, the digest's) is ended with proactive.ErrGaveWay as
// soon as any other is asked for.
type Composer struct {
	// Thai, when set, says whether the owner is written to in Thai, at the time the turn
	// is asked for a note: the note is asked for in Thai then. Nil means English. It must
	// be cheap and do no I/O. Set it before the composer is used.
	Thai func() bool

	run TurnRunner
	sem chan struct{}

	mu      sync.Mutex
	waiting int                     // turns that may not wait, not yet started
	giveWay context.CancelCauseFunc // ends the running turn that may wait

	composed, silent, failed, refused, retried, skipped, protective atomic.Uint64
}

var _ attention.Composer = (*Composer)(nil)

// NewComposer returns a Composer over run.
func NewComposer(run TurnRunner) *Composer {
	return &Composer{run: run, sem: make(chan struct{}, 1)}
}

// Stats returns the counters.
func (c *Composer) Stats() ComposerStats {
	return ComposerStats{Composed: c.composed.Load(), Silent: c.silent.Load(), Failed: c.failed.Load(), Refused: c.refused.Load(), Retried: c.retried.Load(), Skipped: c.skipped.Load(), Protective: c.protective.Load()}
}

// Compose implements attention.Composer.
func (c *Composer) Compose(ctx context.Context, m attention.Message, items []attention.Item) (attention.Message, error) {
	if c.run == nil {
		return m, errors.New("compose: no turn runner")
	}
	for _, it := range items {
		if it.Candidate.Protective && it.Candidate.Severity == proactive.SeverityCritical {
			c.protective.Add(1)
			return m, nil // the template goes out as it is
		}
	}
	ctx, done, err := c.take(ctx, m.QueueWait > 0)
	if err != nil {
		c.failed.Add(1)
		return m, fmt.Errorf("compose: waiting for the previous turn: %w", err)
	}
	defer done()

	note, err := c.ask(ctx, m, items, wantsExplanation(m), "")
	if rule := attention.BrokenRule(err); rule != "" {
		// Refused, not repaired: what the owner reads is exactly what the model wrote, or
		// nothing of it. It is asked once more, for the words alone, in what is left of ctx.
		c.logRefused(m, rule, "asking once more")
		c.retried.Add(1)
		note, err = c.ask(ctx, m, items, false, rule)
		if err != nil {
			c.refused.Add(1)
			if again := attention.BrokenRule(err); again != "" {
				rule = again
			}
			c.logRefused(m, rule, thenTemplate)
			m.Why = wording.ReasonRefused
			return m, nil
		}
	}
	switch {
	case errors.Is(err, errNothingToTell):
		c.skipped.Add(1)
		m.Why = wording.ReasonUnsuitable
		return m, nil // there is nothing the model may be told: the template goes out
	case errors.Is(err, proactive.ErrTurnSkipped):
		c.skipped.Add(1)
		return m, fmt.Errorf("compose: %w", err)
	case err != nil:
		c.failed.Add(1)
		if errors.Is(context.Cause(ctx), proactive.ErrGaveWay) {
			return m, fmt.Errorf("compose: %w", proactive.ErrGaveWay)
		}
		return m, fmt.Errorf("compose: %w", err)
	case note == "":
		c.silent.Add(1)
		m.Why = wording.ReasonSilent
		return m, nil // the template stands; see the type comment
	}
	// The note is handed back as Message.Note, with the title and body as rendered: the
	// outbox puts it first and the code's sentences under it (see attention.LeadWithNote).
	out := m
	out.Note = note
	c.composed.Add(1)
	return out, nil
}

// take waits for the one turn. A turn that may wait is given a ctx that ends when another
// wants to run; done must be called when the turn is over.
func (c *Composer) take(ctx context.Context, mayWait bool) (context.Context, func(), error) {
	wanted := func(by int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.waiting += by
		if by > 0 && c.giveWay != nil {
			c.giveWay(proactive.ErrGaveWay)
		}
	}
	if !mayWait {
		wanted(1)
		defer wanted(-1)
	}
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return ctx, nil, context.Cause(ctx)
	}
	if !mayWait {
		return ctx, func() { <-c.sem }, nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.giveWay = cancel
	if c.waiting > 0 {
		cancel(proactive.ErrGaveWay)
	}
	return ctx, func() {
		c.mu.Lock()
		c.giveWay = nil
		c.mu.Unlock()
		cancel(nil)
		<-c.sem
	}, nil
}

// logRefused says which rule a text broke, and nothing of the text.
func (c *Composer) logRefused(m attention.Message, rule attention.Rule, then string) {
	fields := map[string]any{"intervention_id": m.InterventionID, "rule": string(rule)}
	if then == thenTemplate { // the one line that says why the template goes out (wording.Reason)
		fields["reason"] = string(wording.ReasonRefused)
	}
	logger.WarnCF("proactive", "model text refused; "+then, fields)
}

const thenTemplate = "delivering the template message"

var errNothingToTell = errors.New("nothing the model may be told")

// ask runs one turn for the words of m and returns them checked, "" when the model has
// none. broke is the rule the words of the turn before it broke, "" for the first turn. Only
// a turn that explains (explain) is granted more than the words.
func (c *Composer) ask(ctx context.Context, m attention.Message, items []attention.Item, explain bool, broke attention.Rule) (string, error) {
	cands, told := forModel(items, explain)
	if told == 0 {
		return "", errNothingToTell
	}
	req := TurnRequest{
		Kind:           proactive.TurnProactive,
		Prompt:         c.prompt(m.Digest, explain),
		Candidates:     cands,
		InterventionID: m.InterventionID,
		Voice:          !explain,
		QueueWait:      m.QueueWait,
		Deadline:       m.TurnDeadline,
	}
	if broke != "" {
		req.Prompt += fmt.Sprintf(againPrompt, broke.Phrase())
	}
	if explain {
		req.ForcedSkills, req.DeliverNow = forcedSkills(cands), deliveredNow(m)
	}
	res, err := c.run.RunProactiveTurn(ctx, req)
	if err != nil {
		return "", err
	}
	note, err := proseOf(res)
	if err != nil {
		return "", err
	}
	return note, attention.CheckVoice(note, items, c.Thai != nil && c.Thai())
}

// maxFactLines and maxOutside bound a message of code's that the agent may write.
const (
	maxFactLines = 20
	maxOutside   = 3
)

var _ wording.Writer = (*Composer)(nil)

// Write implements wording.Writer: it is the agent as the writer of a message that is not made
// of attention's candidates (the outbox asks Compose). It is the same turn, that may do
// nothing but word the message, and the same check. The turn is given the lines of facts, one
// candidate each; the message's text and its outside fields are not in the prompt. The owner
// gets the agent's words, then the facts and the outside fields, laid out by code, or the whole
// text of the message where it asks for that (Message.Whole).
//
// An error is why there are no words, a wording.Reason where there is one.
func (c *Composer) Write(ctx context.Context, m wording.Message) (wording.Written, error) {
	items, ok := itemsOf(m)
	if !ok {
		return wording.Written{}, wording.ReasonUnsuitable
	}
	ctx, cancel := context.WithTimeout(ctx, proactive.VoiceTotal)
	defer cancel()
	out, err := c.Compose(ctx, attention.Message{InterventionID: proactive.NewID()}, items)
	switch {
	case err != nil:
		return wording.Written{}, err
	case out.Note == "":
		return wording.Written{}, out.Why
	}
	if m.Whole {
		return wording.Written{Text: attention.LayWords(out.Note, m.Text), Words: out.Note}, nil
	}
	under := []string{strings.TrimSpace(m.Facts)}
	for _, f := range m.Outside {
		if lines := attention.QuoteLines(f.Text); lines != "" {
			under = append(under, f.Label+"\n"+lines)
		}
	}
	return wording.Written{Text: attention.LayWords(out.Note, under...), Words: out.Note}, nil
}

// itemsOf is the facts of m as items for the composer, and nothing else of m. It is not ok
// when the agent may not have the message: without facts, with facts or outside text that
// cannot be shown whole, or with outside text inside the facts.
func itemsOf(m wording.Message) ([]attention.Item, bool) {
	facts := strings.TrimSpace(m.Facts)
	lines := strings.Split(facts, "\n")
	if facts == "" || len(lines) > maxFactLines || len(m.Outside) > maxOutside {
		return nil, false
	}
	for _, f := range m.Outside {
		t := strings.TrimSpace(f.Text)
		if utf8.RuneCountInString(t) > proactive.MaxQuoteRunes || strings.Count(t, "\n") >= proactive.MaxQuoteLines ||
			t != "" && strings.Contains(facts, t) {
			return nil, false
		}
	}
	items := make([]attention.Item, len(lines))
	for i, l := range lines {
		if utf8.RuneCountInString(l) > proactive.MaxFactsRunes {
			return nil, false
		}
		ev := map[string]any{"direction": m.Direction}
		if m.Already {
			ev[proactive.EvidenceAlready] = true
		}
		if m.Side != "" {
			ev[proactive.EvidenceSide] = m.Side
		}
		if m.Outcome != "" {
			ev[proactive.EvidenceOutcome] = m.Outcome
		}
		items[i] = attention.Item{Say: m.Say, Candidate: proactive.Candidate{
			ID: fmt.Sprintf("m%d", i+1), TriggerID: string(m.Kind), Severity: proactive.SeverityNotice,
			Title: l, Facts: l, Evidence: ev, Trust: proactive.TrustExchange,
		}}
	}
	return items, true
}

// forcedSkills is the union of the candidates' forced skills, in first-seen
// order, without repeats or blanks, each name at most maxSkillNameRunes long and
// at most maxForcedSkills in all.
func forcedSkills(cands []proactive.Candidate) []string {
	var out []string
	seen := map[string]bool{}
	for _, c := range cands {
		for _, s := range c.ForcedSkills {
			s = attention.CleanLine(s, maxSkillNameRunes)
			if s == "" || seen[s] {
				continue
			}
			if len(out) >= maxForcedSkills {
				return out
			}
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// proseOf is the text the turn's decisions add: a notify, ask or propose
// decision contributes its text (and an ask its question), a silent one nothing.
// Each part must be one plain paragraph (see cleanNote); one that is not refuses
// the whole note rather than being stripped.
func proseOf(res TurnResult) (string, error) {
	var parts []string
	for _, d := range res.Decisions {
		if d.Kind == proactive.DecideSilent {
			continue
		}
		t, err := cleanNote(d.Text)
		if err != nil {
			return "", err
		}
		if t != "" {
			parts = append(parts, t)
		}
		if d.Kind == proactive.DecideAsk {
			q, err := cleanNote(d.Question)
			if err != nil {
				return "", err
			}
			if q != "" {
				parts = append(parts, q)
			}
		}
	}
	out := strings.Join(parts, " ")
	// The parts are checked one by one and again joined: a refusal can span two of them.
	if err := attention.CheckNote(out); err != nil {
		return "", err
	}
	return out, nil
}

// cleanNote trims s and applies attention.CheckNote: one plain paragraph of at most
// composeProseRunes characters that cannot pass for system text or a card. A newline is
// refused because it would let the model start a line of its own ("SYSTEM: ...").
func cleanNote(s string) (string, error) {
	s = strings.TrimSpace(s)
	if err := attention.CheckNote(s); err != nil {
		return "", err
	}
	return s, nil
}
