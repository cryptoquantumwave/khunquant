package common

import (
	"regexp"
	"strconv"
)

// claudeVersion reads the version out of a Claude model ID: claude-sonnet-5-5,
// claude-opus-4.6, claude-sonnet-4-20250514. The older claude-3-5-sonnet has another order
// and does not match.
var claudeVersion = regexp.MustCompile(`claude-[a-z]+-(\d{1,2})(?:[-.](\d{1,2}))?(?:$|[^\d])`)

// ClaudeTakesTemperature reports whether a request for the model may set temperature. Claude
// models newer than 4.6 answer HTTP 400 when it is set at all. Any other model is taken to
// accept it.
func ClaudeTakesTemperature(model string) bool {
	return !claudeNewerThan46(model)
}

// ClaudeTakesThinkingBudget reports whether a request for the model may ask for thinking with a
// token budget (thinking.type "enabled" and budget_tokens). Claude models newer than 4.6 answer
// HTTP 400 to it: they take adaptive thinking, with the depth set by output_config.effort. Any
// other model is taken to accept a budget.
func ClaudeTakesThinkingBudget(model string) bool {
	return !claudeNewerThan46(model)
}

// claudeNewerThan46 is false for an ID that carries no version claudeVersion can read.
func claudeNewerThan46(model string) bool {
	m := claudeVersion.FindStringSubmatch(model)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 4 || (major == 4 && minor > 6)
}
