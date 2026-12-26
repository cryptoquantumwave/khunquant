package providers

import (
	"errors"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

func isRefused(err error) bool { return errors.Is(err, ErrSearchToolRefused) }

// Who can search, and how: inside a turn, or in a call of its own. A provider whose
// searches are billed apart searches only when the owner switched it on.
func TestWhichProvidersSearch(t *testing.T) {
	prev := getCredential
	t.Cleanup(func() { getCredential = prev })
	const no, inTurn, apart = "no", "in the turn", "in a call of its own"
	for _, tc := range []struct {
		name  string
		cfg   config.ModelConfig
		token string
		want  string
	}{
		{"ChatGPT login", config.ModelConfig{Model: "openai/gpt-5", AuthMethod: "oauth"}, "t", inTurn},
		{"Antigravity login", config.ModelConfig{Model: "antigravity/gemini-4-hydrogen-medium", AuthMethod: "oauth"}, "", apart},
		{"Gemini Code Assist login", config.ModelConfig{Model: "gemini-code-assist/gemini-2.5-flash", AuthMethod: "oauth"}, "", apart},
		{"Claude subscription, command line", config.ModelConfig{Model: "anthropic/claude-sonnet-5-5", AuthMethod: "oauth"}, "sk-ant-oat01-x", apart},
		{"Claude subscription, console", config.ModelConfig{Model: "anthropic/claude-sonnet-5-5", AuthMethod: "token"}, "sk-ant-oat01-x", apart},
		{"an Anthropic API key as a login", config.ModelConfig{Model: "anthropic/claude-sonnet-5-5", AuthMethod: "token"}, "sk-ant-api03-x", no},
		{"the same, switched on", config.ModelConfig{Model: "anthropic/claude-sonnet-5-5", AuthMethod: "token", WebSearch: true}, "sk-ant-api03-x", apart},
		{"Anthropic API key", config.ModelConfig{Model: "anthropic-messages/claude-sonnet-5-5"}, "", no},
		{"the same, switched on", config.ModelConfig{Model: "anthropic-messages/claude-sonnet-5-5", WebSearch: true}, "", apart},
		{"Anthropic API key, OpenAI-compatible", config.ModelConfig{Model: "anthropic/claude-sonnet-5-5", WebSearch: true}, "", no},
		{"OpenAI API key", config.ModelConfig{Model: "openai/gpt-5", WebSearch: true}, "", no},
		{"Gemini API key", config.ModelConfig{Model: "gemini/gemini-3-flash", WebSearch: true}, "", no},
		{"OpenRouter", config.ModelConfig{Model: "openrouter/openai/gpt-5"}, "", no},
		{"Claude CLI", config.ModelConfig{Model: "claude-cli/claude-code"}, "", no},
		{"Codex CLI", config.ModelConfig{Model: "codex-cli/codex-cli"}, "", no},
	} {
		getCredential = func(string) (*auth.AuthCredential, error) {
			return &auth.AuthCredential{AccessToken: tc.token, AccountID: "a"}, nil
		}
		tc.cfg.ModelName, tc.cfg.APIKey = "it", *config.NewSecureString("k")
		p, _, err := CreateProviderFromConfig(&tc.cfg)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := no
		if HasNativeSearch(p) {
			got = apart
			if SearchesInTurn(p) {
				got = inTurn
			}
		}
		if got != tc.want {
			t.Errorf("%s (%s): searches %s, want %s", tc.name, tc.cfg.Model, got, tc.want)
		}
	}
}
