// Package wording says who writes the messages the assistant sends of its own accord: the
// agent, in its own words, or code, from a template.
//
// Every kind of message is declared once, in the registry (Kinds). A producer hands over a
// finished Message, which is the template, and does not know who writes it; a Writer returns
// what is sent. What is sent, when and to whom never depends on the writer: every message has
// a text of code's that stands whenever the agent has no words for it.
//
// The package is a leaf: pkg/config reads the registry for its settings, and the agent's
// writer lives with the composer (pkg/proactive/engine).
package wording

import (
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Kind is one kind of message. The switchable ones are the features of the setting
// agentic.custom, so their names are part of the config format.
type Kind string

const (
	Alerts          Kind = "alerts"           // alerts and reminders the owner set
	Market          Kind = "market"           // moves of the market and the portfolio, drift, goals
	News            Kind = "news"             // news about what the owner holds
	Connection      Kind = "connection"       // accounts and data sources that cannot be read
	Digest          Kind = "digest"           // the daily digest
	DCA             Kind = "dca"              // what became of a DCA plan's run
	DeltaNeutral    Kind = "delta_neutral"    // results and health of delta-neutral plans
	System          Kind = "system"           // scheduled tasks, devices, outside programs
	BackgroundCheck Kind = "background_check" // the heartbeat's look at the portfolio

	Conversation Kind = "conversation"  // answers in the chat and the follow-ups of one
	Orders       Kind = "orders"        // order previews, approval cards and their outcome
	Protective   Kind = "protective"    // a protective Critical
	Commands     Kind = "commands"      // answers to /commands, output of commands, the owner's fixed texts
	ModelFailure Kind = "model_failure" // sent because the model failed
)

// Choice says who may write a kind.
type Choice int

const (
	Switchable Choice = iota // the owner's setting decides
	AgentOnly                // the agent; code only when the model fails
	CodeOnly                 // code, whatever the setting
)

// By is who writes a message: a value of agentic.custom.
type By string

const (
	ByAgent    By = "agent"
	ByTemplate By = "template"
)

// Spec declares a kind.
type Spec struct {
	Kind   Kind
	Choice Choice
	// Template names the code that writes the text of the kind, as "path:function". No kind
	// goes without: it is what the owner reads when the agent has no words.
	Template string
	// Wired says that all of the kind's messages follow the setting. Until then the setting
	// is not offered; it is resolved all the same, for those that reach the outbox.
	Wired bool
}

var specs = declare(
	Spec{Alerts, Switchable, "pkg/attention/outbox.go:renderGroup", true},
	Spec{Market, Switchable, "pkg/attention/outbox.go:renderGroup", true},
	Spec{News, Switchable, "pkg/attention/outbox.go:renderGroup", true},
	Spec{Connection, Switchable, "pkg/attention/outbox.go:renderGroup", true},
	Spec{Digest, Switchable, "pkg/attention/digest.go:Digest.render", false},
	Spec{DCA, Switchable, "cmd/khunquant/internal/gateway/dca_handler.go:dcaGateDeps.report", false},
	Spec{DeltaNeutral, Switchable, "cmd/khunquant/internal/gateway/delta_neutral_handler.go:handleDeltaNeutralMonitorJob", false},
	Spec{System, Switchable, "cmd/khunquant/internal/gateway/cron_wiring.go:missedJobMessage", false},
	Spec{BackgroundCheck, Switchable, "pkg/attention/outbox.go:renderGroup", false},

	Spec{Conversation, AgentOnly, "pkg/agent/cognition.go:AgentLoop.dispatchInbound", true},
	Spec{Orders, CodeOnly, "pkg/approval/service.go:Service.deliverCard", true},
	Spec{Protective, CodeOnly, "pkg/attention/outbox.go:renderGroup", true},
	Spec{Commands, CodeOnly, "pkg/tools/cron.go:CronTool.ExecuteJob", true},
	Spec{ModelFailure, CodeOnly, "pkg/agent/cognition.go:AgentLoop.dispatchInbound", true},
)

// declare refuses, at start, a kind that is not fit to send: one named twice, or one with no
// text of code's.
func declare(ss ...Spec) []Spec {
	seen := map[Kind]bool{}
	for _, s := range ss {
		if s.Kind == "" || seen[s.Kind] || s.Template == "" {
			panic(fmt.Sprintf("wording: kind %q is declared twice or has no template", s.Kind))
		}
		seen[s.Kind] = true
	}
	return ss
}

// Kinds is the registry, in the order the settings show it.
func Kinds() []Spec { return append([]Spec(nil), specs...) }

// Of is the declaration of k; ok is false for a kind nobody declared.
func Of(k Kind) (Spec, bool) {
	for _, s := range specs {
		if s.Kind == k {
			return s, true
		}
	}
	return Spec{}, false
}

// triggerKinds is the kind of message of each source of candidates, by what stands before the
// colon of Candidate.TriggerID.
var triggerKinds = map[string]Kind{
	"price_cross":          Alerts,
	"indicator_cross":      Alerts,
	"time_at":              Alerts,
	"move_vs_vol":          Market,
	"drawdown":             Market,
	"allocation_drift":     Market,
	"liquidation_distance": Market,
	"goal_discrepancy":     Market,
	"news_relevant":        News,
	"data_stale":           Connection,
	"dca_due":              DCA,
	"dn_health":            DeltaNeutral,
	"dn_recover":           DeltaNeutral,
	"external":             System,
	"heartbeat":            BackgroundCheck,
}

// OfCandidate is the kind of the message a candidate becomes. One from a source nobody
// listed is a System message.
func OfCandidate(c proactive.Candidate) Kind {
	if c.Protective && c.Severity == proactive.SeverityCritical {
		return Protective
	}
	source, _, _ := strings.Cut(c.TriggerID, ":")
	if k, ok := triggerKinds[source]; ok {
		return k
	}
	return System
}
