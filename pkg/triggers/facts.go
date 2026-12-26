package triggers

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// factsLine is a candidate's Facts: the non-empty parts in one compact line. It is shown
// under the agent's own words, where a second full sentence would say the same thing twice.
// A line over proactive.MaxFactsRunes (long names chosen from outside) is given up, and the
// Title is shown in its place: a cut line could end inside a number.
func factsLine(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	line := strings.Join(out, " · ")
	if utf8.RuneCountInString(line) > proactive.MaxFactsRunes {
		return ""
	}
	return line
}

// signedPct is a change as a percentage with its sign.
func signedPct(v float64) string {
	if v > 0 {
		return "+" + pctText(v)
	}
	return pctText(v)
}

// leftOutFact is leftOutText as a part of a facts line.
func leftOutFact(thai bool, n int) string {
	switch {
	case thai:
		return "ไม่รวม " + strconv.Itoa(n) + " บัญชีที่อ่านไม่ได้"
	case n == 1:
		return "leaves out 1 account that can't be read"
	}
	return "leaves out " + strconv.Itoa(n) + " accounts that can't be read"
}

// lineText names the level an alert was set at, and says so when the value was over it all
// along.
func lineText(thai, above bool, threshold string, how crossed) string {
	line := say(thai, "line ", "เส้น ") + threshold
	switch {
	case !how.already || how.when != "":
		return line
	case thai && above:
		return "อยู่เหนือ" + line + " อยู่แล้ว"
	case thai:
		return "อยู่ต่ำกว่า" + line + " อยู่แล้ว"
	case above:
		return "already above " + line
	}
	return "already below " + line
}

// LevelFacts is the facts line of an alert that knows a value is over its line and not when it
// got there, for the alert jobs that no trigger evaluates: it says where the value stands and
// neither that it has just crossed nor that it was there already. what names an indicator, ""
// for the price.
func LevelFacts(thai bool, symbol, provider, what string, above bool, value, threshold float64) string {
	now, line := fmtFixed(value, 2), fmtExact(threshold)
	if !strings.HasPrefix(what, "RSI") { // the only one that is not in the pair's quote currency
		now, line = withBaht(symbol, fmtPrice(value)), withBaht(symbol, line)
	}
	side := say(thai, "below line ", "อยู่ต่ำกว่าเส้น ")
	if above {
		side = say(thai, "above line ", "อยู่เหนือเส้น ")
	}
	return factsLine(symbol, strings.TrimSpace(what+" "+now), side+line, providerName(provider))
}

// AlertNoteLabel stands before the note the owner set with an alert.
func AlertNoteLabel(thai bool) string { return crossNoteLabel(thai) }

// whenFact is when a value went over the line, or, if nobody saw it go over, a time at
// which it was over. Empty for now.
func whenFact(thai, above bool, how crossed) string {
	switch {
	case how.when == "":
		return ""
	case !how.already:
		return say(thai, "crossed ", "ข้ามเมื่อ ") + how.when
	case above:
		return say(thai, "was above it ", "อยู่เหนือเส้นเมื่อ ") + how.when
	}
	return say(thai, "was below it ", "อยู่ต่ำกว่าเส้นเมื่อ ") + how.when
}
