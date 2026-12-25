package providers

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

// config.WebSearchAvailable says whether news can search with the model itself, from the
// config alone. It must say what the provider the factory builds says.
func TestWebSearchAvailable_FollowsTheProviderFactory(t *testing.T) {
	prev := getCredential
	getCredential = func(string) (*auth.AuthCredential, error) {
		return &auth.AuthCredential{AccessToken: "t", AccountID: "a"}, nil
	}
	t.Cleanup(func() { getCredential = prev })

	searching := 0
	for _, m := range []config.ModelConfig{
		{Model: "openai/gpt-5", AuthMethod: "oauth"},
		{Model: "openai/gpt-5", AuthMethod: "token"},
		{Model: "gpt-5", AuthMethod: "oauth"},
		{Model: "openai/gpt-5"},
		{Model: "openai/gpt-5", AuthMethod: "codex-cli"},
		{Model: "anthropic/claude-sonnet-4.6", AuthMethod: "oauth"},
		{Model: "anthropic/claude-sonnet-4.6"},
		{Model: "anthropic-messages/claude-sonnet-4.6"},
		{Model: "antigravity/gemini-3-flash", AuthMethod: "oauth"},
		{Model: "openrouter/openai/gpt-5"},
		{Model: "claude-cli/claude-code"},
		{Model: "codex-cli/codex-cli"},
	} {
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
			cfg.ModelList = []config.ModelConfig{m, {ModelName: "other", Model: "anthropic/x"}}
			cfg.Agents.Defaults.ModelName = "it"
			if light {
				cfg.Agents.Defaults.ModelName = "other"
				cfg.Agents.Defaults.Routing = &config.RoutingConfig{Enabled: true, LightModel: "it"}
			}
			if got := cfg.WebSearchAvailable(); got != want {
				t.Errorf("%s (%s), light %v: available = %v, the provider says %v", m.Model, m.AuthMethod, light, got, want)
			}
			cfg.Tools.WebFetch.Enabled = false
			if cfg.WebSearchAvailable() {
				t.Errorf("%s: available with web_fetch off", m.Model)
			}
			cfg.Tools.WebFetch.Enabled, cfg.Tools.Web.Enabled = true, false
			if cfg.WebSearchAvailable() {
				t.Errorf("%s: available with web_search off", m.Model)
			}
		}
	}
	if searching != 3 {
		t.Errorf("%d of the models search by themselves, want the 3 with a ChatGPT login", searching)
	}
}
