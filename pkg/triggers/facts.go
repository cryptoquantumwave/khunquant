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

// lineText names the level an alert was set at.
func lineText(thai bool, threshold string) string { return say(thai, "line ", "เส้น ") + threshold }
