package wording

import (
	"context"
	"maps"
	"sync"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// Desk gives each message to the writer the owner chose for its kind, and keeps count. It is
// safe for concurrent use once its fields are set. A nil Desk writes from the template.
type Desk struct {
	// By is the owner's setting. Nil means the agent for every switchable kind.
	By func(Kind) By
	// Agent is the agent's writer; nil when there is none.
	Agent Writer
	// OwnerChat says whether a chat is one of the owner's. Nil means none is.
	OwnerChat func(channel, chatID string) bool
	// Blocked is why the agent can write nothing at present (ReasonOff, ReasonNoOwner), "" when
	// it can. Nil means nothing is in its way.
	Blocked func() Reason
	// Room takes one of the MaxWordedADay messages about per that the agent writes today, and is
	// false when there is none left. Nil means no bound.
	Room func(k Kind, per string) bool
	// Count records who wrote a message of kinds that was the agent's to write: "" for the
	// agent, else why the template stood in for it. Nil keeps no count.
	Count func(why Reason, kinds ...Kind)
}

var _ Writer = (*Desk)(nil)

// AgentWrites reports whether k is the agent's to write, by the kind and the setting.
func (d *Desk) AgentWrites(k Kind) bool {
	switch s, ok := Of(k); {
	case !ok || s.Choice == CodeOnly:
		return false
	case s.Choice == AgentOnly || d == nil || d.By == nil:
		return true
	default:
		return d.By(k) == ByAgent
	}
}

// Obstacle is what Blocked says.
func (d *Desk) Obstacle() Reason {
	if d == nil || d.Blocked == nil {
		return ""
	}
	return d.Blocked()
}

// Note counts a message of kinds that went out and was the agent's to write.
func (d *Desk) Note(why Reason, kinds ...Kind) {
	if d != nil && d.Count != nil {
		d.Count(why, kinds...)
	}
}

// Sent counts a message of k that Write wrote and that has gone out.
func (d *Desk) Sent(w Written, k Kind) {
	// The log says why code wrote it, and none of the text. A writer that refused its own words
	// has logged that.
	if d != nil && w.Why != "" && w.Why != ReasonRefused {
		logger.InfoCF("wording", "the agent did not write this message; the template was sent",
			map[string]any{"kind": string(k), "reason": string(w.Why)})
	}
	if w.Words != "" || w.Why != "" {
		d.Note(w.Why, k)
	}
}

// Write writes m. It does not send it: Sent is for once it has gone out. It always has a text
// when m has one, and asks a model only for a message to the owner that the agent is to write.
func (d *Desk) Write(ctx context.Context, m Message) (Written, error) {
	if d == nil || !d.AgentWrites(m.Kind) {
		return Template{}.Write(ctx, m)
	}
	why := d.Obstacle()
	switch {
	case why != "":
	case d.OwnerChat == nil || !d.OwnerChat(m.Channel, m.ChatID):
		why = ReasonOtherChat
	case d.Agent == nil:
		why = ReasonOff
	case m.AtOnce:
		why = ReasonAtOnce
	case m.Per != "" && d.Room != nil && !d.Room(m.Kind, m.Per):
		why = ReasonOften
	default:
		return WithFallback(d.Agent, Template{}).Write(ctx, m)
	}
	w, err := Template{}.Write(ctx, m)
	w.Why = why
	return w, err
}

// Count is how the messages of one kind that were the agent's to write went out on a day.
type Count struct {
	Agent    int            `json:"agent"`
	Template map[Reason]int `json:"template,omitempty"` // by reason
	// Last is the reason of the latest one, "" when the agent wrote it.
	Last Reason `json:"last,omitempty"`
}

// Tally counts for one day at a time, in memory. The zero value is ready.
type Tally struct {
	mu    sync.Mutex
	day   string
	n     map[Kind]Count
	taken map[string]int
}

// on starts a new day. The caller holds t.mu.
func (t *Tally) on(day string) {
	if t.day != day || t.n == nil {
		t.day, t.n, t.taken = day, map[Kind]Count{}, map[string]int{}
	}
}

// Take is Desk.Room for day.
func (t *Tally) Take(day string, k Kind, per string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.on(day)
	key := string(k) + ":" + per
	if t.taken[key] >= MaxWordedADay {
		return false
	}
	t.taken[key]++
	return true
}

// Add counts one message of kinds on day; why is "" when the agent wrote it.
func (t *Tally) Add(day string, why Reason, kinds ...Kind) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.on(day)
	for _, k := range kinds {
		c := t.n[k]
		if c.Last = why; why == "" {
			c.Agent++
		} else {
			if c.Template == nil {
				c.Template = map[Reason]int{}
			}
			c.Template[why]++
		}
		t.n[k] = c
	}
}

// On is a copy of the counts of day.
func (t *Tally) On(day string) map[Kind]Count {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[Kind]Count{}
	if t.day == day {
		for k, c := range t.n {
			c.Template = maps.Clone(c.Template)
			out[k] = c
		}
	}
	return out
}
