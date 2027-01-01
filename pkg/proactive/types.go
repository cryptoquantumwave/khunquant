// Package proactive is the shared vocabulary of KhunQuant's proactive agent:
// the small set of types that triggers, attention, notification and the agent
// loop all exchange.
//
// It imports nothing outside the standard library. That is a hard rule, not a
// preference: pkg/bus and pkg/events import this package, so any dependency
// added here risks an import cycle through the rest of the tree.
package proactive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// enumNames is the stable text form of an int-backed enumeration, indexed by
// value. The names are what gets stored and logged, so they are part of the
// on-disk format: never rename or reorder them.
type enumNames []string

// name returns the text form of v, or a "kind(n)" placeholder when v is out of
// range. The placeholder never parses back, so it cannot be mistaken for data.
func (e enumNames) name(kind string, v int) string {
	if v >= 0 && v < len(e) {
		return e[v]
	}
	return kind + "(" + strconv.Itoa(v) + ")"
}

// parse resolves a case-insensitive name. An unknown name is an error rather
// than a silent zero value: a typo in stored data must not quietly become the
// lowest severity or the least trusted source.
func (e enumNames) parse(kind, text string) (int, error) {
	t := strings.ToLower(strings.TrimSpace(text))
	for i, n := range e {
		if n == t {
			return i, nil
		}
	}
	return 0, fmt.Errorf("proactive: unknown %s %q", kind, text)
}

// marshal returns the quoted name, or an error for an out-of-range value.
func (e enumNames) marshal(kind string, v int) ([]byte, error) {
	if v < 0 || v >= len(e) {
		return nil, fmt.Errorf("proactive: cannot marshal %s", e.name(kind, v))
	}
	return []byte(strconv.Quote(e[v])), nil
}

// unmarshalJSON accepts either the quoted name or the integer form. ok is
// false for JSON null, which by convention leaves the receiver unchanged.
func (e enumNames) unmarshalJSON(kind string, data []byte) (v int, ok bool, err error) {
	data = bytes.TrimSpace(data)
	if string(data) == "null" {
		return 0, false, nil
	}
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return 0, false, fmt.Errorf("proactive: %s: %w", kind, err)
		}
		v, err = e.parse(kind, s)
		return v, err == nil, err
	}
	var n int
	if err := json.Unmarshal(data, &n); err != nil {
		return 0, false, fmt.Errorf("proactive: %s must be a name or an integer, got %s", kind, data)
	}
	if n < 0 || n >= len(e) {
		return 0, false, fmt.Errorf("proactive: %s %d out of range", kind, n)
	}
	return n, true, nil
}

var severityNames = enumNames{"info", "notice", "warning", "critical"}

// Severity orders how urgently something deserves the owner's attention.
type Severity int

const (
	SeverityInfo     Severity = iota // digest material
	SeverityNotice                   // worth a message in active hours, within budget
	SeverityWarning                  // message in active hours, may exceed budget by 1
	SeverityCritical                 // protective: bypasses quiet hours and budget
)

// String returns the lower-case name ("info", "notice", "warning", "critical").
func (s Severity) String() string { return severityNames.name("severity", int(s)) }

// ParseSeverity parses a severity name, case-insensitively. Unknown text is an
// error, never SeverityInfo.
func ParseSeverity(text string) (Severity, error) {
	v, err := severityNames.parse("severity", text)
	return Severity(v), err
}

// MarshalText implements encoding.TextMarshaler.
func (s Severity) MarshalText() ([]byte, error) {
	b, err := severityNames.marshal("severity", int(s))
	if err != nil {
		return nil, err
	}
	return b[1 : len(b)-1], nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Severity) UnmarshalText(text []byte) error {
	v, err := ParseSeverity(string(text))
	if err != nil {
		return err
	}
	*s = v
	return nil
}

// MarshalJSON encodes the lower-case name.
func (s Severity) MarshalJSON() ([]byte, error) { return severityNames.marshal("severity", int(s)) }

// UnmarshalJSON accepts the name or, for older stored data, the integer.
func (s *Severity) UnmarshalJSON(data []byte) error {
	v, ok, err := severityNames.unmarshalJSON("severity", data)
	if err != nil || !ok {
		return err
	}
	*s = Severity(v)
	return nil
}

var trustNames = enumNames{"untrusted", "exchange", "system", "user_authored"}

// Trust is the provenance of the data that produced a candidate or action.
type Trust int

const (
	TrustUntrusted    Trust = iota // web, news, forwarded text, external triggers
	TrustExchange                  // structured data returned by an exchange API
	TrustSystem                    // computed by KhunQuant from trusted inputs
	TrustUserAuthored              // the owner said/typed/confirmed it
)

// MinTrust returns the lowest of ts: a value derived from several inputs is
// only as trustworthy as its least trustworthy input. With no arguments it
// returns TrustUntrusted, so a caller that forgot to supply inputs fails
// closed.
func MinTrust(ts ...Trust) Trust {
	if len(ts) == 0 {
		return TrustUntrusted
	}
	m := ts[0]
	for _, t := range ts[1:] {
		if t < m {
			m = t
		}
	}
	return m
}

// String returns the lower-case name ("untrusted", "exchange", "system",
// "user_authored").
func (t Trust) String() string { return trustNames.name("trust", int(t)) }

// ParseTrust parses a trust name, case-insensitively. Unknown text is an
// error, never TrustUntrusted.
func ParseTrust(text string) (Trust, error) {
	v, err := trustNames.parse("trust", text)
	return Trust(v), err
}

// MarshalText implements encoding.TextMarshaler.
func (t Trust) MarshalText() ([]byte, error) {
	b, err := trustNames.marshal("trust", int(t))
	if err != nil {
		return nil, err
	}
	return b[1 : len(b)-1], nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (t *Trust) UnmarshalText(text []byte) error {
	v, err := ParseTrust(string(text))
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// MarshalJSON encodes the lower-case name.
func (t Trust) MarshalJSON() ([]byte, error) { return trustNames.marshal("trust", int(t)) }

// UnmarshalJSON accepts the name or, for older stored data, the integer.
func (t *Trust) UnmarshalJSON(data []byte) error {
	v, ok, err := trustNames.unmarshalJSON("trust", data)
	if err != nil || !ok {
		return err
	}
	*t = Trust(v)
	return nil
}

// ErrTurnSkipped is the error of a model turn the cognition scheduler chose not
// to run or to finish: its budget is spent, its queue is full, or it yielded the
// model (ErrTurnYielded, which a yielded turn wraps as well). It is not a failure
// of the turn: callers that count failures must not count it, and callers with a
// template deliver that.
var ErrTurnSkipped = errors.New("proactive: turn skipped by the cognition scheduler")

// ErrBudgetSpent is ErrTurnSkipped when it was the budget that had nothing left.
var ErrBudgetSpent = fmt.Errorf("%w: its budget is spent", ErrTurnSkipped)

// ErrModelBusy is wrapped by the error of a turn that gave up waiting for the model.
var ErrModelBusy = errors.New("the model was busy")

// ErrTurnYielded says a heartbeat sweep stood down between two model calls
// because a compose turn was waiting for the model. It always travels wrapped
// together with ErrTurnSkipped, so callers that only test for a skip treat it as
// one; a caller that reports why can tell the two apart.
var ErrTurnYielded = errors.New("proactive: turn yielded the model to a queued compose turn")

// Time a model note may take. They live here so that the agent's scheduler wait,
// the agent's turn deadline and the attention outbox's composeTimeout are one set
// of figures, not three that drift. The outbox's lease arithmetic (maxQueueAge +
// composeTimeout + deliverTimeout inside pendingLease) rests on ComposeTotal alone.
const (
	// DefaultTurnDeadline bounds a proactive turn from the moment it starts to
	// run, when its caller names no other.
	DefaultTurnDeadline = 60 * time.Second
	// ComposeQueueWait is how long the turn that writes the model's note on an
	// escalated alert may wait for the model slot (a heartbeat sweep may hold it)
	// before it gives up and the template goes out alone. It is not model time: the
	// turn's own deadline starts when it gets the slot, so a wait does not eat it
	// (only ComposeTotal does).
	ComposeQueueWait = 45 * time.Second
	// VoiceTotal bounds the turn that writes an ordinary message in the agent's voice, its
	// wait for the model included: the owner's own price alert goes through it, and the
	// message the code wrote is complete without it. VoiceQueueWait is the part of it that
	// may go to waiting for the model slot; the rest is enough for one call of a model
	// that thinks first.
	VoiceTotal     = 45 * time.Second
	VoiceQueueWait = 20 * time.Second
	// ComposeTotal bounds a whole compose call, the wait and the turn together. It
	// is what the outbox allows one composition (composeTimeout), so a note that
	// waited the whole ComposeQueueWait still has ComposeTotal - ComposeQueueWait
	// to be written, and one that did not wait has DefaultTurnDeadline.
	ComposeTotal = 90 * time.Second

	// The daily digest is not urgent and may wait for its words: DigestQueueWait for the
	// model slot (a scheduled job may hold it for minutes) and then DigestTurnDeadline
	// for the turn. DigestVoiceTotal bounds all the tries of one hand-out together. With
	// the delivery after it, it must stay well under the time the digest is handed out
	// again (attention's digestRetry).
	DigestQueueWait    = 5 * time.Minute
	DigestTurnDeadline = 90 * time.Second
	DigestVoiceTotal   = DigestQueueWait + DigestTurnDeadline
)

// ErrGaveWay says that a turn that may wait (the digest's) was ended because something
// that may not wait wanted the model or the ordinary lane.
var ErrGaveWay = errors.New("gave way to another message")

// TurnKind classifies every LLM turn; tool ceilings and budgets key on it.
type TurnKind string

const (
	TurnUser             TurnKind = "user"
	TurnProactive        TurnKind = "proactive"        // composes a message for candidates
	TurnHeartbeatLegacy  TurnKind = "heartbeat_legacy" // HEARTBEAT.md turn until MR-213
	TurnCronLegacy       TurnKind = "cron_legacy"      // non-migrated cron agent jobs
	TurnApprovalFollowUp TurnKind = "approval_followup"
	TurnReflection       TurnKind = "reflection"
	TurnSubTurn          TurnKind = "subturn"
)

var composeNames = enumNames{"template", "llm"}

// ComposeMode says how a candidate's message is produced.
type ComposeMode int

const (
	ComposeTemplate ComposeMode = iota // rendered from a template, no LLM
	ComposeLLM                         // worth an explanation: wake the LLM
)

// String returns the lower-case name ("template", "llm").
func (c ComposeMode) String() string { return composeNames.name("compose mode", int(c)) }

// ParseComposeMode parses a compose-mode name, case-insensitively. Unknown
// text is an error, never ComposeTemplate.
func ParseComposeMode(text string) (ComposeMode, error) {
	v, err := composeNames.parse("compose mode", text)
	return ComposeMode(v), err
}

// MarshalText implements encoding.TextMarshaler.
func (c ComposeMode) MarshalText() ([]byte, error) {
	b, err := composeNames.marshal("compose mode", int(c))
	if err != nil {
		return nil, err
	}
	return b[1 : len(b)-1], nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (c *ComposeMode) UnmarshalText(text []byte) error {
	v, err := ParseComposeMode(string(text))
	if err != nil {
		return err
	}
	*c = v
	return nil
}

// MarshalJSON encodes the lower-case name.
func (c ComposeMode) MarshalJSON() ([]byte, error) {
	return composeNames.marshal("compose mode", int(c))
}

// UnmarshalJSON accepts the name or, for older stored data, the integer.
func (c *ComposeMode) UnmarshalJSON(data []byte) error {
	v, ok, err := composeNames.unmarshalJSON("compose mode", data)
	if err != nil || !ok {
		return err
	}
	*c = ComposeMode(v)
	return nil
}

// Bounds on Candidate.Detail. The trigger registry refuses a candidate over them,
// and attention renders at most MaxDetailLines lines of it.
const (
	MaxDetailRunes = 600
	MaxDetailLines = 6
)

// Bounds on Candidate.Quote, next to Detail's. The trigger registry refuses a
// candidate over them.
const (
	MaxQuoteRunes = 600
	MaxQuoteLines = 6
)

// MaxFactsRunes bounds Candidate.Facts.
const MaxFactsRunes = 200

// EvidenceAlready is the Evidence key, set to true, of an alert whose condition held before
// it was looked at: nobody saw it begin, so no text may say that it has just happened.
const EvidenceAlready = "already"

// The Evidence keys of a message about an order: its side ("buy" or "sell") and what became
// of it, by which attention.CheckVoice judges words about it.
const (
	EvidenceSide    = "order_side"
	EvidenceOutcome = "order_outcome"

	OutcomeDone = "done" // it filled
	OutcomeNone = "none" // no order was placed
	OutcomeOpen = "open" // anything else: nothing is known to have filled, or not all of it
)

// Candidate is "something might deserve attention", produced by triggers (or,
// in Phase 1, by a heartbeat turn's respond_proactive call).
type Candidate struct {
	ID         string // ULID
	TriggerID  string // "price_cross:<id>", "dn:12", "heartbeat"
	DedupKey   string // stable per situation, e.g. "drawdown:portfolio:tier2"
	Severity   Severity
	Protective bool    // margin / liquidation / stop-loss
	Salience   float64 // 0..1
	Subject    string  // "BTC/USDT", "plan:12", "portfolio"
	Title      string  // template-rendered headline (no LLM)
	// Detail is template-rendered evidence lines built by code, never model text.
	// Attention puts it under the title (see attention.renderGroup); the trigger
	// registry refuses more than MaxDetailRunes characters or MaxDetailLines lines.
	Detail string
	// Facts is the candidate as one compact line of figures ("SUI/THB · RSI(14) 15m 70.38 ·
	// line 70 · Bitkub"). It stands in place of the Title when the message opens in the
	// agent's own words, and it is given to the model that writes them. So it is built by
	// code from numbers, closed words and validated names only, never from text of outside.
	// The Detail follows it, unless FactsWhole says that the line covers the Detail too.
	// Empty means the Title is shown under the agent's words. At most MaxFactsRunes
	// characters.
	Facts      string
	FactsWhole bool
	// Quote is text that did not originate in this process (an external trigger's
	// message, the note of an alert), already cleaned by the trigger to plain lines.
	// It is shown to the owner under Detail as quoted lines; it is NEVER written into
	// the owner's session and never given to a model. The registry refuses more than
	// MaxQuoteRunes characters or MaxQuoteLines lines, and control characters.
	Quote string
	// Source says who suggested the memory a memory-suggestion candidate announces ("the
	// assistant", "you", or a person's cleaned name and channel). It is built by code from
	// the stored proposal and shown by the digest on a line of its own.
	Source      string
	Evidence    map[string]any // numbers for templates; never restated by the LLM
	IntentID    string
	Trust       Trust
	Compose     ComposeMode   // ComposeTemplate (no LLM) | ComposeLLM (worth an explanation)
	DedupWindow time.Duration // 0 = attention default (MR-208)
	At          time.Time
	Shadow      bool // produced by a shadow-mode trigger
	// OwnerRequested says the owner asked for exactly this: the candidate is the firing
	// of an alert the owner set (a price or an indicator crossing made by the alert
	// tools, or migrated from the owner's own alert job). Attention does not hold it
	// for the digest in quiet hours, does not inhibit it and does not hold it to the
	// daily budget; every other rule applies to it as to any other candidate. It is a mark set by code and never text: it is not given to a model,
	// no model decision can set it, and the trigger registry clears it from any
	// candidate whose spec is not one of those alerts (see triggers.OwnerAlertSpec).
	OwnerRequested bool
	// AgentWritten says that Title is the agent's own sentence and not code's (attention.Item,
	// which sets it): a digest of such sentences alone is laid out as chat. It is not a mark of
	// trust and changes nothing about what a model may be told.
	AgentWritten bool `json:"AgentWritten,omitzero"`
	// TitleRest and Prose are the rest of such a message (attention.Item), kept for that
	// digest. Like Title they are the model's text: never given to a model.
	TitleRest string `json:"TitleRest,omitzero"`
	Prose     string `json:"Prose,omitzero"`
	// AskedAt is when the owner set the alert, with OwnerRequested. A notice from before it
	// is no answer to the alert, so attention does not take the firing for a repeat of one.
	AskedAt time.Time `json:"AskedAt,omitzero"`
	// ForcedSkills are skills the turn that composes this candidate's message
	// should carry in full (names only, a handful at most; the consumer caps the
	// list and the length of each name). Empty for most triggers.
	ForcedSkills []string
}

// Disposition is attention's decision about a candidate.
type Disposition string

const (
	DispDrop     Disposition = "drop"     // suppressed (dedup, same tier, muted)
	DispLog      Disposition = "log"      // recorded only
	DispDigest   Disposition = "digest"   // queued for the next digest
	DispNotify   Disposition = "notify"   // templated message now, no LLM
	DispEscalate Disposition = "escalate" // wake the LLM to compose/judge
)

// DecisionKind is what a proactive LLM turn asked for (via respond_proactive).
type DecisionKind string

const (
	DecideSilent  DecisionKind = "silent"
	DecideNotify  DecisionKind = "notify"
	DecideAsk     DecisionKind = "ask"
	DecidePropose DecisionKind = "propose"
)

// Decision is the outcome of a proactive LLM turn.
type Decision struct {
	Kind         DecisionKind
	Severity     Severity
	Text         string // prose around template-rendered evidence
	Question     string // for ask
	ProposalRef  string // for propose (Phase 3)
	CandidateIDs []string
	// DedupKey is the short topic key the model gave the decision ("sol:drop"):
	// lower-case, [a-z0-9:_-] only, at most 64 characters, "" when it gave none.
	// Attention may use it to suppress a repeat of a topic that candidates do
	// not cover (a heartbeat turn has none).
	DedupKey string
}

// OwnerRoute is where proactive output goes.
type OwnerRoute struct {
	Channel  string // "telegram"
	ChatID   string // DM chat id
	SenderID string // canonical "telegram:123456" — used for owner checks
	PeerID   string // platform user id used to build the owner session key
}
