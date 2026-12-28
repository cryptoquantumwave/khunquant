package agent

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// startedAgents builds the agents the way a start does: the provider first, then
// the loop on the same config.
func startedAgents(t *testing.T, cfg *config.Config) *AgentRegistry {
	t.Helper()
	provider, _, err := providers.CreateProvider(cfg)
	if err != nil {
		t.Fatalf("CreateProvider: %v", err)
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, provider)
	t.Cleanup(func() {
		al.Close()
		msgBus.Close()
	})
	return al.GetRegistry()
}

func modelEntry(name, model string, window, maxTokens int, thinking string) config.ModelConfig {
	return config.ModelConfig{
		ModelName:     name,
		Model:         model,
		APIBase:       "http://127.0.0.1:1/v1",
		ContextWindow: window,
		MaxTokens:     maxTokens,
		ThinkingLevel: thinking,
	}
}

func modelEntryConfig(t *testing.T, chosen string, entries ...config.ModelConfig) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.Agents.Defaults.ModelName = chosen
	cfg.ModelList = entries
	return cfg
}

func assertAgentModel(t *testing.T, a *AgentInstance, id string, window, maxTokens int, thinking ThinkingLevel) {
	t.Helper()
	if a.Model != id || a.ContextWindow != window || a.MaxTokens != maxTokens || a.ThinkingLevel != thinking {
		t.Fatalf("model %q window %d max_tokens %d thinking %q, want %q %d %d %q",
			a.Model, a.ContextWindow, a.MaxTokens, a.ThinkingLevel, id, window, maxTokens, thinking)
	}
}

func TestModelEntrySettings_NameDiffersFromID(t *testing.T) {
	cfg := modelEntryConfig(t, "my-model", modelEntry("my-model", "openai/real-id", 262144, 4000, "high"))
	a := startedAgents(t, cfg).GetDefaultAgent()
	assertAgentModel(t, a, "real-id", 262144, 4000, ThinkingHigh)
	if got := cfg.Agents.Defaults.ModelName; got != "my-model" {
		t.Fatalf("model_name = %q", got)
	}
}

// Two entries send the same ID: the settings and the provider label are those of
// the chosen one, not of the first that has the ID.
func TestModelEntrySettings_TwoEntriesOneID(t *testing.T) {
	cfg := modelEntryConfig(t, "second",
		modelEntry("first", "openai/real-id", 100000, 1000, "low"),
		modelEntry("second", "vllm/real-id", 200000, 2000, "high"))
	a := startedAgents(t, cfg).GetDefaultAgent()
	assertAgentModel(t, a, "real-id", 200000, 2000, ThinkingHigh)
	if len(a.Candidates) == 0 || a.Candidates[0].Provider != "vllm" || a.Candidates[0].Model != "real-id" {
		t.Fatalf("candidates = %+v", a.Candidates)
	}
}

func TestModelEntrySettings_LoadBalancedUsesTheEntryInUse(t *testing.T) {
	entries := []config.ModelConfig{
		modelEntry("pool", "openai/id-a", 100000, 1000, "low"),
		modelEntry("pool", "openai/id-b", 200000, 2000, "high"),
	}
	// Several starts, so both sides of the round robin are met.
	for range 3 {
		a := startedAgents(t, modelEntryConfig(t, "pool", entries...)).GetDefaultAgent()
		switch a.Model {
		case "id-a":
			assertAgentModel(t, a, "id-a", 100000, 1000, ThinkingLow)
		default:
			assertAgentModel(t, a, "id-b", 200000, 2000, ThinkingHigh)
		}
	}
}

func TestModelEntrySettings_AgentWithItsOwnModel(t *testing.T) {
	cfg := modelEntryConfig(t, "my-model",
		modelEntry("my-model", "openai/real-id", 262144, 4000, "high"),
		modelEntry("other", "openai/other-id", 50000, 500, "low"))
	cfg.Agents.List = []config.AgentConfig{
		{ID: "main", Default: true},
		{ID: "helper", Model: &config.AgentModelConfig{Primary: "other"}},
	}
	registry := startedAgents(t, cfg)
	main, ok := registry.GetAgent("main")
	if !ok {
		t.Fatal("no main agent")
	}
	assertAgentModel(t, main, "real-id", 262144, 4000, ThinkingHigh)
	helper, ok := registry.GetAgent("helper")
	if !ok {
		t.Fatal("no helper agent")
	}
	assertAgentModel(t, helper, "other", 50000, 500, ThinkingLow)
}
