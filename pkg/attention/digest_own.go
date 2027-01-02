package attention

import (
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// A digest of the agent's own sentences (the hourly check's, kept for the morning), alone or
// beside items from outside. No model is asked to word it: it may not be told the sentences,
// since the turn that wrote them may have read outside text, and they are the words already,
// news beside them or not. The owner is not to read them as a report: code puts a short lead
// before them, and neither title, heading nor bullet. What the template says besides stays.

// ownWords reports whether c is a message of the agent's that may stand as chat. All of it
// passes what it passes when it is sent at once (markup); its first line, having no heading
// over it, also passes what a model's note does, a title's length at a time.
func ownWords(c proactive.Candidate) bool {
	if !c.AgentWritten || strings.TrimSpace(c.Title) == "" ||
		proactive.ContainsMarkup(ownLine(c)+"\n"+c.Prose) {
		return false
	}
	for rest := ownLine(c); rest != ""; {
		var part string
		if part, rest = SplitTitle(rest); CheckNote(part) != nil {
			return false
		}
	}
	return true
}

// ownLine is the whole first line of the agent's message c.
func ownLine(c proactive.Candidate) string {
	return itemTitle(c) + titleRest(Item{Candidate: c, TitleRest: c.TitleRest})
}

// ownProse is the further lines of c, each cleaned, "" when there are none.
func ownProse(c proactive.Candidate) string {
	var out []string
	for _, raw := range strings.Split(c.Prose, "\n") {
		if l := oneLine(raw, maxKeptProseRunes); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// inOwnWords reports whether items are a digest that code lays out as chat: at least one
// sentence of the agent's that may stand so, and beside them only what came from outside, news
// among it: no model is asked then.
func inOwnWords(items []Decision) bool {
	mine := false
	for _, d := range items {
		switch c := d.Candidate; {
		case ownWords(c):
			mine = true
		// An unmarked heartbeat item is no outside item: code's sweep summary, or a
		// sentence queued before the mark was kept.
		case c.AgentWritten || c.TriggerID == "heartbeat" || c.Trust != proactive.TrustUntrusted:
			return false
		}
	}
	return mine
}

// ownDigest is lines as chat: the agent's sentences, then what is from outside, said to be
// so, as it stands under a model's words. "" when no sentence of the agent's is shown.
func ownDigest(lines []*digestLine, more int, thai bool, now time.Time, quotes int) string {
	lead := "Here is what I noted earlier."
	if thai {
		lead = "มีเรื่องที่ผมจดไว้ก่อนหน้านี้ อยากเล่าให้ฟังครับ"
	}
	out := []string{lead}
	var outside []*digestLine
	for _, l := range lines {
		if l.own == "" {
			outside = append(outside, l)
			continue
		}
		out = append(out, l.chatLine(now, thai))
	}
	if len(out) == 1 {
		return ""
	}
	if len(outside) > 0 {
		label := "The following came from outside; I have not checked it."
		if thai {
			label = "ส่วนนี้มาจากข้างนอก ผมยังไม่ได้ตรวจครับ"
		}
		out = append(out, label+"\n"+shortLines(outside, 0, thai, now, quotes))
	}
	switch {
	case more <= 0:
	case len(outside) > 0:
		out = append(out, digestMore(more, thai)) // not all of them are the agent's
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
	if l.prose != "" {
		text += "\n" + l.prose
	}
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
	body, n := fitQuotes(w.quoted, func(n int) string { return joinBlocks(w.first, w.ownQuoting(n)) })
	m.Body = body
	if m.SessionRestricted || n > 0 {
		m.SessionRestricted, m.SessionBody = true, joinBlocks(w.firstInSession, w.own)
		if n > 0 {
			m.SessionBody = joinBlocks(m.SessionBody, SessionWithheld)
		}
	}
	m.TitleInBody = true
	return m
}
