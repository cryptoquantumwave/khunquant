package attention

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// maxGroupRunes bounds the text of a grouped message. A deliverer accepts a body of 3500
// characters, and the model's note (MaxNoteRunes), the divider and, in the session copy,
// SessionNoteMark and SessionWithheld go in the same body.
const maxGroupRunes = 2700

// groupLine is one line under an item's headline. A quoted one is not in the session copy.
type groupLine struct {
	text  string
	quote bool
}

// groupItem is an item of a grouped message in its two sizes.
type groupItem struct {
	headline string // all that is left of the item when the message is too long
	line     string // the headline's whole line
	lines    []groupLine
}

func newGroupItem(it Item) groupItem {
	title, rest := itemTitle(it.Candidate), titleRest(it)
	g := groupItem{headline: headline(title, rest), line: title + rest}
	for _, l := range detailLines(it.Candidate.Detail, proactive.MaxDetailLines) {
		g.lines = append(g.lines, groupLine{text: l})
	}
	for _, l := range quoteLines(it.Candidate, proactive.MaxQuoteLines) {
		g.lines = append(g.lines, groupLine{text: l, quote: true})
	}
	for _, raw := range strings.Split(it.Prose, "\n") {
		if l := oneLine(raw, math.MaxInt); l != "" {
			g.lines = append(g.lines, groupLine{text: l})
		}
	}
	return g
}

// write appends the item to b, whole or as its headline, with or without the quoted lines.
func (g groupItem) write(b *strings.Builder, whole, quotes bool) {
	if !whole {
		b.WriteString("• " + g.headline)
		return
	}
	b.WriteString("• " + g.line)
	for _, l := range g.lines {
		if quotes || !l.quote {
			b.WriteString("\n  " + l.text)
		}
	}
}

// groupBody renders ranked items one under the other: each headline, then every line of its
// Detail, its Quote (as "> " lines) and its prose, indented. When that is more than
// maxGroupRunes the items fall back to their headline, the lowest-ranked first, and when the
// headlines alone are too many a last line says how many are not listed. session is the same
// text without the quoted lines.
func groupBody(items []Item, thai bool) (body, session string) {
	gs := make([]groupItem, len(items))
	for i, it := range items {
		gs[i] = newGroupItem(it)
	}
	whole, shown := len(gs), len(gs)
	render := func(quotes bool) string {
		var b strings.Builder
		for i, g := range gs[:shown] {
			if i > 0 {
				b.WriteByte('\n')
			}
			g.write(&b, i < whole, quotes)
		}
		if n := len(gs) - shown; n > 0 {
			b.WriteString("\n" + notListed(n, thai))
		}
		return b.String()
	}
	body = render(true)
	for utf8.RuneCountInString(body) > maxGroupRunes {
		switch {
		case whole > 0:
			whole--
		case shown > 1:
			shown--
		default:
			return body, render(false)
		}
		body = render(true)
	}
	return body, render(false)
}

// notListed says how many items a grouped message had no room for.
func notListed(n int, thai bool) string {
	if thai {
		return "และอีก " + strconv.Itoa(n) + " เรื่องที่ไม่ได้แสดงไว้ตรงนี้ครับ"
	}
	return "and " + strconv.Itoa(n) + " more not listed here"
}
