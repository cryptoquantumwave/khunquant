// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package agent

import (
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tokenizer"
)

// parseTurnBoundaries returns the starting index of each Turn in the history.
// A Turn is a complete "user input → LLM iterations → final response" cycle
// (as defined in #1316). Each Turn begins at a user message and extends
// through all subsequent assistant/tool messages until the next user message.
//
// Cutting at a Turn boundary guarantees that no tool-call sequence
// (assistant+ToolCalls → tool results) is split across the cut.
func parseTurnBoundaries(history []providers.Message) []int {
	var starts []int
	for i, msg := range history {
		if msg.Role == "user" {
			starts = append(starts, i)
		}
	}
	return starts
}

// isSafeBoundary reports whether index is a valid Turn boundary — i.e.,
// a position where the kept portion (history[index:]) begins at a user
// message, so no tool-call sequence is torn apart.
func isSafeBoundary(history []providers.Message, index int) bool {
	if index <= 0 || index >= len(history) {
		return true
	}
	return history[index].Role == "user"
}

// findSafeBoundary locates the nearest Turn boundary to targetIndex.
// It prefers the boundary at or before targetIndex (preserving more recent
// context). Falls back to the nearest boundary after targetIndex, and
// returns targetIndex unchanged only when no Turn boundary exists at all.
func findSafeBoundary(history []providers.Message, targetIndex int) int {
	if len(history) == 0 {
		return 0
	}
	if targetIndex <= 0 {
		return 0
	}
	if targetIndex >= len(history) {
		return len(history)
	}

	turns := parseTurnBoundaries(history)
	if len(turns) == 0 {
		return targetIndex
	}

	// Find the last Turn boundary at or before targetIndex.
	// Prefer backward: keeps more recent messages.
	backward := -1
	for _, t := range turns {
		if t <= targetIndex {
			backward = t
		}
	}
	if backward > 0 {
		return backward
	}

	// No valid Turn boundary before target (or only at index 0 which
	// would keep everything). Use the first Turn after targetIndex.
	for _, t := range turns {
		if t > targetIndex {
			return t
		}
	}

	// No Turn boundary after targetIndex either. The only boundary is at
	// index 0, meaning the entire history is a single Turn. Return 0 to
	// signal that safe compression is not possible — callers check for
	// mid <= 0 and skip compression in that case.
	return 0
}

// estimateMessageTokens estimates the tokens one message adds to a request. It
// is the calibrated, script-aware estimate in pkg/tokenizer; see the
// calibration notes there for the measurements behind it.
func estimateMessageTokens(msg providers.Message) int {
	return tokenizer.EstimatePromptMessageTokens(msg)
}

// estimateToolDefsTokens estimates the tokens the tool definitions add to a
// request: name, description and JSON-schema parameters of each.
func estimateToolDefsTokens(defs []providers.ToolDefinition) int {
	return tokenizer.EstimatePromptToolDefsTokens(defs)
}

// contextBudget is the estimated cost of one request against a model's window.
// The same numbers drive the compression trigger and the per-turn log line, so
// the line explains the decision.
type contextBudget struct {
	System  int // the system message (prompt, workspace files, skills, summary)
	Tools   int // tool definitions
	History int // every message after the system message, the new user turn included
	Reserve int // the max_tokens the provider is asked for
	Window  int // the model's context window
}

// Used is what the request needs: input plus the output reserve.
func (b contextBudget) Used() int { return b.System + b.Tools + b.History + b.Reserve }

// Over reports whether the request exceeds the window.
func (b contextBudget) Over() bool { return b.Used() > b.Window }

// HistoryRoom is how many tokens of history fit beside everything else. It is
// negative when the system prompt, tools and reserve alone exceed the window.
func (b contextBudget) HistoryRoom() int { return b.Window - b.Reserve - b.System - b.Tools }

// measureContextBudget prices an assembled request. messages[0] is the system
// message when the first message has role "system".
func measureContextBudget(
	contextWindow int,
	messages []providers.Message,
	toolDefs []providers.ToolDefinition,
	maxTokens int,
) contextBudget {
	b := contextBudget{Tools: estimateToolDefsTokens(toolDefs), Reserve: maxTokens, Window: contextWindow}
	for i, m := range messages {
		if i == 0 && m.Role == "system" {
			b.System = estimateMessageTokens(m)
			continue
		}
		b.History += estimateMessageTokens(m)
	}
	return b
}

// isOverContextBudget checks whether the assembled messages plus tool definitions
// and output reserve would exceed the model's context window. This enables
// proactive compression before calling the LLM, rather than reacting to 400 errors.
func isOverContextBudget(
	contextWindow int,
	messages []providers.Message,
	toolDefs []providers.ToolDefinition,
	maxTokens int,
) bool {
	return measureContextBudget(contextWindow, messages, toolDefs, maxTokens).Over()
}

// logContextBudget writes the one line per turn that explains the budget
// decision: what the request costs, in estimated tokens, part by part, and
// whether history had to be trimmed to make it fit. When it did, the numbers
// are those before the trim (the cause) and after it (the result). A request
// that is still over after the trim is a warning, since the provider may
// reject it.
func logContextBudget(sessionKey string, before, after contextBudget, droppedMsgs int) {
	fields := map[string]any{
		"session_key": sessionKey,
		"system":      before.System,
		"tools":       before.Tools,
		"history":     before.History,
		"reserve":     before.Reserve,
		"window":      before.Window,
		"used":        before.Used(),
		"over":        before.Over(),
	}
	if before.Over() {
		fields["dropped_msgs"] = droppedMsgs
		fields["history_after"] = after.History
		fields["used_after"] = after.Used()
		fields["over_after"] = after.Over()
	}
	if after.Over() {
		logger.WarnCF("agent", "Context budget: still over the window after trimming", fields)
		return
	}
	logger.InfoCF("agent", "Context budget", fields)
}
