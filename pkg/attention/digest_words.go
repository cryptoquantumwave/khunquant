package attention

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// The daily digest in the agent's words: the suggestions that wait for an answer, as code
// shows them, then the words, then under the divider the same lines as in code's digest, one
// a subject, without heading and bullets. Words and lines are made of one look at the data.
//
// The agent is told what the lines say and nothing else of a decision. Of the news it is told
// only which assets there is news on and how many lines, in one fact made by code. What else
// is in the digest from outside, or in a model's words, it is told of as something it may not
// see (Trust), and a memory or reflection suggestion not at all. It has to name every account and source that
// cannot be read and every alert the owner set (Item.Say); the check holds it to that.

// digestWords is what a digest in the agent's words is made of, besides the words.
type digestWords struct {
	first, firstInSession string // the suggestions
	facts                 string
	items                 []Item // what the agent is told; none when code has to write the digest
	own                   string // the digest of the agent's own sentences alone (digest_own.go)
	// facts and own are without the quotes of the news, which is the form the session
	// keeps. These write them with the quotes of the n best-ranked of the quoted lines.
	quoted                     int
	factsQuoting, ownQuoting func(n int) string
}

// lead puts note before the facts in m, the digest as code wrote it. The session has its
// title, which the owner is not shown.
func (w digestWords) lead(m Message, note string) Message {
	body, n := fitQuotes(w.quoted, func(n int) string {
		return joinBlocks(w.first, LayWords(note, w.factsQuoting(n)))
	})
	m.Body = body
	m.SessionBody = joinBlocks(w.firstInSession, SessionNoteMark+strings.TrimSpace(note), m.Title, w.facts)
	if n > 0 {
		m.SessionRestricted, m.SessionBody = true, joinBlocks(m.SessionBody, SessionWithheld)
	}
	m.TitleInBody = true
	return m
}

// maxToldItems is what a turn lists of its candidates.
const maxToldItems = 20

// toldItems is what the agent is told of the lines, nil when it cannot be told all of it: an
// item it does not hear of is one it cannot name. The news lines are one item (tellNews),
// and one whose asset is no plain symbol is withheld.
func toldItems(lines []*digestLine) []Item {
	var out, tell []Item
	var assets []string
	news, at := 0, -1
	for _, l := range lines {
		if l.asset != "" {
			if at < 0 {
				at = len(tell)
				tell = append(tell, Item{})
			}
			if news++; !slices.Contains(assets, l.asset) {
				assets = append(assets, l.asset)
			}
			continue
		}
		for _, it := range l.tell {
			if l.news {
				it.Candidate.Trust = proactive.TrustUntrusted
				delete(it.Candidate.Evidence, "direction") // it is the article's too
			}
			tell = append(tell, it)
		}
	}
	if at >= 0 {
		tell[at] = tellNews(assets, news)
	}
	for _, it := range tell {
		withheld := it.Candidate.Trust == proactive.TrustUntrusted
		if it.untold || !withheld && utf8.RuneCountInString(it.Candidate.Facts) > proactive.MaxFactsRunes {
			return nil
		}
		it.Candidate.ID = "d" + strconv.Itoa(len(out)+1)
		if withheld {
			it.Say = nil // it cannot name what it is not told
		}
		out = append(out, it)
	}
	if len(out) > maxToldItems {
		return nil
	}
	sayOneAccount(out)
	return out
}

// reNewsAsset is an asset symbol as the news trigger accepts one.
var reNewsAsset = regexp.MustCompile(`^[A-Z0-9]{1,12}$`)

// tellNews is the news of a digest for the agent: the symbols and a count, which are the
// owner's own data (what they hold and watch). Nothing that a model read in an article is
// in it, not even which way the news points.
func tellNews(assets []string, n int) Item {
	it := told(wording.News, proactive.SeverityInfo, proactive.TrustSystem)
	it.Candidate.Evidence[evidenceUnseen] = true
	count := strconv.Itoa(n) + " items"
	if n == 1 {
		count = "1 item"
	}
	for k := len(assets); ; k-- {
		names := strings.Join(assets[:k], ", ")
		if k < len(assets) {
			names += " and " + strconv.Itoa(len(assets)-k) + " more"
		}
		it.Candidate.Facts = "News on " + names + " (" + count + "). What the articles say is shown to the owner " +
			"under your words and not to you: do not guess it."
		if k <= 1 || utf8.RuneCountInString(it.Candidate.Facts) <= proactive.MaxFactsRunes {
			return it
		}
	}
}

// shortLines is the lines as they stand under the agent's words, one for each subject, and
// one for each news item that has a quote, which follows it when it is among the quotes
// best-ranked.
func shortLines(lines []*digestLine, more int, thai bool, now time.Time, quotes int) string {
	var out []string
	for _, g := range byGroup(lines) {
		if g[0].group == groupData {
			for _, l := range g {
				out = append(out, l.text...)
			}
			continue
		}
		line := ""
		for _, l := range g {
			switch {
			case len(l.quote.lines) > 0: // shown or not, so that the lines stay as they are
				if line != "" {
					out = append(out, line)
					line = ""
				}
				out = append(append(out, l.sentence(l.text[0])), l.quoteUnder(quotes, "")...)
			case l.own != "": // the agent's sentence stands by itself
				out = append(out, l.chatLine(now, thai))
			case line == "":
				line = l.sentence(l.text[0])
			default:
				line += "; " + l.text[0]
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	if more > 0 {
		out = append(out, digestMore(more, thai))
	}
	return strings.Join(out, "\n")
}

// sentence is text with what it is about before it.
func (l *digestLine) sentence(text string) string {
	if l.whole {
		return text
	}
	return l.heading + " · " + text
}

// wholeLine reports whether the line of c is whole without the heading of its group: there is
// none to speak of, or it is the Facts, which open with what they are about in the owner's
// words ("Portfolio · -6.2%") and not with the Subject, which factLine took off.
func wholeLine(c proactive.Candidate, group string) bool {
	return group == groupData || group == groupGeneral ||
		strings.HasPrefix(group, groupGeneral) && oneLine(c.Facts, proactive.MaxFactsRunes) != "" &&
			!strings.HasPrefix(c.Facts, strings.TrimPrefix(group, groupGeneral)+" · ")
}

// told is an item for the agent. Nothing in a digest has just happened: it is read hours later.
func told(kind wording.Kind, sev proactive.Severity, trust proactive.Trust) Item {
	return Item{Candidate: proactive.Candidate{
		TriggerID: string(kind), Severity: sev, Trust: trust, Evidence: map[string]any{proactive.EvidenceAlready: true},
	}}
}

// mustSay has the words name subject, in one of forms.
func (it *Item) mustSay(subject string, forms ...string) {
	it.Candidate.Subject, it.Say = subject, [][]string{forms}
}

// tellOf is an ordinary item of the digest for the agent, without its line.
func tellOf(d Decision) Item {
	c := d.Candidate
	it := told(wording.OfCandidate(c), c.Severity, c.Trust)
	for _, k := range []string{"direction", "drawdown_pct"} {
		if v, ok := c.Evidence[k]; ok {
			it.Candidate.Evidence[k] = v
		}
	}
	if it.Candidate.TriggerID == string(wording.DCA) {
		// A plan's run was due. What it did is told by its receipt and not here.
		it.Candidate.Evidence[proactive.EvidenceOutcome] = proactive.OutcomeOpen
	}
	it.AgentWritten = ownWords(c) // so that the agent is not told its own note came from outside
	subject := oneLine(c.Subject, maxDigestSubject)
	base, _, _ := strings.Cut(subject, "/")
	switch {
	case strings.HasPrefix(c.DedupKey, kindPrefixTimeAt):
		it.mustSay("reminder", "reminder", "remind", "reminded", "เตือน")
	case c.OwnerRequested && base != "":
		it.mustSay(subject, base)
	}
	return it
}

// tellSource is the line of a data source for the agent.
func tellSource(name, text string, down, thai bool) Item {
	it := told(wording.Connection, proactive.SeverityInfo, proactive.TrustSystem)
	it.Candidate.Facts = text
	if down {
		it.Candidate.Severity = proactive.SeverityWarning
		forms := map[string][]string{
			"market": {"market", "ตลาด"}, portfolioSource: {"portfolio", "พอร์ต"}, "futures": {"futures", "ฟิวเจอร์ส"}, "news": {"news", "ข่าว"},
		}[name]
		if forms == nil {
			forms = []string{oneLine(name, maxDigestSubject)}
		}
		it.mustSay(sourceLabel(name, thai), forms...)
	}
	return it
}

// tellAccount is an account for the agent, after head ("Can't read: "). Its name is one the
// owner typed: one that is no plain name is left to the line under the words, and the agent
// has the exchange's.
func tellAccount(head string, a accountState) Item {
	it := told(wording.Connection, proactive.SeverityInfo, proactive.TrustSystem)
	label, venue := a.label, venueOf(a.label)
	if !plainName(label) {
		label = venue
	}
	it.untold = !plainName(label)
	it.Candidate.Facts = head + label + a.when
	if a.down {
		it.Candidate.Severity = proactive.SeverityWarning
		it.mustSay(label, venue, strings.TrimSuffix(label, " ("+venue+")"))
	}
	return it
}

// venueOf is the exchange in the label of an account, "main (Webull)", or all of the label.
func venueOf(label string) string {
	if i := strings.LastIndex(label, " ("); i >= 0 && strings.HasSuffix(label, ")") {
		return label[i+2 : len(label)-1]
	}
	return label
}

// sayOneAccount sees to it that the words tell the accounts they have to name apart: a form
// that two of them share, or a name that says nothing ("main"), names neither. An account
// left with no form of its own needs all of them.
func sayOneAccount(items []Item) {
	shared := map[string]int{}
	account := func(it Item) bool {
		return it.Candidate.TriggerID == string(wording.Connection) && len(it.Say) == 1 && len(it.Say[0]) == 2
	}
	for _, it := range items {
		if account(it) {
			for _, f := range slices.Compact(slices.Clone(it.Say[0])) {
				shared[strings.ToLower(f)]++
			}
		}
	}
	for i, it := range items {
		if !account(it) {
			continue
		}
		var own []string
		var all [][]string
		for _, f := range it.Say[0] {
			if low := strings.ToLower(f); shared[low] == 1 && low != "main" && low != "default" {
				own = append(own, f)
			}
			all = append(all, []string{f})
		}
		if own != nil {
			all = [][]string{own}
		}
		items[i].Say = all
	}
}

// maxNameWords is the most words a name has that is not a sentence.
const maxNameWords = 5

// plainName reports whether a name somebody typed may be given to a model, and may come back
// in its words.
func plainName(s string) bool {
	return s != "" && len(strings.Fields(s)) <= maxNameWords && CheckNote(s) == nil
}
