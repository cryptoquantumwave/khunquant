package wording

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Message is one message that code has written and is about to send.
type Message struct {
	Kind Kind
	// Text is the template: what is sent, to the letter, when code writes the message.
	Text string
	// Facts is what Text says in compact lines, one a thing, for under the agent's words. It
	// is all the agent is told, so it is built by code from numbers, closed words and
	// validated names; Text is not given to it. Without it, or with a line over
	// proactive.MaxFactsRunes, code writes the message.
	Facts string
	// Direction is "up" or "down" when the facts went one way: the agent may not say the
	// opposite.
	Direction string
	// Already says that nobody saw it happen, so the agent may not tell it as new.
	Already bool
	// Outside is what in Text did not originate in this process: a note a person typed, a
	// name, an error. The agent is told none of it; code shows it under the facts.
	Outside []Field
	// Whole has all of Text under the agent's words, in place of the Facts and the Outside:
	// for money the facts are the full message.
	Whole bool
	// Side ("buy" or "sell") and Outcome (proactive.OutcomeDone and so on) are of the order the
	// message is about: the words may not say another. Say is what else they may not leave
	// out, each entry with the forms one of which is enough.
	Side, Outcome string
	Say           [][]string
	// AtOnce has code write the message because it may not wait: an earlier try of it failed,
	// or nothing would send it again if the process ended meanwhile.
	AtOnce bool
	// Per names what the message is about when that can make many a day ("plan 3"): the agent
	// writes the first MaxWordedADay of them, code the rest.
	Per string
	// Channel and ChatID are where the message goes. The agent writes to the owner only.
	Channel, ChatID string
}

// MaxWordedADay is how many messages about one thing (Message.Per) the agent writes in a day. A
// plan that buys once a day has a receipt, and a run or two that goes wrong; one that is
// checked every few minutes would use up the budget of everything else.
const MaxWordedADay = 3

// rePlainName is a symbol or a provider as the tools store them.
var rePlainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9/:._-]{0,39}$`)

// PlainName reports whether a symbol or a provider that is kept in a file or a database may
// stand in the Facts: anybody with the workspace can write those.
func PlainName(s string) bool { return rePlainName.MatchString(s) }

// Field is a piece of outside text and the words code puts before it.
type Field struct{ Label, Text string }

// Written is a message as it is sent.
type Written struct {
	Text string
	// Words are the agent's words that Text opens with, "" when code wrote it all.
	Words string
	// Why is the reason code wrote what the agent should have written, "" otherwise.
	Why Reason
}

// Writer writes a message. An error means it has no text for this one; a Reason says why.
type Writer interface {
	Write(ctx context.Context, m Message) (Written, error)
}

// Template is the writer that is code.
type Template struct{}

func (Template) Write(_ context.Context, m Message) (Written, error) {
	return Written{Text: m.Text}, nil
}

// Reason is why a message the agent should have written went out from its template.
type Reason string

const (
	ReasonBudget     Reason = "budget"        // the cognition budget had nothing left for it
	ReasonOff        Reason = "cognition_off" // no cognition: the agent's words need a budget
	ReasonNoOwner    Reason = "no_owner"
	ReasonOtherChat  Reason = "other_chat" // not a chat of the owner's
	ReasonBusy       Reason = "busy"       // another message was waiting, or the model was taken
	ReasonSlow       Reason = "slow"
	ReasonFailed     Reason = "failed"
	ReasonRefused    Reason = "refused" // the words broke a rule, twice
	ReasonSilent     Reason = "silent"  // the model had nothing to say
	ReasonUnsuitable Reason = "unsuitable" // nothing in it may be told to a model
	ReasonOften      Reason = "often"      // Per had its messages in the agent's words today
	ReasonAtOnce     Reason = "at_once"    // it could not wait: an earlier try failed, or nothing else would send it
)

func (r Reason) Error() string { return "the agent did not write it: " + string(r) }

// ReasonOf reads the reason out of a writer's error.
func ReasonOf(err error) Reason {
	var r Reason
	switch {
	case errors.As(err, &r):
		return r
	case errors.Is(err, proactive.ErrBudgetSpent):
		return ReasonBudget
	case errors.Is(err, proactive.ErrTurnSkipped), errors.Is(err, proactive.ErrModelBusy):
		return ReasonBusy
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return ReasonSlow
	}
	return ReasonFailed
}

// WithFallback writes with agent and, whatever becomes of that, with template: an error, a
// panic and no text at all are the same to the owner, who gets one whole message.
func WithFallback(agent, template Writer) Writer { return fallback{agent, template} }

type fallback struct{ agent, template Writer }

func (f fallback) Write(ctx context.Context, m Message) (Written, error) {
	w, err := try(ctx, f.agent, m)
	if err == nil && w.Text != "" {
		return w, nil
	}
	why := ReasonSilent
	if err != nil {
		why = ReasonOf(err)
	}
	w, err = f.template.Write(ctx, m)
	w.Why = why
	return w, err
}

func try(ctx context.Context, w Writer, m Message) (out Written, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("writer panicked: %v", r)
		}
	}()
	return w.Write(ctx, m)
}
