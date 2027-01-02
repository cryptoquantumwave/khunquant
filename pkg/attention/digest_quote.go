package attention

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The quotes of a digest's news.
//
// A news item is of Info severity and goes to the digest alone, so the digest is the only
// place the owner can read what happened: each news line is followed by its Quote. The
// Quote is text from outside. It is in no Item a model is told, and the session form of a
// digest that shows one says SessionWithheld instead.

const (
	// maxDigestBodyRunes is the length of a body a deliverer takes; it cuts the rest off
	// (see maxGroupRunes). A quote that would not fit whole under it is left out.
	maxDigestBodyRunes = 3500

	// maxDigestQuoteText are the lines of a quote before its links (how many sites, and
	// what they report), and maxDigestQuoteLinks the links shown.
	maxDigestQuoteText  = 2
	maxDigestQuoteLinks = 2
)

// reSourceLine is a quoted line that names one source: its domain, and its link if any.
var reSourceLine = regexp.MustCompile(`^> [a-z0-9][a-z0-9.-]{2,98}[a-z0-9]( https?://\S+)?$`)

// newsQuote is the quote of one news item as a line of the digest may show it.
type newsQuote struct {
	lines   []string
	sources int
	at      time.Time
}

func digestQuote(c proactive.Candidate, at time.Time) newsQuote {
	q := newsQuote{at: at}
	text := 0
	for _, l := range quoteLines(c, proactive.MaxQuoteLines) {
		if reSourceLine.MatchString(l) {
			if q.sources++; q.sources > maxDigestQuoteLinks {
				continue
			}
		} else if text++; text > maxDigestQuoteText {
			continue
		}
		q.lines = append(q.lines, l)
	}
	return q
}

// better reports whether q is shown rather than other, of two items that made one line:
// the one with more sources, else the newer.
func (q newsQuote) better(other newsQuote) bool {
	switch {
	case len(q.lines) == 0 || len(other.lines) == 0:
		return len(q.lines) > 0
	case q.sources != other.sources:
		return q.sources > other.sources
	}
	return q.at.After(other.at)
}

// rankQuotes numbers the quotes of lines, which are in rank order, and returns how many
// there are.
func rankQuotes(lines []*digestLine) int {
	n := 0
	for _, l := range lines {
		if len(l.quote.lines) > 0 {
			l.quoteRank = n
			n++
		}
	}
	return n
}

// quoteUnder is the quote of l, each line after indent, in a message that shows the quotes
// of its n best-ranked lines that have one; nil otherwise.
func (l *digestLine) quoteUnder(n int, indent string) []string {
	if len(l.quote.lines) == 0 || l.quoteRank >= n {
		return nil
	}
	out := slices.Clone(l.quote.lines)
	for i := range out {
		out[i] = indent + out[i]
	}
	return out
}

// fitQuotes writes a message with as many of its total quotes as there is room for, a whole
// quote at a time and the lowest-ranked left out first. write(n) is the message with n of
// them. It returns the message and that n.
func fitQuotes(total int, write func(n int) string) (string, int) {
	for n := total; ; n-- {
		if s := write(n); n <= 0 || utf8.RuneCountInString(strings.TrimSpace(s)) <= maxDigestBodyRunes {
			return s, max(n, 0)
		}
	}
}
