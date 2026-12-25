package attention

import (
	"slices"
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
// heading and its cleaned Title as the line.
//
// Lines are made before the cut to maxDigestItems: the outage and recovery items of one
// data source merge into one line (with local times and the final state), and lines that
// came out equal collapse into one with a count. Merging after the cut would let a
// source's "back" fall below it and leave a line that says the source is still paused.
//
// An item's Quote is not rendered here. The digest has no session form for it (a
// message with a Quote must carry one, see renderGroup), and the owner already got the
// quote of anything that was delivered on its own.

const (
	kindPrefixStale = "data_stale:"
	// The notices about single accounts; see pkg/triggers/keys.go.
	kindPrefixAccountsOut  = "data_stale:accounts:out"
	kindPrefixAccountsBack = "data_stale:accounts:back"
	kindPrefixExternal     = "external:"
	kindPrefixNews         = "news_relevant:"

	maxMergedOutages = 3
)

// digestTitle is the title of a digest of n decisions.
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

// digestLine is one line of the body before it is grouped under its heading.
type digestLine struct {
	group, heading string
	text           string
	decisions      int
	stale          *staleAcc // set for a data source's merged line
}

// staleAcc gathers the outage and recovery items of one data source.
type staleAcc struct {
	name   string
	events []staleEvent
}

type staleEvent struct {
	at         time.Time
	bad        bool
	unreadable bool
	// back and still are the sentences a recovery carries about single accounts:
	// those that returned with the source, and those it still cannot read.
	back, still string
}

func renderOthers(items []Decision, thai bool, now time.Time) string {
	n := len(items)
	if n == 0 {
		return ""
	}
	ranked := append([]Decision(nil), items...)
	sort.SliceStable(ranked, func(i, j int) bool { return ranksBefore(ranked[i], ranked[j]) })

	var lines []*digestLine
	byText := map[string]*digestLine{}
	bySource := map[string]*digestLine{}
	for _, d := range ranked {
		if name, ev, ok := staleItem(d); ok {
			l := bySource[name]
			if l == nil {
				l = &digestLine{group: "\x00stale", heading: staleHeading(thai), stale: &staleAcc{name: name}}
				bySource[name] = l
				lines = append(lines, l)
			}
			l.stale.events = append(l.stale.events, ev)
			l.decisions++
			continue
		}
		group, heading, text := ordinaryLine(d, thai, now)
		key := group + "\x00" + text
		if l := byText[key]; l != nil {
			l.decisions++
			continue
		}
		l := &digestLine{group: group, heading: heading, text: text, decisions: 1}
		byText[key] = l
		lines = append(lines, l)
	}
	for _, l := range lines {
		if l.stale != nil {
			l.text = staleText(l.stale, thai, now)
		} else if l.decisions > 1 {
			l.text += " (×" + strconv.Itoa(l.decisions) + ")"
		}
	}

	shownLines := lines[:min(len(lines), maxDigestItems)]
	shown := 0
	var order []string
	byGroup := map[string][]string{}
	headings := map[string]string{}
	for _, l := range shownLines {
		shown += l.decisions
		if _, seen := byGroup[l.group]; !seen {
			order = append(order, l.group)
			headings[l.group] = l.heading
		}
		byGroup[l.group] = append(byGroup[l.group], "• "+l.text)
		if l.stale != nil {
			// Part of the source's line, not items of their own.
			for _, extra := range staleExtras(l.stale) {
				byGroup[l.group] = append(byGroup[l.group], "• "+extra)
			}
		}
	}

	var b strings.Builder
	for _, g := range order {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(headings[g])
		for _, line := range byGroup[g] {
			b.WriteString("\n" + line)
		}
	}
	if shown < n {
		b.WriteString("\n\n" + digestMore(n-shown, thai))
	}
	return b.String()
}

// ordinaryLine is the group, heading and text of an item that is not merged.
func ordinaryLine(d Decision, thai bool, now time.Time) (group, heading, text string) {
	c := d.Candidate
	switch {
	// Single accounts that cannot be read, or can again. They go under the data
	// sources, but are not merged into a source's outage.
	case strings.HasPrefix(c.DedupKey, kindPrefixAccountsOut):
		at := c.At
		if at.IsZero() {
			at = d.At
		}
		since := ", since "
		if thai {
			since = " ตั้งแต่ "
		}
		text = strings.TrimSuffix(titleLine(c), ".") + since + dayStamp(at.In(d.At.Location()), now, thai)
		return "\x00stale", staleHeading(thai), text + heldNote(d.Reason, thai)
	case strings.HasPrefix(c.DedupKey, kindPrefixAccountsBack):
		return "\x00stale", staleHeading(thai), titleLine(c) + heldNote(d.Reason, thai)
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
		return "external:" + name, heading, text + delayedNote(d, now, thai) + heldNote(d.Reason, thai)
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
		return "\x00news", heading, text + delayedNote(d, now, thai) + heldNote(d.Reason, thai)
	}
	subject := oneLine(c.Subject, maxDigestSubject)
	if subject == "" {
		subject = digestNoSubject
		if thai {
			subject = "ทั่วไป"
		}
	}
	return "s:" + subject, subject, titleLine(c) + delayedNote(d, now, thai) + heldNote(d.Reason, thai)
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

// delayedNote marks an item that missed its own message (see DeferToDigest). At is when
// it was raised, in the zone PendingDigest put it in, with its date once that is more than a
// day ago.
func delayedNote(d Decision, now time.Time, thai bool) string {
	if d.Reason != ReasonDeferred || d.At.IsZero() {
		return ""
	}
	at := d.At.Format("15:04")
	if now.Sub(d.At) > 24*time.Hour {
		at = dateStamp(d.At, thai)
	}
	if thai {
		return " (ส่งช้า: เกิดเมื่อ " + at + " ส่งไม่ทันเวลา)"
	}
	return " (delayed: raised at " + at + ", could not be delivered on time)"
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

// ---- data sources ----------------------------------------------------------

// staleItem reads a data source's outage or recovery item from its dedup key
// (data_stale:<source>:stale<n> or :ok<n>). The reason (quiet or unreadable) is in the
// evidence the trigger built; a candidate without it is called quiet.
func staleItem(d Decision) (name string, ev staleEvent, ok bool) {
	key := d.Candidate.DedupKey
	if !strings.HasPrefix(key, kindPrefixStale) {
		return "", staleEvent{}, false
	}
	rest := strings.TrimPrefix(key, kindPrefixStale)
	i := strings.LastIndex(rest, ":")
	if i <= 0 {
		return "", staleEvent{}, false
	}
	name, tail := rest[:i], rest[i+1:]
	switch {
	case isCounted(tail, "stale"):
		ev.bad = true
	case isCounted(tail, "ok"):
	default:
		return "", staleEvent{}, false
	}
	reason, _ := d.Candidate.Evidence["reason"].(string)
	ev.unreadable = ev.bad && reason == "unreadable"
	if !ev.bad {
		back, _ := d.Candidate.Evidence["back_line"].(string)
		still, _ := d.Candidate.Evidence["still_line"].(string)
		ev.back, ev.still = oneLine(back, maxDigestLineRune), oneLine(still, maxDigestLineRune)
	}
	ev.at = d.Candidate.At
	if ev.at.IsZero() {
		ev.at = d.At
	}
	if !d.At.IsZero() {
		ev.at = ev.at.In(d.At.Location())
	}
	return name, ev, true
}

// isCounted reports whether s is word followed by digits only.
func isCounted(s, word string) bool {
	rest, ok := strings.CutPrefix(s, word)
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func staleHeading(thai bool) string {
	if thai {
		return "แหล่งข้อมูล"
	}
	return "Data sources"
}

// sourceLabel names a data source the gateway wires; any other name (a clean token, built
// by the trigger from the source's own name) is shown as "Data source <name>".
func sourceLabel(name string, thai bool) string {
	switch name {
	case "market":
		if thai {
			return "ข้อมูลตลาด"
		}
		return "Market data"
	case "portfolio":
		if thai {
			return "ข้อมูลพอร์ต"
		}
		return "Portfolio data"
	case "futures":
		if thai {
			return "ข้อมูลฟิวเจอร์ส"
		}
		return "Futures data"
	case "news":
		if thai {
			return "ข่าว"
		}
		return "News"
	}
	name = oneLine(name, maxDigestSubject)
	if thai {
		return "แหล่งข้อมูล " + name
	}
	return "Data source " + name
}

// staleExtras is what a source's recoveries say about single accounts: every one
// that returned, and what is still unreadable if the source's last news is a
// recovery.
func staleExtras(a *staleAcc) []string {
	ev := append([]staleEvent(nil), a.events...)
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].at.Before(ev[j].at) })
	var out []string
	for _, e := range ev {
		if e.back != "" && !slices.Contains(out, e.back) {
			out = append(out, e.back)
		}
	}
	if n := len(ev); n > 0 && ev[n-1].still != "" {
		out = append(out, ev[n-1].still)
	}
	return out
}

// staleSegment is one stretch of a source's history in the digest.
type staleSegment struct {
	from, to   time.Time // to is zero while the source is still down
	unreadable bool
	backOnly   bool // only the recovery was queued: from is when it came back
}

// staleText is the one line of a data source: its outages as stretches with local times
// and the state it ended in. The events are in rank order; they are put in time order here.
func staleText(a *staleAcc, thai bool, now time.Time) string {
	ev := append([]staleEvent(nil), a.events...)
	sort.SliceStable(ev, func(i, j int) bool { return ev[i].at.Before(ev[j].at) })

	var segs []staleSegment
	open := false
	for _, e := range ev {
		switch {
		case e.bad && !open:
			segs = append(segs, staleSegment{from: e.at, unreadable: e.unreadable})
			open = true
		case e.bad:
			// A second report inside the same outage: the stretch started earlier; it is
			// unreadable if any report said so.
			segs[len(segs)-1].unreadable = segs[len(segs)-1].unreadable || e.unreadable
		case open:
			segs[len(segs)-1].to = e.at
			open = false
		case len(segs) == 0:
			segs = append(segs, staleSegment{from: e.at, backOnly: true})
		}
		// Any other recovery follows a recovery: the same one, said twice.
	}
	more := 0
	if len(segs) > maxMergedOutages {
		more = len(segs) - maxMergedOutages
		segs = segs[len(segs)-maxMergedOutages:]
	}
	parts := make([]string, 0, len(segs))
	for _, s := range segs {
		parts = append(parts, segmentText(s, thai, now))
	}
	out := sourceLabel(a.name, thai) + ": " + strings.Join(parts, "; ")
	if more > 0 {
		if thai {
			out += " (และก่อนหน้านี้อีก " + strconv.Itoa(more) + " ครั้ง)"
		} else {
			out += " (and " + strconv.Itoa(more) + " earlier)"
		}
	}
	return out
}

// dayStamp is the hour of t, with its date before it when that is not the date of
// now (or when now is zero, never).
func dayStamp(t, now time.Time, thai bool) string {
	if now.IsZero() || t.Format("2006-01-02") == now.In(t.Location()).Format("2006-01-02") {
		return t.Format("15:04")
	}
	return dateStamp(t, thai)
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

func segmentText(s staleSegment, thai bool, now time.Time) string {
	const dash = "–"
	clock := func(t time.Time) string { return t.Format("15:04") }
	switch {
	case s.backOnly && thai:
		return "กลับมาปกติตอน " + dayStamp(s.from, now, thai)
	case s.backOnly:
		return "back to normal at " + dayStamp(s.from, now, thai)
	}
	state := "paused"
	if thai {
		state = "ไม่มีข้อมูลเข้า"
	}
	if s.unreadable {
		state = "unreadable"
		if thai {
			state = "อ่านไม่ได้"
		}
	}
	from := dayStamp(s.from, now, thai)
	if !s.to.IsZero() && s.to.Format("2006-01-02") != s.from.Format("2006-01-02") {
		from = dateStamp(s.from, thai)
	}
	switch {
	case s.to.IsZero() && thai:
		return state + "ตั้งแต่ " + from
	case s.to.IsZero():
		return state + " since " + from
	case thai:
		return state + " " + from + dash + clock(s.to) + " แล้วกลับมาปกติ"
	}
	return state + " " + from + dash + clock(s.to) + ", back to normal"
}
