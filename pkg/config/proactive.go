package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/identity"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// Heartbeat modes.
const (
	HeartbeatModeLegacy   = "legacy"
	HeartbeatModeGoverned = "governed"
	HeartbeatModeSweep    = "sweep"
)

// Modes shared by attention, triggers and policy.
const (
	ProactiveModeOff    = "off"
	ProactiveModeShadow = "shadow"
	ProactiveModeLive   = "live"
)

// ProactiveConfig is the "proactive" section: who proactive output may go to
// (the owner) and an off switch for every proactive behaviour.
//
// Components must read Effective(), never these raw fields, so that a mode
// which delivers to the owner cannot run without an owner to deliver to.
//
// Env naming: leaf types that appear once carry full KHUNQUANT_PROACTIVE_...
// names. ModeConfig and ToggleConfig are shared by several sections, so their
// parent field supplies an envPrefix and the leaf tag is relative to it.
type ProactiveConfig struct {
	Enabled bool `json:"enabled" env:"KHUNQUANT_PROACTIVE_ENABLED"`

	// RecordEvents makes the perception pipeline append the market and portfolio
	// events it takes to <workspace>/replay/<YYYYMMDD>.jsonl (30 files kept), for
	// `khunquant replay`. Off by default; it has an effect only while perception runs.
	// The files hold market and portfolio data and are not in any backup.
	RecordEvents bool `json:"record_events" env:"KHUNQUANT_PROACTIVE_RECORD_EVENTS"`

	Owner      OwnerConfig              `json:"owner"`
	Heartbeat  ProactiveHeartbeatConfig `json:"heartbeat"`
	Attention  AttentionConfig          `json:"attention"`
	Perception PerceptionConfig         `json:"perception"`
	Triggers   TriggersConfig           `json:"triggers"   envPrefix:"KHUNQUANT_PROACTIVE_TRIGGERS_"`
	Intents    ToggleConfig             `json:"intents"    envPrefix:"KHUNQUANT_PROACTIVE_INTENTS_"`
	Approvals  ApprovalsConfig          `json:"approvals"`
	Mandates   MandatesConfig           `json:"mandates"   envPrefix:"KHUNQUANT_PROACTIVE_MANDATES_"`
	Cognition  CognitionConfig          `json:"cognition"`
	Policy     ModeConfig               `json:"policy"     envPrefix:"KHUNQUANT_PROACTIVE_POLICY_"`
	News       NewsConfig               `json:"news"       envPrefix:"KHUNQUANT_PROACTIVE_NEWS_"`
	Reflection ReflectionConfig         `json:"reflection"`
	Learning   LearningConfig           `json:"learning"`
}

// OwnerConfig identifies the one person proactive output may go to, in a
// direct chat. These are personal identifiers, not credentials.
type OwnerConfig struct {
	Channel  string `json:"channel"   env:"KHUNQUANT_PROACTIVE_OWNER_CHANNEL"`   // "telegram"
	ChatID   string `json:"chat_id"   env:"KHUNQUANT_PROACTIVE_OWNER_CHAT_ID"`   // the owner's DM chat id
	SenderID string `json:"sender_id" env:"KHUNQUANT_PROACTIVE_OWNER_SENDER_ID"` // canonical "telegram:123456"
	// WebIsOwner makes the authenticated web launcher chat a second owner route
	// (see web_owner.go). Unset means true; false restores "only the configured
	// route is the owner". It has no effect without a valid owner above.
	WebIsOwner *bool `json:"web_is_owner,omitempty" env:"KHUNQUANT_PROACTIVE_OWNER_WEB_IS_OWNER"`
}

// WithWebFrom returns o carrying prev's web_is_owner choice. A write path that
// builds a fresh OwnerConfig (ValidateOwnerInput, a clear) calls it so that
// changing or clearing the route cannot silently turn an explicit false back on.
func (o OwnerConfig) WithWebFrom(prev OwnerConfig) OwnerConfig {
	o.WebIsOwner = prev.WebIsOwner
	return o
}

// ProactiveHeartbeatConfig selects how the heartbeat behaves.
type ProactiveHeartbeatConfig struct {
	Mode string `json:"mode" env:"KHUNQUANT_PROACTIVE_HEARTBEAT_MODE"` // legacy | governed | sweep
	// Model is the model tier a governed heartbeat's judgement runs on: primary
	// (the normal model, the default) or light (the cheap one, when the agent has
	// one). It has no effect on the legacy heartbeat.
	Model string `json:"model" env:"KHUNQUANT_PROACTIVE_HEARTBEAT_MODEL"` // primary | light
	// Tools names the tools a governed heartbeat's turn is offered, so that each
	// run does not pay for the definitions of tools it will not use. Empty is the
	// built-in portfolio-check set (in sweep mode a smaller one: the sweep's prompt
	// already carries the portfolio, so the scan tools are not offered); ["*"] is
	// every tool a proactive turn may call.
	// The list can only narrow what the turn's ceiling allows: naming a tool the
	// ceiling denies (message, create_order) offers nothing. Unknown names are
	// warned about and ignored. It has no effect on the legacy heartbeat. From
	// the environment it is a comma-separated list.
	Tools []string `json:"tools,omitempty" env:"KHUNQUANT_PROACTIVE_HEARTBEAT_TOOLS" envSeparator:","`
}

// AttentionConfig governs how much proactive output reaches the owner.
type AttentionConfig struct {
	Mode               string `json:"mode"                 env:"KHUNQUANT_PROACTIVE_ATTENTION_MODE"` // off | shadow | live
	DailyBudget        int    `json:"daily_budget"         env:"KHUNQUANT_PROACTIVE_ATTENTION_DAILY_BUDGET"`
	DedupWindowHours   int    `json:"dedup_window_hours"   env:"KHUNQUANT_PROACTIVE_ATTENTION_DEDUP_WINDOW_HOURS"`
	GroupWindowSeconds int    `json:"group_window_seconds" env:"KHUNQUANT_PROACTIVE_ATTENTION_GROUP_WINDOW_SECONDS"`
	Digest             bool   `json:"digest"               env:"KHUNQUANT_PROACTIVE_ATTENTION_DIGEST"`
	// CriticalRepeatMinutes is how often a protective Critical that persists is sent
	// again: its dedup window is this long, instead of the candidate's own (usually
	// much longer) one, so a liquidation warning is not silenced for hours after the
	// first message and is not repeated on every tick either. 0 keeps each candidate's
	// own window.
	CriticalRepeatMinutes int `json:"critical_repeat_minutes" env:"KHUNQUANT_PROACTIVE_ATTENTION_CRITICAL_REPEAT_MINUTES"`
	// Voice says who words the messages attention delivers now: AttentionVoiceAgent (the
	// default, also when the field is absent or empty) has the agent write each one in the
	// character of SOUL.md, with one line of facts per item under its words, for about
	// VoiceTokensPerNotice tokens a message; AttentionVoiceTemplate sends the message the
	// code wrote and calls no model. Either way a protective Critical and the digest are
	// written by code, and the agent's words fall back to the template whenever the model
	// cannot be asked in time (cognition off, its budget spent, a failure, a refused text).
	Voice string `json:"voice" env:"KHUNQUANT_PROACTIVE_ATTENTION_VOICE"` // agent | template
}

// Values of proactive.attention.voice.
const (
	AttentionVoiceAgent    = "agent"
	AttentionVoiceTemplate = "template"
)

// VoiceTokensPerNotice is about what one message in the agent's voice costs: one model call
// that carries SOUL.md, USER.md, the task and the facts, on the default workspace. A test in
// pkg/agent holds it to the measured size of that call.
const VoiceTokensPerNotice = 2000

// MaxCriticalRepeatMinutes is the longest protective repeat interval accepted: a
// day. A longer one would silence a persisting liquidation warning for as long as a
// whole ordinary dedup window.
const MaxCriticalRepeatMinutes = 24 * 60

// PerceptionConfig controls background market reads.
type PerceptionConfig struct {
	Enabled             bool `json:"enabled"                env:"KHUNQUANT_PROACTIVE_PERCEPTION_ENABLED"`
	MarketPollSeconds   int  `json:"market_poll_seconds"    env:"KHUNQUANT_PROACTIVE_PERCEPTION_MARKET_POLL_SECONDS"`
	ReadsPerMinuteLimit int  `json:"reads_per_minute_limit" env:"KHUNQUANT_PROACTIVE_PERCEPTION_READS_PER_MINUTE_LIMIT"`
	SnapshotMinutes     int  `json:"snapshot_minutes"       env:"KHUNQUANT_PROACTIVE_PERCEPTION_SNAPSHOT_MINUTES"`
}

// ApprovalsConfig controls owner approval of proposed actions.
type ApprovalsConfig struct {
	Enabled       bool `json:"enabled"        env:"KHUNQUANT_PROACTIVE_APPROVALS_ENABLED"`
	ExpiryMinutes int  `json:"expiry_minutes" env:"KHUNQUANT_PROACTIVE_APPROVALS_EXPIRY_MINUTES"`
}

// CognitionConfig bounds proactive LLM use. WakesPerHour and TokensPerDay limit
// background (budgeted) model use; 0 is not "unlimited" but "no budgeted work":
// every such job runs its fallback instead. Negative values are refused by
// validation.
type CognitionConfig struct {
	Enabled          bool   `json:"enabled"            env:"KHUNQUANT_PROACTIVE_COGNITION_ENABLED"`
	MaxConcurrentLLM int    `json:"max_concurrent_llm" env:"KHUNQUANT_PROACTIVE_COGNITION_MAX_CONCURRENT_LLM"`
	WakesPerHour     int    `json:"wakes_per_hour"     env:"KHUNQUANT_PROACTIVE_COGNITION_WAKES_PER_HOUR"`
	TokensPerDay     int    `json:"tokens_per_day"     env:"KHUNQUANT_PROACTIVE_COGNITION_TOKENS_PER_DAY"`
	ProactiveModel   string `json:"proactive_model"    env:"KHUNQUANT_PROACTIVE_COGNITION_PROACTIVE_MODEL"` // "" = routing light model
}

// ReflectionConfig schedules the end-of-day reflection.
type ReflectionConfig struct {
	Enabled bool   `json:"enabled"  env:"KHUNQUANT_PROACTIVE_REFLECTION_ENABLED"`
	AtLocal string `json:"at_local" env:"KHUNQUANT_PROACTIVE_REFLECTION_AT_LOCAL"` // "21:00"
}

// LearningConfig controls learning from owner feedback.
//
// Two switches. Enabled records the owner's responses and keeps the acceptance
// posteriors; it changes no delivery, and what learning WOULD have done is only
// logged (attention_decisions.learned_disposition). Adapt, which needs Enabled, is
// the only thing that lets learning change a disposition: a Notice the owner has
// found less useful moves to the digest, and HoldoutRate of the Notices that would
// have been delivered are held for the digest at random. Learning never touches a
// Warning, a Critical, a protective candidate or an alert the owner set, and nothing
// it learns makes a message more interruptive.
type LearningConfig struct {
	Enabled     bool    `json:"enabled"      env:"KHUNQUANT_PROACTIVE_LEARNING_ENABLED"`
	Adapt       bool    `json:"adapt"        env:"KHUNQUANT_PROACTIVE_LEARNING_ADAPT"`
	HoldoutRate float64 `json:"holdout_rate" env:"KHUNQUANT_PROACTIVE_LEARNING_HOLDOUT_RATE"`
	// CandidatePolicy is an optional alternative to the attention parameters it names.
	// It is evaluated next to the live policy on the same facts, its disposition is
	// stored in attention_decisions.shadow_disposition, and it never affects delivery.
	// It is used only while learning is effectively on.
	CandidatePolicy *CandidatePolicy `json:"candidate_policy,omitempty"`
}

// CandidatePolicy holds alternative values for the parameters the attention rule
// table reads and a shadow evaluation can vary. A nil field keeps the live value.
type CandidatePolicy struct {
	DailyBudget            *int     `json:"daily_budget,omitempty"`
	LowAcceptanceThreshold *float64 `json:"low_acceptance_threshold,omitempty"`
	HoldoutRate            *float64 `json:"holdout_rate,omitempty"`
}

// The bounds of a CandidatePolicy.
const (
	MaxCandidateDailyBudget  = 50
	MaxCandidateLowThreshold = 0.5
	MaxCandidateHoldoutRate  = 0.2
)

// ModeConfig is a single off | shadow | live mode.
//
// For proactive.policy it selects the policy engine (pkg/policy): off records
// nothing; shadow records, in policy_decisions and as policy.decision events, what
// the engine would have decided for each tool call while the existing checks keep
// deciding; live ENFORCES the engine's verdict through a tool hook, strictly on top
// of the existing checks (it adds refusals and never allows what they refuse). Live
// needs proactive on and a valid owner, else it runs as shadow (Effective says so).
type ModeConfig struct {
	Mode string `json:"mode" env:"MODE"`
}

// TriggersConfig is the "proactive.triggers" section: the mode, and the owner's
// parameters for the built-in portfolio triggers.
//
// Params maps a trigger kind (move_vs_vol, drawdown, allocation_drift,
// liquidation_distance, data_stale) to a JSON object that overrides that kind's
// defaults. It is checked when the triggers are built, not here (this package may not
// import the triggers): a block that does not validate is logged and the kind runs on
// its defaults, so a typo never switches an alert off.
type TriggersConfig struct {
	Mode   string                     `json:"mode"             env:"MODE"`
	Params map[string]json.RawMessage `json:"params,omitempty"`
}

// MaxTriggerParamBytes bounds one kind's parameter block in the config.
const MaxTriggerParamBytes = 4 << 10

// ToggleConfig is a single on/off switch.
type ToggleConfig struct {
	Enabled bool `json:"enabled" env:"ENABLED"`
}

// NewsConfig is proactive.news: the quarantined news source (pkg/perception/sources,
// news.go). It is off by default, and it needs proactive.cognition: every article is
// read by a tool-less model call that is a budgeted cognition job, so with cognition
// off news does not run at all (Effective reports it as a downgrade, not a silent
// no-op). The limits below bound what one run and one day may spend; 0 for either
// parse limit means no parsing (as in proactive.cognition, 0 is never "unlimited").
type NewsConfig struct {
	Enabled bool `json:"enabled" env:"ENABLED"`
	// IntervalMinutes is the time between runs (60); a run happens only in the owner's
	// active hours. At least NewsMinIntervalMinutes.
	IntervalMinutes int `json:"interval_minutes" env:"INTERVAL_MINUTES"`
	// MaxAssets is how many assets one run looks at (8): the held ones of weight at
	// least 2% and the symbols of the owner's active watches, biggest holding first.
	MaxAssets int `json:"max_assets" env:"MAX_ASSETS"`
	// MaxParsesPerRun and MaxParsesPerDay bound the model calls (articles read) per run
	// and per owner-local day. Each is one wake of proactive.cognition.wakes_per_hour,
	// which the composer shares, so the defaults are small.
	MaxParsesPerRun int `json:"max_parses_per_run" env:"MAX_PARSES_PER_RUN"`
	MaxParsesPerDay int `json:"max_parses_per_day" env:"MAX_PARSES_PER_DAY"`
	// RunSeconds is the wall time one run may take (300).
	RunSeconds int `json:"run_seconds" env:"RUN_SECONDS"`
}

// Defaults and floor of proactive.news.
const (
	NewsMinIntervalMinutes = 10
	NewsMaxAssetsCap       = 20
)

// MandatesConfig is proactive.mandates: standing permissions for deterministic DCA runs.
type MandatesConfig struct {
	Enabled bool `json:"enabled" env:"ENABLED"`
	// PriceMovePct: a mandated run asks instead of buying when the price moved more
	// than this many percent since the plan's last execution (0 = the default, 5).
	PriceMovePct float64 `json:"price_move_pct,omitempty" env:"PRICE_MOVE_PCT"`
}

// defaultProactiveConfig is the shipped default: proactive off, everything
// that delivers to a person off or shadow-only.
func defaultProactiveConfig() ProactiveConfig {
	return ProactiveConfig{
		Enabled:   false,
		Heartbeat: ProactiveHeartbeatConfig{Mode: HeartbeatModeLegacy, Model: string(proactive.ModelTierPrimary)},
		Attention: AttentionConfig{
			Mode:               ProactiveModeShadow,
			DailyBudget:        3,
			DedupWindowHours:   24,
			GroupWindowSeconds: 60,
			Digest:             true,

			CriticalRepeatMinutes: 30,
			Voice:                 AttentionVoiceAgent,
		},
		Perception: PerceptionConfig{
			Enabled:             false,
			MarketPollSeconds:   60,
			ReadsPerMinuteLimit: 30,
			SnapshotMinutes:     15,
		},
		Triggers:   TriggersConfig{Mode: ProactiveModeOff},
		Approvals:  ApprovalsConfig{Enabled: false, ExpiryMinutes: 10},
		Cognition:  CognitionConfig{MaxConcurrentLLM: 1, WakesPerHour: 6, TokensPerDay: 200000},
		News:       NewsConfig{IntervalMinutes: 60, MaxAssets: 8, MaxParsesPerRun: 3, MaxParsesPerDay: 12, RunSeconds: 300},
		Policy:     ModeConfig{Mode: ProactiveModeOff},
		Reflection: ReflectionConfig{Enabled: false, AtLocal: "21:00"},
		Learning:   LearningConfig{Enabled: false, HoldoutRate: 0.05},
	}
}

// normMode lowercases and trims a mode string.
func normMode(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// modeOrDefault returns the normalised mode when it is one of allowed, def when
// the field is empty or unknown. ok is false only for a non-empty unknown value.
func modeOrDefault(raw, def string, allowed ...string) (mode string, ok bool) {
	m := normMode(raw)
	if m == "" {
		return def, true
	}
	for _, a := range allowed {
		if m == a {
			return m, true
		}
	}
	return def, false
}

// heartbeatTierOrDefault resolves proactive.heartbeat.model: empty or unknown is
// primary, so a typo can never move the heartbeat to the cheap model.
func heartbeatTierOrDefault(raw string) proactive.ModelTier {
	tier, err := proactive.ParseModelTier(raw)
	if err != nil {
		return proactive.ModelTierPrimary
	}
	return tier
}

var (
	heartbeatModes = []string{HeartbeatModeLegacy, HeartbeatModeGoverned, HeartbeatModeSweep}
	heartbeatTiers = []string{string(proactive.ModelTierPrimary), string(proactive.ModelTierLight)}
	voices         = []string{AttentionVoiceAgent, AttentionVoiceTemplate}
	tieredModes    = []string{ProactiveModeOff, ProactiveModeShadow, ProactiveModeLive}
)

// validateOwner reports every problem with the owner block. An entirely empty
// owner is not a problem; a partly filled one is judged field by field (an
// incomplete owner is simply not configured, see OwnerRoute).
func validateOwner(o OwnerConfig) []error {
	var errs []error
	channel := normMode(o.Channel)
	chatID := strings.TrimSpace(o.ChatID)
	sender := strings.TrimSpace(o.SenderID)

	var senderPlatform string
	if sender != "" {
		platform, id, ok := identity.ParseCanonicalID(sender)
		switch {
		case !ok:
			errs = append(errs, errors.New(
				"proactive.owner.sender_id must be canonical \"platform:id\" (for example \"telegram:123456\")"))
		default:
			senderPlatform = strings.ToLower(platform)
			if channel != "" && senderPlatform != channel {
				errs = append(errs, fmt.Errorf(
					"proactive.owner.sender_id platform %q does not match proactive.owner.channel %q",
					platform, channel))
			}
			if senderPlatform == "telegram" {
				if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
					errs = append(errs, errors.New(
						"proactive.owner.sender_id for telegram must be the numeric user id (use /whoami), not a username"))
				}
			}
		}
	}

	if chatID != "" && (channel == "telegram" || (channel == "" && senderPlatform == "telegram")) {
		n, err := strconv.ParseInt(chatID, 10, 64)
		switch {
		case err != nil:
			errs = append(errs, errors.New(
				"proactive.owner.chat_id for telegram must be a plain numeric chat id"))
		case n < 0:
			errs = append(errs, errors.New(
				"proactive.owner.chat_id is a group, supergroup or channel; the owner chat must be a direct chat"))
		case n == 0:
			errs = append(errs, errors.New("proactive.owner.chat_id must not be 0"))
		}
	}
	return errs
}

// ValidateProactive reports every problem in the proactive section as one
// joined error, or nil. An empty owner is valid: proactive delivery is simply
// not available until one is set.
//
// The loaders do not fail on this error (see reportProactive); strictness is
// applied where a human gets immediate feedback, such as `khunquant owner set`.
func ValidateProactive(c ProactiveConfig) error {
	errs := validateOwner(c.Owner)

	checkMode := func(field, raw string, allowed []string) {
		if _, ok := modeOrDefault(raw, "", allowed...); !ok {
			errs = append(errs, fmt.Errorf("%s %q is not one of %s",
				field, raw, strings.Join(allowed, "|")))
		}
	}
	checkMode("proactive.heartbeat.mode", c.Heartbeat.Mode, heartbeatModes)
	checkMode("proactive.heartbeat.model", c.Heartbeat.Model, heartbeatTiers)
	checkMode("proactive.attention.mode", c.Attention.Mode, tieredModes)
	checkMode("proactive.attention.voice", c.Attention.Voice, voices)
	checkMode("proactive.triggers.mode", c.Triggers.Mode, tieredModes)
	checkMode("proactive.policy.mode", c.Policy.Mode, tieredModes)

	for _, n := range []struct {
		field string
		v     int
	}{
		{"proactive.attention.daily_budget", c.Attention.DailyBudget},
		{"proactive.attention.dedup_window_hours", c.Attention.DedupWindowHours},
		{"proactive.attention.group_window_seconds", c.Attention.GroupWindowSeconds},
		{"proactive.attention.critical_repeat_minutes", c.Attention.CriticalRepeatMinutes},
		{"proactive.perception.market_poll_seconds", c.Perception.MarketPollSeconds},
		{"proactive.perception.reads_per_minute_limit", c.Perception.ReadsPerMinuteLimit},
		{"proactive.perception.snapshot_minutes", c.Perception.SnapshotMinutes},
		{"proactive.approvals.expiry_minutes", c.Approvals.ExpiryMinutes},
		{"proactive.cognition.max_concurrent_llm", c.Cognition.MaxConcurrentLLM},
		{"proactive.cognition.wakes_per_hour", c.Cognition.WakesPerHour},
		{"proactive.cognition.tokens_per_day", c.Cognition.TokensPerDay},
		{"proactive.news.interval_minutes", c.News.IntervalMinutes},
		{"proactive.news.max_assets", c.News.MaxAssets},
		{"proactive.news.max_parses_per_run", c.News.MaxParsesPerRun},
		{"proactive.news.max_parses_per_day", c.News.MaxParsesPerDay},
		{"proactive.news.run_seconds", c.News.RunSeconds},
	} {
		if n.v < 0 {
			errs = append(errs, fmt.Errorf("%s must not be negative (got %d)", n.field, n.v))
		}
	}

	if m := c.Attention.CriticalRepeatMinutes; m > MaxCriticalRepeatMinutes {
		errs = append(errs, fmt.Errorf("proactive.attention.critical_repeat_minutes must be at most %d (got %d)",
			MaxCriticalRepeatMinutes, m))
	}

	for kind, raw := range c.Triggers.Params {
		var obj map[string]json.RawMessage
		if len(raw) > MaxTriggerParamBytes || json.Unmarshal(raw, &obj) != nil || obj == nil {
			errs = append(errs, fmt.Errorf("proactive.triggers.params.%q must be a JSON object of at most %d bytes",
				kind, MaxTriggerParamBytes))
		}
	}

	if r := c.Learning.HoldoutRate; math.IsNaN(r) || r < 0 || r > 1 {
		errs = append(errs, fmt.Errorf("proactive.learning.holdout_rate must be within [0, 1] (got %v)", r))
	}

	if p := c.Learning.CandidatePolicy; p != nil {
		if b := p.DailyBudget; b != nil && (*b < 0 || *b > MaxCandidateDailyBudget) {
			errs = append(errs, fmt.Errorf("proactive.learning.candidate_policy.daily_budget must be within [0, %d] (got %d)",
				MaxCandidateDailyBudget, *b))
		}
		if t := p.LowAcceptanceThreshold; t != nil && (math.IsNaN(*t) || *t < 0 || *t > MaxCandidateLowThreshold) {
			errs = append(errs, fmt.Errorf("proactive.learning.candidate_policy.low_acceptance_threshold must be within [0, %v] (got %v)",
				MaxCandidateLowThreshold, *t))
		}
		if r := p.HoldoutRate; r != nil && (math.IsNaN(*r) || *r < 0 || *r > MaxCandidateHoldoutRate) {
			errs = append(errs, fmt.Errorf("proactive.learning.candidate_policy.holdout_rate must be within [0, %v] (got %v)",
				MaxCandidateHoldoutRate, *r))
		}
	}

	if at := strings.TrimSpace(c.Reflection.AtLocal); at != "" && !validClock(at) {
		errs = append(errs, fmt.Errorf("proactive.reflection.at_local %q must be HH:MM (24-hour)", c.Reflection.AtLocal))
	}

	return errors.Join(errs...)
}

// validClock reports whether s is a zero-padded 24-hour "HH:MM".
func validClock(s string) bool {
	if len(s) != 5 || s[2] != ':' {
		return false
	}
	_, err := time.Parse("15:04", s)
	return err == nil
}

// OwnerRoute returns where proactive output goes. It is false unless channel,
// chat id and sender id are all set and valid; PeerID is the id part of the
// canonical sender.
func (c ProactiveConfig) OwnerRoute() (proactive.OwnerRoute, bool) {
	o := c.Owner
	channel := normMode(o.Channel)
	chatID := strings.TrimSpace(o.ChatID)
	sender := strings.TrimSpace(o.SenderID)
	if channel == "" || chatID == "" || sender == "" {
		return proactive.OwnerRoute{}, false
	}
	if len(validateOwner(o)) > 0 {
		return proactive.OwnerRoute{}, false
	}
	platform, id, ok := identity.ParseCanonicalID(sender)
	if !ok {
		return proactive.OwnerRoute{}, false
	}
	return proactive.OwnerRoute{
		Channel:  channel,
		ChatID:   chatID,
		SenderID: identity.BuildCanonicalID(platform, id),
		PeerID:   id,
	}, true
}

// ValidateOwnerInput judges an owner on its own, the way `khunquant owner set`
// and the launcher's owner form both must: all three fields are required, an
// unrelated typo elsewhere in the proactive section is none of its business,
// and a group chat, a non-canonical sender or a platform mismatch is refused
// with the reason. On success it returns the normalised owner to store (channel
// lower-cased, sender in canonical "platform:id" form).
func ValidateOwnerInput(channel, chatID, sender string) (OwnerConfig, error) {
	var missing []string
	for _, f := range []struct{ name, v string }{
		{"channel", channel}, {"chat id", chatID}, {"sender id", sender},
	} {
		if strings.TrimSpace(f.v) == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return OwnerConfig{}, fmt.Errorf("channel, chat id and sender id must all be set (missing: %s)",
			strings.Join(missing, ", "))
	}
	candidate := defaultProactiveConfig()
	candidate.Owner = OwnerConfig{Channel: channel, ChatID: chatID, SenderID: sender}
	if err := ValidateProactive(candidate); err != nil {
		return OwnerConfig{}, err
	}
	route, ok := candidate.OwnerRoute()
	if !ok {
		return OwnerConfig{}, errors.New("channel, chat id and sender id must all be set and valid")
	}
	return OwnerConfig{Channel: route.Channel, ChatID: route.ChatID, SenderID: route.SenderID}, nil
}

// EffectiveModes is what proactive components must apply. Compute it with
// ProactiveConfig.Effective; never read the raw fields.
type EffectiveModes struct {
	Enabled bool
	// OwnerConfigured is true only for a complete, valid owner in a valid
	// section, whether or not proactive is Enabled.
	OwnerConfigured bool
	// Owner is the delivery route; zero unless CanDeliver.
	Owner proactive.OwnerRoute

	HeartbeatMode string // legacy | governed | sweep
	AttentionMode string // off | shadow | live
	TriggersMode  string // off | shadow | live
	PolicyMode    string // off | shadow | live

	// AttentionVoice is who words the messages delivered now: agent | template.
	AttentionVoice string

	// HeartbeatModel is the tier a governed heartbeat's turn runs on. An empty or
	// unknown value is primary, never light.
	HeartbeatModel proactive.ModelTier

	// HeartbeatTools is proactive.heartbeat.tools, cleaned: names trimmed,
	// de-duplicated and, when a tool-name checker is registered
	// (SetToolNameChecker), stripped of names no tool has. Empty means the
	// built-in default set for the turn; a lone "*" means every permitted tool.
	HeartbeatTools []string

	Approvals  bool
	Mandates   bool
	Intents    bool
	News       bool
	Perception bool
	Cognition  bool
	Reflection bool
	Learning   bool
	// LearningAdapt is proactive.learning.adapt, and only while Learning is on: the one
	// switch that lets learning change a disposition.
	LearningAdapt bool

	// Downgrades describes, one entry per change, each mode or switch that was
	// lowered from what the config asked for. It never contains owner IDs.
	Downgrades []string
}

// CanDeliver reports whether proactive output may be delivered to the owner:
// the section is enabled and a valid owner is configured.
func (e EffectiveModes) CanDeliver() bool { return e.Enabled && e.OwnerConfigured }

// Effective returns the modes actually applied. A mode that delivers to the
// owner is downgraded when proactive is disabled or no valid owner is
// configured (an invalid section counts as no owner):
//
//	attention.mode  live     -> shadow
//	triggers.mode   live     -> shadow
//	heartbeat.mode  governed -> legacy, sweep -> legacy
//	approvals, mandates      -> off
//
// A governed heartbeat hands its decisions to the attention outbox, which only
// delivers when attention is live. With attention off or shadow they would be
// recorded and never sent, so even with a valid owner:
//
//	heartbeat.mode  governed -> legacy   unless the effective attention.mode is live
//
// A sweep heartbeat is a governed one that is started by what changed: it needs
// everything a governed heartbeat needs and the perception pipeline, so even with
// a valid owner:
//
//	heartbeat.mode  sweep -> governed    unless perception is effectively on
//	heartbeat.mode  sweep -> legacy      unless the effective attention.mode is live
//
// (the governed rule above then applies to a sweep that became governed, each
// with its own entry in Downgrades).
//
// Live triggers deliver the same way: a candidate is decided by attention, and with
// attention off or shadow the decision is logged and nothing is sent. A live
// trigger would take its alerts off the paths that do deliver (the migration
// switches the cron alert jobs off) and then lose them, so even with a valid owner:
//
//	triggers.mode   live     -> shadow   unless the effective attention.mode is live
//
// off and shadow values are returned as configured, an unknown mode string
// falls back to that field's default, and the remaining switches are the
// configured value AND-ed with Enabled. It is a pure function of c.
//
// policy.mode live takes the owner away from nobody, so it needs one: the owner
// column of the autonomy dial is the owner's own turn, and with no owner every
// user turn is someone else's and could not trade. Without proactive on and a valid
// owner:
//
//	policy.mode     live     -> shadow
//
// The engine records only while Enabled is also true; PolicyMode alone does not turn it on.
func (c ProactiveConfig) Effective() EffectiveModes {
	valid := ValidateProactive(c) == nil
	route, haveOwner := c.OwnerRoute()
	ownerOK := valid && haveOwner

	e := EffectiveModes{
		Enabled:         c.Enabled,
		OwnerConfigured: ownerOK,
	}
	if c.Enabled && ownerOK {
		e.Owner = route
	}

	e.HeartbeatMode, _ = modeOrDefault(c.Heartbeat.Mode, HeartbeatModeLegacy, heartbeatModes...)
	e.HeartbeatModel = heartbeatTierOrDefault(c.Heartbeat.Model)
	e.HeartbeatTools, _ = cleanToolNames(c.Heartbeat.Tools)
	e.AttentionMode, _ = modeOrDefault(c.Attention.Mode, ProactiveModeShadow, tieredModes...)
	e.AttentionVoice, _ = modeOrDefault(c.Attention.Voice, AttentionVoiceAgent, voices...)
	e.TriggersMode, _ = modeOrDefault(c.Triggers.Mode, ProactiveModeOff, tieredModes...)
	e.PolicyMode, _ = modeOrDefault(c.Policy.Mode, ProactiveModeOff, tieredModes...)

	e.Intents = c.Enabled && c.Intents.Enabled
	e.News = c.Enabled && c.News.Enabled
	e.Perception = c.Enabled && c.Perception.Enabled
	e.Cognition = c.Enabled && c.Cognition.Enabled
	e.Reflection = c.Enabled && c.Reflection.Enabled
	e.Learning = c.Enabled && c.Learning.Enabled
	e.LearningAdapt = e.Learning && c.Learning.Adapt
	if c.Learning.Adapt && !c.Learning.Enabled {
		e.Downgrades = append(e.Downgrades, "proactive: learning.enabled is off; learning.adapt true → false")
	}
	e.Approvals = c.Enabled && c.Approvals.Enabled
	e.Mandates = c.Enabled && c.Mandates.Enabled
	// The reflection is a budgeted cognition job: without the scheduler it has no budget
	// to run under, and it is never run around one.
	if e.Reflection && !e.Cognition {
		e.Reflection = false
		e.Downgrades = append(e.Downgrades, "proactive: cognition is off; reflection.enabled true → false")
	}

	// Every article is read by a budgeted cognition job: without the scheduler there
	// is no budget to spend, so news does not run (and does not run unbudgeted).
	if e.News && !e.Cognition {
		e.News = false
		e.Downgrades = append(e.Downgrades,
			"proactive: cognition is off; news.enabled true → false (reading an article is a budgeted cognition job)")
	}

	if c.Enabled && ownerOK {
		// A sweep is a governed heartbeat that is started by what changed, so it
		// needs everything a governed one needs and the perception pipeline that
		// reports the changes. Without perception it is a governed heartbeat, and
		// the rule below then decides whether that one can run.
		if e.HeartbeatMode == HeartbeatModeSweep {
			switch {
			case !e.Perception:
				e.Downgrades = append(e.Downgrades,
					"proactive: perception is off; heartbeat.mode sweep → governed")
				e.HeartbeatMode = HeartbeatModeGoverned
			case e.AttentionMode != ProactiveModeLive:
				e.Downgrades = append(e.Downgrades, fmt.Sprintf(
					"proactive: attention.mode is %s, not live; heartbeat.mode sweep → legacy", e.AttentionMode))
				e.HeartbeatMode = HeartbeatModeLegacy
			}
		}
		// The owner can be reached, but a governed heartbeat still needs attention
		// to deliver: shadow and off record decisions and send nothing, which
		// would silently lose every heartbeat message.
		if e.HeartbeatMode == HeartbeatModeGoverned && e.AttentionMode != ProactiveModeLive {
			e.Downgrades = append(e.Downgrades, fmt.Sprintf(
				"proactive: attention.mode is %s, not live; heartbeat.mode governed → legacy", e.AttentionMode))
			e.HeartbeatMode = HeartbeatModeLegacy
		}
		if e.TriggersMode == ProactiveModeLive && e.AttentionMode != ProactiveModeLive {
			e.Downgrades = append(e.Downgrades, fmt.Sprintf(
				"proactive: attention.mode is %s, not live; triggers.mode live → shadow", e.AttentionMode))
			e.TriggersMode = ProactiveModeShadow
		}
		return e
	}

	var reason string
	switch {
	case !c.Enabled:
		reason = "proactive disabled"
	case !valid:
		reason = "proactive config invalid, treated as no owner"
	default:
		reason = "owner not configured"
	}
	down := func(change string) {
		e.Downgrades = append(e.Downgrades, fmt.Sprintf("proactive: %s; %s", reason, change))
	}

	if e.AttentionMode == ProactiveModeLive {
		e.AttentionMode = ProactiveModeShadow
		down("attention.mode live → shadow")
	}
	if e.TriggersMode == ProactiveModeLive {
		e.TriggersMode = ProactiveModeShadow
		down("triggers.mode live → shadow")
	}
	if e.PolicyMode == ProactiveModeLive {
		e.PolicyMode = ProactiveModeShadow
		down("policy.mode live → shadow")
	}
	if e.HeartbeatMode != HeartbeatModeLegacy {
		down(fmt.Sprintf("heartbeat.mode %s → legacy", e.HeartbeatMode))
		e.HeartbeatMode = HeartbeatModeLegacy
	}
	// Reaching here means Enabled is false or there is no valid owner, so both
	// are off whatever was asked for.
	e.Approvals, e.Mandates = false, false
	e.Learning, e.LearningAdapt = false, false
	if c.Learning.Enabled {
		down("learning.enabled true → false")
		if c.Learning.Adapt {
			down("learning.adapt true → false")
		}
	}
	if c.Approvals.Enabled {
		down("approvals.enabled true → false")
	}
	if c.Mandates.Enabled {
		down("mandates.enabled true → false")
	}
	return e
}

// Test seams for the log sinks.
var (
	proactiveErrorLog = func(msg string, fields map[string]any) { logger.ErrorCF("config", msg, fields) }
	proactiveWarnLog  = func(msg string, fields map[string]any) { logger.WarnCF("config", msg, fields) }
)

// loggedProactive records what has already been logged in this process, keyed
// by message text. Loaders never save, and the web backend loads config per
// request, so without it every load would repeat the same line. A hot reload
// logs only what is new.
var loggedProactive sync.Map

func logProactiveOnce(sink func(string, map[string]any), msg string) {
	if _, seen := loggedProactive.LoadOrStore(msg, struct{}{}); seen {
		return
	}
	sink(msg, nil)
}

// LogProactiveDowngrades logs one WARN per distinct downgrade per process.
// Messages name the setting and the reason, never the owner's IDs.
func LogProactiveDowngrades(c ProactiveConfig) {
	for _, d := range c.Effective().Downgrades {
		logProactiveOnce(proactiveWarnLog, d)
	}
}

// reportProactive is called by both loaders. It never fails the load: a typo in
// "proactive" must not stop the gateway, and with it every alert, from
// starting. An invalid section logs one ERROR per process and is treated as
// having no owner by Effective, so nothing proactive is delivered until it is
// fixed. The error text names fields and values of the offending settings, but
// never an owner ID.
func reportProactive(c ProactiveConfig) {
	if _, unknown := cleanToolNames(c.Heartbeat.Tools); len(unknown) > 0 {
		logProactiveOnce(proactiveWarnLog, fmt.Sprintf(
			"proactive.heartbeat.tools: ignoring unknown tool name(s) %s", strings.Join(unknown, ", ")))
	}
	if err := ValidateProactive(c); err != nil {
		logProactiveOnce(proactiveErrorLog,
			"proactive: invalid config, treating as no owner and disabling delivering modes: "+
				redactOwnerValues(c, err.Error()))
	}
	// Enabled without a usable owner changes no mode when the modes are left at
	// their defaults, so it would otherwise be silent: say it once.
	if c.Enabled && !c.Effective().OwnerConfigured {
		logProactiveOnce(proactiveWarnLog, "proactive: owner not configured; proactive delivery disabled")
	}
	LogProactiveDowngrades(c)
}

// AllToolsName in proactive.heartbeat.tools stands for every tool a proactive
// turn is permitted to call.
const AllToolsName = "*"

var (
	toolNameCheckerMu sync.RWMutex
	toolNameChecker   func(name string) bool
)

// SetToolNameChecker registers the predicate that says whether a name is a
// known tool. The tools package cannot be imported here (it imports this
// package), so it registers itself when it is linked in; a binary without it
// simply cannot tell, and then no name is judged unknown. nil unregisters.
func SetToolNameChecker(f func(name string) bool) {
	toolNameCheckerMu.Lock()
	defer toolNameCheckerMu.Unlock()
	toolNameChecker = f
}

// cleanToolNames trims, drops empties and de-duplicates a tool list, keeping
// the first occurrence's order. A name the registered checker does not know is
// returned in unknown instead of in names; AllToolsName is always kept. A list
// whose every name is unknown comes back empty, which means "the default set":
// a typo must not leave a heartbeat with no tools to read the portfolio with.
func cleanToolNames(raw []string) (names, unknown []string) {
	toolNameCheckerMu.RLock()
	known := toolNameChecker
	toolNameCheckerMu.RUnlock()

	seen := make(map[string]bool, len(raw))
	for _, n := range raw {
		n = strings.TrimSpace(n)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if n != AllToolsName && known != nil && !known(n) {
			unknown = append(unknown, n)
			continue
		}
		names = append(names, n)
	}
	return names, unknown
}

// redactOwnerValues removes the owner's IDs from s. The validation messages are
// written not to quote them; this is the backstop should one ever do so.
func redactOwnerValues(c ProactiveConfig, s string) string {
	for _, v := range []string{c.Owner.ChatID, c.Owner.SenderID} {
		if v = strings.TrimSpace(v); len(v) >= 3 {
			s = strings.ReplaceAll(s, v, "<owner id>")
		}
	}
	return s
}

// ValidateTradingRisk reports every problem in the policy engine's brakes as one
// joined error, or nil: a negative or non-finite value, a share above 100, or a share
// cap at all (see below).
func ValidateTradingRisk(t TradingRiskConfig) error {
	var errs []error
	if t.MaxOrdersPer10Min < 0 {
		errs = append(errs, fmt.Errorf("trading_risk.max_orders_per_10min must not be negative (got %d)", t.MaxOrdersPer10Min))
	}
	if p := t.MaxSymbolSharePct; math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 100 {
		errs = append(errs, fmt.Errorf("trading_risk.max_symbol_share_pct must be between 0 and 100 (got %v)", p))
	} else if p > 0 {
		// No portfolio source is wired into the engine yet, and a cap whose share
		// cannot be measured refuses the order, so enforcing it would block every buy.
		// A later change that passes an Exposure to tools.NewPolicyEngine (the gateway
		// builds the engine in policy_wiring.go) lifts this check; until then live mode
		// is not armed while the cap is set.
		errs = append(errs, fmt.Errorf("trading_risk.max_symbol_share_pct is not supported yet (got %v): no portfolio source is wired, so the cap cannot be measured; leave it 0", p))
	}
	for _, s := range t.SymbolAllowlist {
		if strings.TrimSpace(s) == "" {
			errs = append(errs, errors.New("trading_risk.symbol_allowlist must not contain an empty symbol"))
			break
		}
	}
	return errors.Join(errs...)
}

// reportTradingRisk is called by both loaders, beside reportProactive. It never
// fails the load; an invalid brake is logged once per process and the engine
// treats the invalid value as off.
func reportTradingRisk(t TradingRiskConfig) {
	if err := ValidateTradingRisk(t); err != nil {
		logProactiveOnce(proactiveErrorLog, "trading_risk: invalid policy brake, ignoring it: "+err.Error())
	}
}
