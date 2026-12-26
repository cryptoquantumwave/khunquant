package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// Who writes, for every way the settings can be: the older key alone, the section alone, both,
// and values nobody knows. A wrong value never fails the load nor takes the owner away.
func TestWhoWrites(t *testing.T) {
	const agent, template = wording.ByAgent, wording.ByTemplate
	const owner = `"enabled": true, "owner": {"channel": "telegram", "chat_id": "123456789", "sender_id": "telegram:123456789"}`
	for name, tc := range map[string]struct {
		body, voiceEnv, modeEnv string
		mode                    string
		alerts, news            wording.By
		warns                   string // part of a warning, "" for none
	}{
		"nothing set":              {body: `{}`, mode: "full", alerts: agent, news: agent},
		"older key, agent":         {body: `{"proactive": {` + owner + `, "attention": {"voice": "agent"}}}`, mode: "full", alerts: agent, news: agent},
		"older key, empty":         {body: `{"proactive": {` + owner + `, "attention": {"voice": ""}}}`, mode: "full", alerts: agent, news: agent},
		"older key, template":      {body: `{"proactive": {` + owner + `, "attention": {"voice": " Template "}}}`, mode: "low", alerts: template, news: template},
		"older key, unknown":       {body: `{"proactive": {` + owner + `, "attention": {"voice": "llm"}}}`, mode: "full", alerts: agent, news: agent, warns: "proactive.attention.voice"},
		"older variable":           {body: `{}`, voiceEnv: "template", mode: "low", alerts: template, news: template},
		"full":                     {body: `{"agentic": {"mode": "full"}}`, mode: "full", alerts: agent, news: agent},
		"low":                      {body: `{"agentic": {"mode": " LOW "}}`, mode: "low", alerts: template, news: template},
		"custom":                   {body: `{"agentic": {"mode": "custom", "custom": {"news": "template"}}}`, mode: "custom", alerts: agent, news: template},
		"custom kept while full":   {body: `{"agentic": {"mode": "full", "custom": {"news": "template"}}}`, mode: "full", alerts: agent, news: agent},
		"both, the section counts": {body: `{"proactive": {"attention": {"voice": "template"}}, "agentic": {"mode": "full"}}`, mode: "full", alerts: agent, news: agent, warns: "the older setting is ignored"},
		"both, in step":            {body: `{"proactive": {"attention": {"voice": "agent"}}, "agentic": {"mode": "low"}}`, mode: "low", alerts: template, news: template},
		"variable for the mode":    {body: `{"agentic": {"mode": "full"}}`, modeEnv: "low", mode: "low", alerts: template, news: template},
		"unknown mode":             {body: `{"agentic": {"mode": "turbo"}}`, mode: "full", alerts: agent, news: agent, warns: "agentic.mode"},
		"unknown value":            {body: `{"agentic": {"mode": "custom", "custom": {"alerts": "llm", "news": "template"}}}`, mode: "custom", alerts: agent, news: template, warns: "agentic.custom.alerts"},
		"unknown feature":          {body: `{"agentic": {"mode": "custom", "custom": {"horoscope": "agent"}}}`, mode: "custom", alerts: agent, news: agent, warns: "agentic.custom.horoscope"},
		"not a choice":             {body: `{"agentic": {"mode": "custom", "custom": {"orders": "agent"}}}`, mode: "custom", alerts: agent, news: agent, warns: "agentic.custom.orders"},
	} {
		t.Run(name, func(t *testing.T) {
			_, warns := captureProactiveLogs(t)
			if tc.voiceEnv != "" {
				t.Setenv("KHUNQUANT_PROACTIVE_ATTENTION_VOICE", tc.voiceEnv)
			}
			if tc.modeEnv != "" {
				t.Setenv("KHUNQUANT_AGENTIC_MODE", tc.modeEnv)
			}
			cfg, err := LoadConfig(writeRawConfig(t, tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.AgenticMode() != tc.mode || cfg.WhoWrites(wording.Alerts) != tc.alerts || cfg.WhoWrites(wording.News) != tc.news {
				t.Errorf("mode %s, alerts %s, news %s", cfg.AgenticMode(), cfg.WhoWrites(wording.Alerts), cfg.WhoWrites(wording.News))
			}
			if cfg.WhoWrites(wording.Orders) != template || cfg.WhoWrites(wording.Protective) != template || cfg.WhoWrites(wording.Conversation) != agent {
				t.Error("a kind without a choice follows the setting")
			}
			if strings.Contains(tc.body, owner) && !cfg.Proactive.Effective().CanDeliver() {
				t.Error("the owner is gone")
			}
			got := ""
			for _, w := range *warns {
				if strings.Contains(w, "agentic") || strings.Contains(w, "voice") {
					got += w
				}
			}
			if !strings.Contains(got, tc.warns) || (tc.warns == "") != (got == "") {
				t.Errorf("warnings %q, want one with %q", got, tc.warns)
			}
		})
	}
}

// Saving keeps the choice for this version, and a version from before the section, which drops
// it and keeps the older key, leaves Low as Low.
func TestSetAgentic_SurvivesAnOlderVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for mode, after := range map[string]string{AgenticLow: AgenticLow, AgenticFull: AgenticFull, AgenticCustom: AgenticFull} {
		cfg := DefaultConfig()
		cfg.SetAgentic(&mode, map[string]string{"news": "template"})
		if err := SaveConfig(path, cfg); err != nil {
			t.Fatal(err)
		}
		back, err := LoadConfig(path)
		if err != nil || back.AgenticMode() != mode || back.Agentic.Custom["news"] != "template" {
			t.Fatalf("%s: read back %+v, %v", mode, back.Agentic, err)
		}
		// The older version writes what it knows.
		raw := map[string]any{}
		data, _ := os.ReadFile(path)
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		if delete(raw, "agentic"); raw["proactive"] == nil {
			t.Fatal("no proactive section")
		}
		data, _ = json.Marshal(raw)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if back, err = LoadConfig(path); err != nil || back.AgenticMode() != after {
			t.Errorf("%s after an older version saved: %s, %v; want %s", mode, back.AgenticMode(), err, after)
		}
	}
}
