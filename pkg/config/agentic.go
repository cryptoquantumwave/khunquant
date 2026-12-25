package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// Values of agentic.mode.
const (
	AgenticFull   = "full"   // the agent writes every message that can be written either way
	AgenticLow    = "low"    // code writes them, and no model is called for it
	AgenticCustom = "custom" // each feature as agentic.custom says
)

var agenticModes = []string{AgenticFull, AgenticLow, AgenticCustom}

// AgenticConfig is the "agentic" section: who writes the messages the assistant sends of its
// own accord. Read it with Config.WhoWrites only. The mode is resolved when it is asked and
// never written out per feature, so a feature of a later version follows Full and Low.
type AgenticConfig struct {
	// Mode is full, low or custom. Empty means the section was never set: the older setting
	// proactive.attention.voice decides then (template is low, anything else full).
	Mode string `json:"mode,omitempty" env:"KHUNQUANT_AGENTIC_MODE"`
	// Custom is who writes each feature (a switchable wording.Kind) in mode custom: agent or
	// template. One that is not named is the agent's. It is kept while another mode is on.
	Custom map[string]string `json:"custom,omitempty"`
}

// AgenticMode is the mode in effect. An unknown one is full, as if it were not set.
func (c *Config) AgenticMode() string {
	if m := normMode(c.Agentic.Mode); m != "" {
		m, _ = modeOrDefault(m, AgenticFull, agenticModes...)
		return m
	}
	if normMode(c.Proactive.Attention.Voice) == AttentionVoiceTemplate {
		return AgenticLow
	}
	return AgenticFull
}

// WhoWrites is the one place that says who writes a kind of message under this config.
func (c *Config) WhoWrites(k wording.Kind) wording.By {
	switch s, ok := wording.Of(k); {
	case !ok || s.Choice == wording.CodeOnly:
		return wording.ByTemplate
	case s.Choice == wording.AgentOnly:
		return wording.ByAgent
	}
	switch c.AgenticMode() {
	case AgenticLow:
		return wording.ByTemplate
	case AgenticCustom:
		if normMode(c.Agentic.Custom[string(k)]) == string(wording.ByTemplate) {
			return wording.ByTemplate
		}
	}
	return wording.ByAgent
}

// SetAgentic changes the mode, when there is one, and the features custom names. The older setting is kept in
// step with the mode: a version from before the section drops it when it saves the config and
// goes by proactive.attention.voice, and so does this one afterwards. Low stays Low that way;
// what is lost is Custom, which becomes Full.
func (c *Config) SetAgentic(mode *string, custom map[string]string) {
	if mode != nil {
		c.Agentic.Mode = normMode(*mode)
		c.Proactive.Attention.Voice = AttentionVoiceAgent
		if c.Agentic.Mode == AgenticLow {
			c.Proactive.Attention.Voice = AttentionVoiceTemplate
		}
	}
	if len(custom) > 0 {
		all := maps.Clone(c.Agentic.Custom) // another holder of the config may read the old one
		if all == nil {
			all = map[string]string{}
		}
		for name, by := range custom {
			all[strings.TrimSpace(name)] = normMode(by)
		}
		c.Agentic.Custom = all
	}
}

// ValidateAgentic reports what in the section, or in the older setting, is not understood. A
// form refuses it; the loaders warn and go on with the defaults, because no message may be
// lost to a typo about its wording.
func (c *Config) ValidateAgentic() error {
	var errs []error
	if _, ok := modeOrDefault(c.Agentic.Mode, "", agenticModes...); !ok {
		errs = append(errs, fmt.Errorf("agentic.mode %q is not one of %s; using %s", c.Agentic.Mode, strings.Join(agenticModes, "|"), AgenticFull))
	}
	for _, name := range slices.Sorted(maps.Keys(c.Agentic.Custom)) {
		if s, ok := wording.Of(wording.Kind(name)); !ok || s.Choice != wording.Switchable {
			errs = append(errs, fmt.Errorf("agentic.custom.%s is not a feature that can be chosen; ignoring it", name))
			continue
		}
		if _, ok := modeOrDefault(c.Agentic.Custom[name], "", voices...); !ok {
			errs = append(errs, fmt.Errorf("agentic.custom.%s %q is not one of %s; using %s",
				name, c.Agentic.Custom[name], strings.Join(voices, "|"), wording.ByAgent))
		}
	}
	if _, ok := modeOrDefault(c.Proactive.Attention.Voice, "", voices...); !ok {
		errs = append(errs, fmt.Errorf("proactive.attention.voice %q is not one of %s; using %s",
			c.Proactive.Attention.Voice, strings.Join(voices, "|"), AttentionVoiceAgent))
	}
	return errors.Join(errs...)
}

// reportAgentic is called by both loaders and never fails the load.
func reportAgentic(c *Config) {
	if err := c.ValidateAgentic(); err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			logProactiveOnce(proactiveWarnLog, line)
		}
	}
	// The older setting is "agent" in every saved config, so only "template" says that
	// somebody chose it.
	if c.Agentic.Mode != "" && c.AgenticMode() != AgenticLow && normMode(c.Proactive.Attention.Voice) == AttentionVoiceTemplate {
		logProactiveOnce(proactiveWarnLog, "agentic.mode is "+c.AgenticMode()+" and proactive.attention.voice (or KHUNQUANT_PROACTIVE_ATTENTION_VOICE) is template: "+
			"agentic.mode counts, the older setting is ignored")
	}
}
