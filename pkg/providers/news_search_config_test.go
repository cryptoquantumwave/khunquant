package providers

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

// config.WebSearchAvailable says whether news can search with the model itself, from the
// config alone. It must say what the provider the factory builds says.
func TestWebSearchAvailable_FollowsTheProviderFactory(t *testing.T) {
	token := ""
	subscription := func() bool { return IsClaudeSubscriptionToken(token) }
	prev := getCredential
	getCredential = func(string) (*auth.AuthCredential, error) {
		return &auth.AuthCredential{AccessToken: token, AccountID: "a"}, nil
	}
	t.Cleanup(func() { getCredential = prev })

	const apiKey, setupToken = "sk-ant-api03-x", "sk-ant-oat01-x"
	searching := 0
	for _, tc := range []struct {
		token string
		m     config.ModelConfig
	}{
		{apiKey, config.ModelConfig{Model: "openai/gpt-5", AuthMethod: "oauth"}},
		{apiKey, config.ModelConfig{Model: "openai/gpt-5", AuthMethod: "token"}},
		{apiKey, config.ModelConfig{Model: "gpt-5", AuthMethod: "oauth"}},
		{apiKey, config.ModelConfig{Model: "openai/gpt-5"}},
		{apiKey, config.ModelConfig{Model: "openai/gpt-5", WebSearch: true}},
		{apiKey, config.ModelConfig{Model: "openai/gpt-5", AuthMethod: "codex-cli"}},
		{setupToken, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6", AuthMethod: "oauth"}},
		{setupToken, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6", AuthMethod: "token"}},
		{apiKey, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6", AuthMethod: "token"}},
		{apiKey, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6", AuthMethod: "token", WebSearch: true}},
		{setupToken, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6"}},
		{setupToken, config.ModelConfig{Model: "anthropic/claude-sonnet-4.6", WebSearch: true}},
		{setupToken, config.ModelConfig{Model: "anthropic-messages/claude-sonnet-4.6"}},
		{apiKey, config.ModelConfig{Model: "anthropic-messages/claude-sonnet-4.6", WebSearch: true}},
		{apiKey, config.ModelConfig{Model: "antigravity/gemini-3-flash", AuthMethod: "oauth"}},
		{apiKey, config.ModelConfig{Model: "antigravity/gemini-3-flash"}},
		{apiKey, config.ModelConfig{Model: "gemini-code-assist/gemini-2.5-flash", AuthMethod: "oauth"}},
		{apiKey, config.ModelConfig{Model: "google-gemini/gemini-2.5-flash", AuthMethod: "oauth"}},
		{apiKey, config.ModelConfig{Model: "gemini/gemini-2.5-flash", WebSearch: true}},
		{apiKey, config.ModelConfig{Model: "openrouter/openai/gpt-5"}},
		{apiKey, config.ModelConfig{Model: "claude-cli/claude-code"}},
		{apiKey, config.ModelConfig{Model: "codex-cli/codex-cli"}},
	} {
		m := tc.m
		token = tc.token
		m.ModelName, m.APIKey = "it", *config.NewSecureString("k")
		p, _, err := CreateProviderFromConfig(&m)
		if err != nil {
			t.Fatalf("%s: %v", m.Model, err)
		}
		want := HasNativeSearch(p)
		if want {
			searching++
		}
		for _, light := range []bool{false, true} {
			cfg := config.DefaultConfig()
			cfg.Tools.Web.DuckDuckGo.Enabled = false
			cfg.ModelList = []config.ModelConfig{m, {ModelName: "other", Model: "openrouter/x"}}
			cfg.Agents.Defaults.ModelName = "it"
			if light {
				cfg.Agents.Defaults.ModelName = "other"
				cfg.Agents.Defaults.Routing = &config.RoutingConfig{Enabled: true, LightModel: "it"}
			}
			if got := cfg.WebSearchAvailable(subscription); got != want {
				t.Errorf("%s (%s, %s), light %v: available = %v, the provider says %v", m.Model, m.AuthMethod, token, light, got, want)
			}
			cfg.Tools.WebFetch.Enabled = false
			if cfg.WebSearchAvailable(subscription) {
				t.Errorf("%s: available with web_fetch off", m.Model)
			}
			cfg.Tools.WebFetch.Enabled, cfg.Tools.Web.Enabled = true, false
			if cfg.WebSearchAvailable(subscription) {
				t.Errorf("%s: available with web_search off", m.Model)
			}
		}
	}
	if searching != 11 {
		t.Errorf("%d of the models search by themselves, want 11: 3 ChatGPT, 4 Claude, 4 Google", searching)
	}
}
