package common

import "testing"

func TestClaudeTakesThinkingBudget(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-3-5-sonnet-20241022": true,
		"claude-3-7-sonnet-20250219": true,
		"claude-sonnet-4-20250514":   true,
		"claude-haiku-4-5-20251001":  true,
		"claude-opus-4-5":            true,
		"claude-sonnet-4-6":          true,
		"claude-opus-4.6":            true,
		"claude-mythos-preview":      true,
		"claude-opus-4-7":            false,
		"claude-opus-4.8":            false,
		"claude-sonnet-5":            false,
		"claude-sonnet-5-6":          false,
		"claude-opus-5-5":            false,
		"claude-haiku-5-5":           false,
		"claude-fable-5-1":           false,
		"claude-mythos-5-2":          false,
		"kimi-k2":                    true,
		"":                           true,
	} {
		if got := ClaudeTakesThinkingBudget(model); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}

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
