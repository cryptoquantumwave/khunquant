package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

const (
	// composeProseRunes caps the prose a model turn may add to a message.
	composeProseRunes = attention.MaxNoteRunes

	// maxForcedSkills and maxSkillNameRunes bound the skills a compose turn
	// carries in full.
	maxForcedSkills   = 4
	maxSkillNameRunes = 64

	// composePrompt is the task of a compose turn. The runtime adds its own
	// contract before it and the candidate list after it.
	composePrompt = "The candidates below were judged worth telling the owner about. " +
		"Their headlines and figures are written by code and are not yours to restate or to change. " +
		"In at most three plain sentences, say why they matter together and what, if anything, the owner " +
		"could look at next. Do not invent figures. Answer through respond_proactive."

	// openingPrompt is the task of the turn that writes the first words of a grouped
	// message. The runtime's contract, which comes before it, says that most wake-ups end
	// silent; this one follows a decision to send.
	openingPrompt = "The system is about to send the owner one chat message that lists the candidates below, " +
		"each with its own facts, written by code. That is decided: do not answer silent. Write only how that " +
		"message begins: one or two sentences, the way you, with the character SOUL.md gives you, would start a " +
		"message to this owner about these things today. The list follows right under your words, so do not " +
		"repeat it, summarise it item by item or count it, and name no figures. No heading, no list, no advice " +
		"and no question. Answer with one respond_proactive call: decision notify, your words as text, and no " +
		"candidate_ids."
	openingInThai    = " Write it in Thai."
	openingInEnglish = " Write it in English."

	// composeVoiceTH and composeVoiceEN tell the turn the owner's language and tone, so
	// that it has no reason to look the profile up: the code read the language and the
	// voice is the one the code-written headlines use.
	composeVoiceTH = " Write the note in Thai, in the same polite, plain register as the headlines " +
		"(a chat message to the owner, with the polite particles they use). The owner's profile is " +
		"already in your context; you do not need get_profile for the language or tone."
	composeVoiceEN = " Write the note in English, in a calm, plain, personal tone, like a chat message " +
		"to the owner. The owner's profile is already in your context; you do not need get_profile " +
		"for the language or tone."
)

// prompt is the task of a compose turn, with the owner's language and tone.
func (c *Composer) prompt(opening bool) string {
	thai := c.Thai != nil && c.Thai()
	switch {
	case opening && thai:
		return openingPrompt + openingInThai
	case opening:
		return openingPrompt + openingInEnglish
	case thai:
		return composePrompt + composeVoiceTH
	}
	return composePrompt + composeVoiceEN
}

// isOpening reports whether m is composed for its opening only: no decision behind it is an
// escalate, so attention asked for no explanation of anything in it.
func isOpening(m attention.Message) bool {
	for _, d := range m.Decisions {
		if d.Disposition == proactive.DispEscalate {
			return false
		}
	}
	return true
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
	// Deadline and Model are left zero by the Composer: the turn's defaults apply.
	Deadline time.Duration
	Model    proactive.ModelTier
	// DeliverNow is true when every decision behind the message is a notify or an
	// escalate, in a message that is not the digest: attention has decided to put
	// it in front of the owner now, so quiet hours were respected. InterventionID is
	// that message's ID. They are set by the Composer from the attention message,
	// never from anything a model said.
	DeliverNow     bool
	InterventionID string
	// Opening asks for the first words of a grouped message and nothing else. The turn is
	// offered respond_proactive only, and DeliverNow and ForcedSkills are not set with it.
	Opening bool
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
	Composed uint64 // prose was added to the template
	Silent   uint64 // the model had nothing to add: the template went out as it was
	Failed   uint64 // the turn failed: the template went out as it was
	Refused  uint64 // the model's note failed validation: the template went out without it
	// Protective counts groups with a protective Critical, handed over without a turn.
	Protective uint64
}

// Composer is the attention outbox's Composer. For a message with an escalate decision it
// asks one proactive turn to explain it; for a group without one it asks only for an
// opening (TurnRequest.Opening). It hands the answer back as a note (Message.Note), which
// the outbox puts first, with the sentences the code rendered under it.
//
// What stays with the code: the title, the evidence, the severity, the dedup key,
// the intervention ID and the decisions of the message. The model's text is a note,
// nothing else: it leads the message as plain text, with no label, and so it must not be
// able to pass for system or product text or for an approval card. It is validated by
// attention.CheckNote (one plain paragraph, capped, no role voice, no instruction to
// approve or answer, no link, no card code) and refused, not repaired, when it fails;
// the outbox checks it again before it lays the message out.
//
// Every way the turn can fail leaves the template message to be delivered, so
// nothing is lost: an error, a timeout, a cancelled context, a model that
// answered in free text and said nothing, and a model that answered "silent".
// That last one is deliberate. Escalation means the governor has already decided
// the owner should hear about this; a model that finds nothing to add cannot
// veto it, it only declines to add prose.
//
// A group with a protective Critical in it is never composed: it is delivered with
// the template at once, and Compose does not call the runner for it (the outbox
// does not even ask; this is the second lock on the same door). Attention decides
// a protective Critical that asks for composition "escalate", and a liquidation-
// class alert must not wait on a model call, nor be followed by a second message.
//
// One turn runs at a time: a second group waits for the first (and gives up if its
// context ends first), whichever goroutine of the outbox it comes from.
type Composer struct {
	// Thai, when set, says whether the owner is written to in Thai, at the time the turn
	// is asked for a note: the note is asked for in Thai then. Nil means English. It must
	// be cheap and do no I/O. Set it before the composer is used.
	Thai func() bool

	run TurnRunner
	sem chan struct{}

	composed, silent, failed, refused, protective atomic.Uint64
}

var _ attention.Composer = (*Composer)(nil)

// NewComposer returns a Composer over run.
func NewComposer(run TurnRunner) *Composer {
	return &Composer{run: run, sem: make(chan struct{}, 1)}
}

// Stats returns the counters.
func (c *Composer) Stats() ComposerStats {
	return ComposerStats{Composed: c.composed.Load(), Silent: c.silent.Load(), Failed: c.failed.Load(), Refused: c.refused.Load(), Protective: c.protective.Load()}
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
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		c.failed.Add(1)
		return m, fmt.Errorf("compose: waiting for the previous turn: %w", ctx.Err())
	}

	cands := make([]proactive.Candidate, len(items))
	for i, it := range items {
		cands[i] = it.Candidate
		// Quoted text did not originate here and is never given to a model: the
		// turn's candidate list carries ids, titles and the like, and the request
		// does not carry the quote at all.
		cands[i].Quote = ""
	}
	req := TurnRequest{
		Kind:           proactive.TurnProactive,
		Prompt:         c.prompt(isOpening(m)),
		Candidates:     cands,
		InterventionID: m.InterventionID,
		Opening:        isOpening(m),
	}
	if !req.Opening {
		req.ForcedSkills, req.DeliverNow = forcedSkills(cands), deliveredNow(m)
	}
	res, err := c.run.RunProactiveTurn(ctx, req)
	if err != nil {
		c.failed.Add(1)
		return m, fmt.Errorf("compose: %w", err)
	}

	prose, perr := proseOf(res)
	if perr != nil {
		// Refused, not repaired: what the owner reads is exactly what the model
		// wrote, or nothing of it. The template goes out as it is.
		c.refused.Add(1)
		logger.WarnCF("proactive", "model note refused; delivering the message without it",
			map[string]any{"intervention_id": m.InterventionID, "reason": perr.Error()})
		return m, nil
	}
	if prose == "" {
		c.silent.Add(1)
		return m, nil // the template stands; see the type comment
	}
	// The note is handed back as Message.Note, with the title and body as rendered: the
	// outbox puts it first and the code's sentences under it (see attention.LeadWithNote).
	out := m
	out.Note = prose
	c.composed.Add(1)
	return out, nil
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
