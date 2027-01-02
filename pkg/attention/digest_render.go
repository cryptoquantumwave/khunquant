package attention

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The ordinary items of a digest, as words.
//
// A digest line is made by code from a candidate's kind, never from its Subject key
// ("source:market" is a key, not a heading) and never from outside text. The kinds it
// knows are told apart by the prefix of the dedup key, which every trigger builds as
// "<kind>:…" (pkg/triggers/keys.go; digest_render_test.go pins these strings to it, since
// attention may not import the triggers). Anything else keeps its cleaned Subject as the
// heading, and its Facts, or for want of them its cleaned Title, as the line.
//
// A digest is read hours after what it tells, so a line opens with the time the thing
// happened (see stamp) and its words claim no present: Facts has no tense, and the sentence
// of an alert queued without Facts is put in the past (pastTitle).
//
// Lines are made before the cut to maxDigestItems: the items about data sources merge into
// one line for each source and one for the accounts (digest_sources.go), and lines that came
// out equal but for their time collapse into one with a count. Merging after the cut would
// let a source's "back" fall below it and leave a line that says the source is still paused.
//
// A news item's Quote follows its line (digest_quote.go). The Quote of any other item is
// not rendered here.

const (
	kindPrefixStale = "data_stale:"
	// The notices about single accounts; see pkg/triggers/keys.go.
	kindPrefixAccountsOut  = "data_stale:accounts:out"
	kindPrefixAccountsBack = "data_stale:accounts:back"
	kindPrefixExternal     = "external:"
	kindPrefixNews         = "news_relevant:"
	kindPrefixPrice        = "price_cross:"
	kindPrefixIndicator    = "indicator_cross:"
	kindPrefixTimeAt       = "time_at:"
	kindPrefixRebase       = "drawdown:rebase:"

	maxMergedOutages = 3

	// Groups of lines that say themselves what they are about.
	groupData    = "\x00stale"
	groupGeneral = "s:"
)

// digestTitle is the title of a digest that lists n things: its lines, and those it only
// counts ("and N more").
func digestTitle(n int, thai bool) string {
	if thai {
		return "สรุปประจำวัน — " + strconv.Itoa(n) + " รายการ"
	}
	noun := "items"
	if n == 1 {
		noun = "item"
	}
	return "Daily digest — " + strconv.Itoa(n) + " " + noun
}

func digestMore(n int, thai bool) string {
	if thai {
		return "และอีก " + strconv.Itoa(n) + " รายการ"
	}
	return "and " + strconv.Itoa(n) + " more"
}

// digestLine is one line of the body before it is grouped under its heading. A line about
// data sources can be more than one sentence, each on its own.
type digestLine struct {
	group, heading string
	text           []string
	decisions      int
	first, last    time.Time // when its items happened; zero for a line that says so itself
	// whole: the text says itself what it is about, so that it needs no heading.
	whole bool
	// tell is the line for the agent that writes the digest: one item a thing (see digest_words.go).
	tell []Item
	// own is the agent's sentence when every item of the line is one (see ownWords), and notes
	// what code says of the item besides.
	own, prose, notes string
	// news marks the line of a news item, and asset is its asset when that is a plain
	// symbol: all that the agent is told of it (see toldItems).
	news  bool
	asset string
	// quote is what a news line shows under it, and quoteRank its place among the quotes.
	quote     newsQuote
	quoteRank int
}

// digestLines are the lines of the ordinary items, the first maxDigestItems of them, and how
// many decisions those leave out.
func digestLines(items []Decision, know *knownData, thai bool, now time.Time) (shown []*digestLine, more int) {
	ranked := append([]Decision(nil), items...)
	sort.SliceStable(ranked, func(i, j int) bool { return ranksBefore(ranked[i], ranked[j]) })

	var lines []*digestLine
	byText := map[string]*digestLine{}
	data := &dataSection{k: know, thai: thai, now: now, bySource: map[string]*sourceLine{}, mention: map[string]bool{}}
	for _, d := range ranked {
		if l, ok := data.add(d); ok {
			if l != nil {
				lines = append(lines, l)
			}
			continue
		}
		group, heading, text := ordinaryLine(d, thai)
		at := itemTime(d)
		if saysItsTime(d.Candidate) {
			at = time.Time{}
		}
		own, prose := "", ""
		key := group + "\x00" + text
		if ownWords(d.Candidate) {
			own, prose = ownLine(d.Candidate), ownProse(d.Candidate)
			if more := strings.TrimPrefix(own, itemTitle(d.Candidate)) + prose; more != "" {
				key += "\x00" + more // the same opening, and not the same message
			}
		}
		var quote newsQuote
		if strings.HasPrefix(d.Candidate.DedupKey, kindPrefixNews) {
			quote = digestQuote(d.Candidate, itemTime(d))
		}
		if l := byText[key]; l != nil {
			if quote.better(l.quote) {
				l.quote = quote
			}
			if own == "" {
				l.own, l.tell[0].AgentWritten = "", false
			}
			l.decisions++
			l.tell[0].Candidate.Trust = min(l.tell[0].Candidate.Trust, d.Candidate.Trust)
			if at.Before(l.first) {
				l.first = at
			}
			if at.After(l.last) {
				l.last = at
			}
			continue
		}
		l := &digestLine{group: group, heading: heading, text: []string{text}, decisions: 1, first: at, last: at,
			whole: wholeLine(d.Candidate, group), tell: []Item{tellOf(d)}, quote: quote,
			own: own, prose: prose, notes: delayedNote(d, thai) + heldNote(d.Reason, thai)}
		if strings.HasPrefix(d.Candidate.DedupKey, kindPrefixNews) {
			l.news = true
			if reNewsAsset.MatchString(d.Candidate.Subject) {
				l.asset = d.Candidate.Subject
			}
		}
		byText[key] = l
		lines = append(lines, l)
	}
	data.finish()
	for _, l := range byText {
		if !l.last.IsZero() {
			when := stamp(l.first, now, thai)
			if last := stamp(l.last, now, thai); last != when {
				when += "–" + last
			}
			l.text[0] = when + " · " + l.text[0]
		}
		if l.decisions > 1 {
			l.text[0] += " (×" + strconv.Itoa(l.decisions) + ")"
		}
	}

	for _, l := range byText {
		l.tell[0].Candidate.Facts = l.sentence(l.text[0])
	}

	shown, more = lines[:min(len(lines), maxDigestItems)], len(items)
	for _, l := range shown {
		more -= l.decisions
	}
	return shown, more
}

// byGroup is the lines under each heading, the headings in the order their best line ranks.
func byGroup(lines []*digestLine) [][]*digestLine {
	var out [][]*digestLine
	at := map[string]int{}
	for _, l := range lines {
		i, seen := at[l.group]
		if !seen {
			i = len(out)
			at[l.group], out = i, append(out, nil)
		}
		out[i] = append(out[i], l)
	}
	return out
}

// bulletLines is the lines as code writes the digest, under their headings, with the quotes
// of the quotes best-ranked lines that have one.
func bulletLines(lines []*digestLine, more int, thai bool, quotes int) string {
	var out []string
	for _, g := range byGroup(lines) {
		out = append(out, g[0].heading)
		for _, l := range g {
			for _, text := range l.text {
				out = append(out, "• "+text)
			}
			out = append(out, l.quoteUnder(quotes, "  ")...)
		}
	}
	if more > 0 {
		out = append(out, "", digestMore(more, thai))
	}
	return strings.Join(out, "\n")
}

// ordinaryLine is the group, heading and text of an item that is not merged, without the
// time it happened.
func ordinaryLine(d Decision, thai bool) (group, heading, text string) {
	c := d.Candidate
	notes := delayedNote(d, thai) + heldNote(d.Reason, thai)
	switch {
	case strings.HasPrefix(c.DedupKey, kindPrefixStale): // one that names no source or account
		return groupData, staleHeading(thai), titleLine(c) + notes
	case strings.HasPrefix(c.DedupKey, kindPrefixExternal):
		// The name is the candidate's Subject (the validated name of the request). An item
		// queued by an older build has the name as its Title and no Subject.
		name := oneLine(c.Subject, maxDigestSubject)
		if name == "" {
			name = externalNameOf(c.Title)
		}
		if name == "" {
			name = oneLine(strings.TrimPrefix(c.DedupKey, kindPrefixExternal), maxDigestSubject)
		}
		heading = "External alert: " + name
		text = "Alert received"
		if thai {
			heading = "การแจ้งเตือนจากภายนอก: " + name
			text = "ได้รับการแจ้งเตือน"
		}
		return "external:" + name, heading, text + notes
	case strings.HasPrefix(c.DedupKey, kindPrefixNews):
		heading = "News"
		if thai {
			heading = "ข่าว"
		}
		text = titleLine(c)
		for _, prefix := range []string{"News on ", "ข่าวเกี่ยวกับ ", "News: "} { // the trigger's sentence; "News: " is an older build's
			if rest, ok := strings.CutPrefix(text, prefix); ok {
				text = rest
				break
			}
		}
		return "\x00news", heading, text + notes
	}
	subject := oneLine(c.Subject, maxDigestSubject)
	if subject == "" {
		heading = digestNoSubject
		if thai {
			heading = "ทั่วไป"
		}
		return groupGeneral, heading, factLine(c, heading) + notes
	}
	return groupGeneral + subject, subject, factLine(c, subject) + notes
}

// externalNameOf reads the name out of the title of an external alert: the sentence the
// trigger writes about it, or a bare name.
func externalNameOf(title string) string {
	title = oneLine(title, maxDigestSubject)
	for _, suffix := range []string{" sent you an alert.", " ส่งการแจ้งเตือนมาครับ"} {
		title = strings.TrimSuffix(title, suffix)
	}
	return title
}

func titleLine(c proactive.Candidate) string {
	line := oneLine(c.Title, maxDigestLineRune)
	if line == "" {
		line = oneLine(c.DedupKey, maxDigestLineRune)
	}
	if line == "" {
		line = "(no title)"
	}
	return line
}

// factLine is what happened, in words that are true later: the Facts without the subject
// they open with (the heading says it), else the Title.
func factLine(c proactive.Candidate, subject string) string {
	line := oneLine(c.Facts, proactive.MaxFactsRunes)
	if line == "" {
		line = pastTitle(c)
	}
	if strings.HasPrefix(c.DedupKey, kindPrefixRebase) {
		// The day of the notice, which is not the day it is read.
		line = strings.NewReplacer("are unreliable today", "were unreliable that day",
			"can't judge", "couldn't judge", " today", " that day", "วันนี้", "วันนั้น").Replace(line)
	}
	return strings.TrimPrefix(line, subject+" · ")
}

// The sentence of an alert that crossed its line (triggers.crossTitle), which speaks of the
// moment it was written.
var (
	reJustCrossed = regexp.MustCompile(`\bjust (crossed above|fell below) `)
	reIsAlready   = regexp.MustCompile(`\bis already (above|below) `)
	reNowAt       = regexp.MustCompile(` — it's at (\S+) now\.$`)
	reThaiNowAt   = regexp.MustCompile(`(?:ครับ)? ตอนนี้อยู่ที่ (\S+)(?: ครับ)?$`)
)

// pastTitle is the Title in the past tense, for the alerts whose sentence code wrote. Any
// other is as it is.
func pastTitle(c proactive.Candidate) string {
	if !strings.HasPrefix(c.DedupKey, kindPrefixPrice) && !strings.HasPrefix(c.DedupKey, kindPrefixIndicator) {
		return titleLine(c)
	}
	line := oneLine(c.Title, math.MaxInt) // cut only once the end of the sentence is put right
	line = reJustCrossed.ReplaceAllString(line, "$1 ")
	line = reIsAlready.ReplaceAllString(line, "was already $1 ")
	line = reNowAt.ReplaceAllString(line, " — it was at $1.")
	c.Title = reThaiNowAt.ReplaceAllString(line, " ตอนนั้นอยู่ที่ $1 ครับ")
	return titleLine(c)
}

// itemTime is when the thing an item tells of happened, in the owner's zone, which
// PendingDigest put At in.
func itemTime(d Decision) time.Time {
	at := d.Candidate.At
	if at.IsZero() {
		at = d.At
	}
	if !d.At.IsZero() {
		at = at.In(d.At.Location())
	}
	return at
}

// saysItsTime reports whether the item's own words carry the moment it is about: a
// reminder's, and that of a crossing seen late, which is not the time of the item.
func saysItsTime(c proactive.Candidate) bool {
	_, late := c.Evidence["crossed_at"]
	return late || strings.HasPrefix(c.DedupKey, kindPrefixTimeAt)
}

// delayedNote marks an item that missed its own message (see DeferToDigest).
func delayedNote(d Decision, thai bool) string {
	switch {
	case d.Reason != ReasonDeferred:
		return ""
	case thai:
		return " (ส่งช้า: ส่งไม่ทันเวลา)"
	}
	return " (delayed: could not be delivered on time)"
}

// heldNote says, in words built by code, why an item the owner would have been messaged
// about is in the digest, when learning or an alert's own limit is the reason. It is "" for
// every other reason.
func heldNote(reason string, thai bool) string {
	switch reason {
	case ReasonLowAcceptance:
		if thai {
			return " (เก็บไว้ในสรุปประจำวัน: ช่วงหลังคุณเห็นว่ามีประโยชน์น้อย)"
		}
		return " (held for the digest: you found these less useful recently)"
	case ReasonOwnerAlertLimit:
		if thai {
			return " (ดังต่อหลังจากส่งข้อความครบ " + strconv.Itoa(ownerAlertsPerDay) + " ครั้งในวันเดียว)"
		}
		return " (it kept going off after " + strconv.Itoa(ownerAlertsPerDay) + " messages in one day)"
	case ReasonHoldout:
		if thai {
			return " (เก็บไว้ในสรุปประจำวัน: การตรวจสอบตามปกติว่าเรื่องใดควรส่งข้อความ)"
		}
		return " (held for the digest: a routine check on what is worth a message)"
	}
	return ""
}

var thaiMonths = [...]string{
	"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค.",
}

// dateStamp is t with its date: "23 Dec 04:59", "23 ธ.ค. 04:59".
func dateStamp(t time.Time, thai bool) string {
	if thai {
		return strconv.Itoa(t.Day()) + " " + thaiMonths[t.Month()-1] + " " + t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}

const (
	eveningHour = 18
	noonHour    = 12
)

// stamp is a time as a digest made at now shows it: the hour alone on the digest's own day,
// and in a morning digest for the evening before; any other with its date, since the hour
// alone would be read as today's. With a zero now it is always the hour.
func stamp(t, now time.Time, thai bool) string {
	if now.IsZero() {
		return t.Format("15:04")
	}
	now = now.In(t.Location())
	day := t.Format(time.DateOnly)
	if day == now.Format(time.DateOnly) ||
		now.Hour() < noonHour && t.Hour() >= eveningHour && day == now.AddDate(0, 0, -1).Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return dateStamp(t, thai)
}
