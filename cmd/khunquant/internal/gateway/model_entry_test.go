package gateway

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cryptoquantumwave/khunquant/cmd/khunquant/internal"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

func TestConfigReload_ModelEntrySettingsAndOwnersName(t *testing.T) {
	f := newAssemblyFixture(t, nil)
	createProvider = providers.CreateProvider // the fixture restores the original

	entry := func(c *config.Config) {
		c.Agents.Defaults.ModelName = "my-model"
		c.ModelList = []config.ModelConfig{{
			ModelName:     "my-model",
			Model:         "openai/real-id",
			APIBase:       "http://127.0.0.1:1/v1",
			ContextWindow: 262144,
			MaxTokens:     4000,
			ThinkingLevel: "high",
		}}
	}
	if err := f.reload(entry); err != nil {
		t.Fatal(err)
	}

	a := f.al.GetRegistry().GetDefaultAgent()
	if a.Model != "real-id" || a.ContextWindow != 262144 || a.MaxTokens != 4000 || a.ThinkingLevel != "high" {
		t.Fatalf("model %q window %d max_tokens %d thinking %q",
			a.Model, a.ContextWindow, a.MaxTokens, a.ThinkingLevel)
	}

	// The first token mint saves the running config.
	cfg := f.al.GetConfig()
	cfg.Gateway.ManagementToken = ""
	ensureManagementToken(cfg)
	data, err := os.ReadFile(internal.GetConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	var saved config.Config
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if got := saved.Agents.Defaults.ModelName; got != "my-model" {
		t.Fatalf("saved model_name = %q, want the owner's", got)
	}
}
