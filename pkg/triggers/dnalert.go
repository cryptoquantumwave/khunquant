package triggers

import (
	"strconv"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral/planhealth"
)

// DNHealthAlert is what the health check that runs as a scheduled task says of a plan, in the
// words of the dn_health trigger: every breach code in force as a plain sentence with its
// figure (a code nobody gave words to stays a code), what is suggested, and the plan's health.
// name is what a person called the plan and is in the text only.
//
// facts is the same for a model that words the alert: a line for each finding, without the
// name. It is empty when a line would be too long.
func DNHealthAlert(thai bool, planID int64, name, symbol string, h planhealth.Health) (text, facts string) {
	plan := strconv.FormatInt(planID, 10)
	who := say(thai, "Your delta-neutral plan "+plan, "แผน delta-neutral "+plan+" ของคุณ")
	if name = strings.Join(strings.Fields(name), " "); name != "" {
		who += " (" + name + ")"
	}
	findings := make([]string, len(h.BreachCodes))
	lines := make([]string, len(h.BreachCodes))
	for i, code := range h.BreachCodes {
		findings[i] = dnFindingWithFigure(thai, code, h)
		if lines[i] = factsLine(say(thai, "delta-neutral plan ", "แผน delta-neutral ")+plan, symbol, findings[i]); lines[i] == "" {
			lines = nil
			break
		}
	}
	var b strings.Builder
	if len(findings) == 1 {
		b.WriteString(who + say(thai, ": "+findings[0]+".", " "+findings[0]+"ครับ"))
	} else {
		n := strconv.Itoa(len(findings))
		b.WriteString(who + say(thai, " has "+n+" things to look at:", " มี "+n+" เรื่องที่ควรดูครับ"))
		for _, f := range findings {
			b.WriteString("\n• " + f)
		}
	}
	lead := planhealth.Lead(h.BreachCodes)
	b.WriteString(say(thai, "\nMy suggestion: ", "\nสิ่งที่แนะนำ: ") + dnAction(thai, lead))
	if lead != planhealth.CodeDataUnavailable { // its figures are not known
		b.WriteString("\n" + dnHealthLine(thai, h))
	}
	return b.String(), strings.Join(lines, "\n")
}
