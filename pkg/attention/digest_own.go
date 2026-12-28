package attention

import (
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// A digest of the agent's own sentences alone (the hourly check's, kept for the morning).
// No model may be told them, since the turn that wrote them may have read outside text, and
// the owner is not to read them as a report: code puts a short lead before them, and neither
// title, heading nor bullet. What the template says besides stays.

// ownWords reports whether c is a sentence of the agent's that may stand as chat. It passes
// what it passes when it is sent at once (markup) and, having no heading over it, what a
// model's note passes.
func ownWords(c proactive.Candidate) bool {
	return c.AgentWritten && strings.TrimSpace(c.Title) != "" && !proactive.ContainsMarkup(c.Title) &&
		CheckNote(c.Title) == nil
}

// ownDigest is lines, every one the agent's, as chat.
func ownDigest(lines []*digestLine, more int, thai bool, now time.Time) string {
	lead := "Here is what I noted earlier."
	if thai {
		lead = "มีเรื่องที่ผมจดไว้ก่อนหน้านี้ อยากเล่าให้ฟังครับ"
	}
	out := []string{lead}
	for _, l := range lines {
		out = append(out, l.chatLine(now, thai))
	}
	switch {
	case more <= 0:
	case thai:
		out = append(out, "ยังมีอีก "+strconv.Itoa(more)+" เรื่องที่ผมจดไว้ครับ")
	default:
		out = append(out, "I noted "+strconv.Itoa(more)+" more besides these.")
	}
	return joinBlocks(out...)
}

// chatLine is the agent's sentence of l with the time it was written, as one says it.
func (l *digestLine) chatLine(now time.Time, thai bool) string {
	when := spokenTime(l.first, now, thai)
	text := l.own
	if l.decisions > 1 {
		n, last := strconv.Itoa(l.decisions), spokenTime(l.last, now, thai)
		if thai {
			text += " (จดไว้ " + n + " ครั้ง ล่าสุด" + last + ")"
		} else {
			text += " (noted " + n + " times, last " + last + ")"
		}
	}
	text += l.notes
	if thai {
		return when + " " + text
	}
	return strings.ToUpper(when[:1]) + when[1:] + " — " + text
}

// spokenTime is t as somebody says it at now: "at 09:59", "yesterday at 09:59".
func spokenTime(t, now time.Time, thai bool) string {
	day, today, yesterday := t.Format(time.DateOnly), "", ""
	if !now.IsZero() {
		now = now.In(t.Location())
		today, yesterday = now.Format(time.DateOnly), now.AddDate(0, 0, -1).Format(time.DateOnly)
	}
	clock := t.Format("15:04")
	switch {
	case today == "" || day == today:
		if thai {
			return "เมื่อ " + clock + " น."
		}
		return "at " + clock
	case day == yesterday:
		if thai {
			return "เมื่อวานตอน " + clock + " น."
		}
		return "yesterday at " + clock
	case thai:
		return "เมื่อ " + strconv.Itoa(t.Day()) + " " + thaiMonths[t.Month()-1] + " ตอน " + clock + " น."
	}
	return "on " + t.Format("2 Jan") + " at " + clock
}

// leadOwn is m, the digest as code wrote it, laid out as the agent's own sentences, behind
// the suggestions that wait for an answer. The session has what the owner is shown, as when
// the sentences are sent at once.
func (w digestWords) leadOwn(m Message) Message {
	m.Body = joinBlocks(w.first, w.own)
	if m.SessionRestricted {
		m.SessionBody = joinBlocks(w.firstInSession, w.own)
	}
	m.TitleInBody = true
	return m
}
