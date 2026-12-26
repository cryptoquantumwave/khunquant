package common

import "testing"

func TestClaudeTakesTemperature(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-3-5-sonnet-20241022": true,
		"claude-sonnet-4-20250514":   true,
		"claude-haiku-4-5-20251001":  true,
		"claude-sonnet-4.6":          true,
		"claude-opus-4-6":            true,
		"claude-opus-4-7":            false,
		"claude-sonnet-5":            false,
		"claude-sonnet-5-5":          false,
		"claude-sonnet-5.5":          false,
		"claude-haiku-5-5":           false,
		"claude-fable-5-1":           false,
		"kimi-k2":                    true,
		"":                           true,
	} {
		if got := ClaudeTakesTemperature(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}
