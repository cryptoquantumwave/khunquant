package config

import (
	"strings"
	"testing"
)

// A config written before proactive.attention.voice existed gets the agent's voice, and so
// does an empty value; a wrong one is refused with the choices.
func TestAttentionVoice(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"before the field":  {`{"proactive": {"enabled": true, "attention": {"mode": "live", "daily_budget": 7}}}`, "agent"},
		"no section at all": {`{}`, "agent"},
		"empty":             {`{"proactive": {"attention": {"voice": ""}}}`, "agent"},
		"agent":             {`{"proactive": {"attention": {"voice": "agent"}}}`, "agent"},
		"template":          {`{"proactive": {"attention": {"voice": " Template "}}}`, "template"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadConfig(writeRawConfig(t, tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateProactive(cfg.Proactive); err != nil {
				t.Errorf("refused: %v", err)
			}
			if got := cfg.Proactive.Effective().AttentionVoice; got != tc.want {
				t.Errorf("voice = %q, want %q", got, tc.want)
			}
		})
	}
	c := defaultProactiveConfig()
	c.Attention.Voice = "llm"
	if err := ValidateProactive(c); err == nil || !strings.Contains(err.Error(), "proactive.attention.voice") || !strings.Contains(err.Error(), "agent|template") {
		t.Errorf("err = %v", err)
	}
	t.Setenv("KHUNQUANT_PROACTIVE_ATTENTION_VOICE", "template")
	cfg, err := LoadConfig(writeRawConfig(t, `{}`))
	if err != nil || cfg.Proactive.Attention.Voice != "template" {
		t.Errorf("from the environment: %q, %v", cfg.Proactive.Attention.Voice, err)
	}
}
