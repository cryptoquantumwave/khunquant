package agent

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

const (
	// protectedRecentTurns is how many of the newest Turns a normal trim never
	// drops. A Turn runs from a user message to the next one, tool calls and
	// their results included, so two Turns hold the exchange before the new
	// message (an assistant proposal and the user's turn it answers) and any
	// tool-call pairs inside them, together.
	protectedRecentTurns = 2

	// carriedMessageMaxRunes caps the assistant message carried across a cut.
	carriedMessageMaxRunes = 4000

	// summaryNoteMargin is the tokens a trim reserves for the note it adds to
	// the session summary (and so to the system prompt).
	summaryNoteMargin = 64
)

// emergencyNoteRe matches the note a trim leaves in the session summary.
var emergencyNoteRe = regexp.MustCompile(`\[Emergency compression dropped (\d+) oldest messages due to context limit\]\n*`)

// turnStarts returns the index where each Turn of history begins. Messages
// before the first user message (a proactive assistant message that opened the
// session, or one carried across an earlier cut) form a Turn of their own.
func turnStarts(history []providers.Message) []int {
	starts := parseTurnBoundaries(history)
	if len(history) > 0 && (len(starts) == 0 || starts[0] > 0) {
		starts = append([]int{0}, starts...)
	}
	return starts
}

// carriedMessage returns the assistant message directly before a cut, when it
// is plain text, so it can be kept in front of the first kept message. A user's
// reply ("ok", "ตกลง") then never survives without the question it answers: the
// Turn boundary falls between the question (the end of one Turn) and the reply
// (the start of the next), so a cut at it would otherwise keep one and drop the
// other. Context building opens a conversation that starts with an assistant
// message with a placeholder user turn, so the carried message is safe for
// every provider.
func carriedMessage(history []providers.Message, cut int) (providers.Message, bool) {
	if cut <= 0 || cut > len(history) {
		return providers.Message{}, false
	}
	m := history[cut-1]
	if m.Role != "assistant" || len(m.ToolCalls) > 0 || m.Content == "" || len(m.Media) > 0 {
		return providers.Message{}, false
	}
	if r := []rune(m.Content); len(r) > carriedMessageMaxRunes {
		m.Content = string(r[:carriedMessageMaxRunes]) + "…"
	}
	return m, true
}

// trimSessionHistory shrinks a session's history when the context is over its
// limit and returns how many messages it removed. It cuts only at Turn
// boundaries, so a tool-call sequence is never torn apart, and it keeps the
// protectedRecentTurns newest Turns.
//
// With fit set, it drops the oldest Turns, as few as needed, until the rest
// costs at most room tokens (the proactive path knows what fits). Without it
// (the provider already rejected the request, so nothing is known about what
// fits) it drops the oldest half of the Turns. If the newest Turns alone are
// still too many, the second case keeps only the newest Turn, and a lone Turn
// keeps only its user message: a last resort that breaks Turn atomicity, to
// avoid a context-exceeded loop.
//
// The assistant message just before the cut is carried across it (see
// carriedMessage). Session history holds only user/assistant/tool messages;
// the system prompt is built per request. The trim is recorded in the session
// summary, one cumulative note, so BuildMessages tells the model that older
// messages are gone. It writes through to the session store, the source of
// truth the agent loop re-reads after compaction.
func trimSessionHistory(agent *AgentInstance, sessionKey string, fit bool, room int) int {
	if agent == nil {
		return 0
	}
	history := agent.Sessions.GetHistory(sessionKey)
	if len(history) <= 2 {
		return 0
	}

	starts := turnStarts(history)
	n := len(starts)
	protectedFrom := 0
	if n > protectedRecentTurns {
		protectedFrom = starts[n-protectedRecentTurns]
	}

	cut := 0
	switch {
	case fit:
		// Nothing droppable beyond the protected Turns: leave the history be.
		// The provider's own error, if it comes, takes the retry path.
		if protectedFrom == 0 {
			return 0
		}
		// suffix[i] is the cost of history[i:].
		suffix := make([]int, len(history)+1)
		for i := len(history) - 1; i >= 0; i-- {
			suffix[i] = suffix[i+1] + estimateMessageTokens(history[i])
		}
		cut = protectedFrom
		for k := 1; k < n && starts[k] <= protectedFrom; k++ {
			cost := suffix[starts[k]]
			if carried, ok := carriedMessage(history, starts[k]); ok {
				cost += estimateMessageTokens(carried) // kept across the cut too
			}
			if cost <= room {
				cut = starts[k]
				break
			}
		}
	default:
		if n >= 2 {
			cut = starts[n/2]
		} else {
			cut = findSafeBoundary(history, len(history)/2)
		}
		if cut > protectedFrom {
			cut = protectedFrom
		}
		if cut <= 0 && n >= 2 {
			cut = starts[n-1] // the protected Turns alone are too big: keep the newest
		}
	}

	var kept []providers.Message
	if cut > 0 {
		if carried, ok := carriedMessage(history, cut); ok {
			kept = append(kept, carried)
		}
		kept = append(kept, history[cut:]...)
	}
	if !fit && (cut <= 0 || len(kept) >= len(history)) {
		// Nothing was shed (a lone Turn, or the newest Turn is itself the
		// oversized one, e.g. one user message and a huge tool result). Keep
		// only the most recent user message and the question before it.
		kept = lastResortHistory(history)
	}
	dropped := len(history) - len(kept)
	if dropped <= 0 {
		return 0
	}

	agent.Sessions.SetSummary(sessionKey, summaryWithTrimNote(agent.Sessions.GetSummary(sessionKey), dropped))
	agent.Sessions.SetHistory(sessionKey, kept)
	agent.Sessions.Save(sessionKey)

	logger.WarnCF("agent", "Forced compression executed", map[string]any{
		"session_key":  sessionKey,
		"dropped_msgs": dropped,
		"new_count":    len(kept),
		"fit":          fit,
	})
	return dropped
}

// lastResortHistory keeps the most recent user message, with the assistant
// text just before it so the message is not left without the question it
// answers. Everything after the user message (tool calls and results) goes
// together. It is the one place a Turn is broken, to escape a request that is
// over the window however the older Turns are cut.
func lastResortHistory(history []providers.Message) []providers.Message {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role != "user" {
			continue
		}
		var kept []providers.Message
		if carried, ok := carriedMessage(history, i); ok {
			kept = append(kept, carried)
		}
		return append(kept, history[i])
	}
	return history
}

// forceCompressSessionHistory is the emergency reducer used when the provider
// rejected a request or the budget is not known: it drops the oldest half of
// the Turns, protecting the newest ones.
func forceCompressSessionHistory(agent *AgentInstance, sessionKey string) {
	trimSessionHistory(agent, sessionKey, false, 0)
}

// summaryWithTrimNote returns summary with its trim notes replaced by one that
// counts everything dropped so far, instead of one line per trim.
func summaryWithTrimNote(summary string, dropped int) string {
	total := dropped
	for _, m := range emergencyNoteRe.FindAllStringSubmatch(summary, -1) {
		if n, err := strconv.Atoi(m[1]); err == nil {
			total += n
		}
	}
	rest := strings.TrimSpace(emergencyNoteRe.ReplaceAllString(summary, ""))
	note := fmt.Sprintf("[Emergency compression dropped %d oldest messages due to context limit]", total)
	if rest == "" {
		return note
	}
	return rest + "\n\n" + note
}
