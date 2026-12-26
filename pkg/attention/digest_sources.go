package attention

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The data-source section of a digest: one line per source, and one state per account.
//
// The queued items do not say what is so when the digest is written. An account that fails
// again within a day of its last notice makes no candidate, and an outage that was sent as a
// message is not in the queue although its recovery is. So the items choose what the section
// is about, and what it says comes from everything known: the notices decided lately, sent
// or not, and over them the live state (Outbox.SetDataView). What the live state cannot say
// is written as last known, with its time.

const (
	// maxDataNotices bounds the notices about data sources read for one digest.
	maxDataNotices = 500
	// maxDigestAccounts bounds the accounts named on one line.
	maxDigestAccounts = 6

	portfolioSource = "portfolio" // the source whose accounts are named
)

// liveData is what the view says now; nothing is known without one.
func liveData(view *atomic.Pointer[func() proactive.DataView]) proactive.DataView {
	if f := view.Load(); f != nil {
		return (*f)()
	}
	return proactive.DataView{}
}

// SetDataView gives the governor the live state of the data sources and the accounts, by
// which PendingDigest tells whether items that have ended are about something that is down
// again. Outbox.SetDataView passes on what it is given.
func (g *Governor) SetDataView(f func() proactive.DataView) { g.dataView.Store(&f) }

// dataNotices reads the last decisions about data sources, oldest first, whatever became of
// them.
func dataNotices(ctx context.Context, tx *sql.Tx, loc *time.Location) ([]Decision, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id, at_ms, candidate_json FROM attention_decisions
		  WHERE substr(dedup_key, 1, ?) = ? ORDER BY at_ms DESC, id DESC LIMIT ?`,
		len(kindPrefixStale), kindPrefixStale, maxDataNotices)
	if err != nil {
		return nil, fmt.Errorf("attention: read data notices: %w", err)
	}
	defer rows.Close()
	var out []Decision
	for rows.Next() {
		var (
			id, js string
			atMs   int64
		)
		if err := rows.Scan(&id, &atMs, &js); err != nil {
			return nil, fmt.Errorf("attention: read data notices: %w", err)
		}
		if c, ok := decodeCandidate(js); ok {
			out = append(out, Decision{ID: id, Candidate: c, At: time.UnixMilli(atMs).In(loc)})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("attention: read data notices: %w", err)
	}
	slices.Reverse(out)
	return out, nil
}

// ---- what is known ---------------------------------------------------------

type staleEvent struct {
	at         time.Time
	bad        bool
	unreadable bool
}

// accountEvent is one thing a notice said about an account. still: it could not be read
// before the notice either, so its time is not when that began.
type accountEvent struct {
	at         time.Time
	out, still bool
}

// knownData is what the notices and the live state say, by source and by account key.
type knownData struct {
	sources  map[string][]staleEvent
	accounts map[string][]accountEvent
	live     map[string]proactive.DataState // accounts
	liveSrc  map[string]proactive.DataState
	label    func(string) string
}

func newKnownData(notices []Decision, live proactive.DataView) *knownData {
	k := &knownData{
		sources: map[string][]staleEvent{}, accounts: map[string][]accountEvent{},
		live: map[string]proactive.DataState{}, liveSrc: map[string]proactive.DataState{}, label: live.Label,
	}
	for _, s := range live.States {
		if s.Account {
			k.live[s.Name] = s
		} else {
			k.liveSrc[s.Name] = s
		}
	}
	for _, d := range notices {
		if name, ev, ok := staleItem(d); ok {
			k.sources[name] = append(k.sources[name], ev)
		}
		at := itemTime(d)
		add := func(names []string, out, still bool) {
			for _, a := range names {
				k.accounts[a] = append(k.accounts[a], accountEvent{at: at, out: out, still: still})
			}
		}
		ev := d.Candidate.Evidence
		add(stringList(ev["accounts_out"]), true, false)
		add(stringList(ev["accounts_back"]), false, false)
		add(k.stillOut(d), true, true)
	}
	for _, ev := range k.sources {
		sort.SliceStable(ev, func(i, j int) bool { return ev[i].at.Before(ev[j].at) })
	}
	for _, ev := range k.accounts {
		sort.SliceStable(ev, func(i, j int) bool { return ev[i].at.Before(ev[j].at) })
	}
	return k
}

// stillOut is the accounts a source's recovery says it cannot read even so. An older
// notice has them only as a sentence, in which the accounts known now are looked for.
func (k *knownData) stillOut(d Decision) []string {
	if names := stringList(d.Candidate.Evidence["accounts_still"]); len(names) > 0 {
		return names
	}
	line := stillLine(d)
	if line == "" {
		return nil
	}
	var out []string
	for name := range k.live {
		if l := k.labelOf(name); strings.Contains(line, ": "+l) || strings.Contains(line, ", "+l) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func stillLine(d Decision) string {
	s, _ := d.Candidate.Evidence["still_line"].(string)
	return oneLine(s, maxDigestLineRune)
}

// down reports whether a source or an account that items name is known to be down now.
func (k *knownData) down(items []Decision) bool {
	for _, d := range items {
		if name, _, ok := staleItem(d); ok {
			if s := k.source(name); s.bad && s.current {
				return true
			}
		}
		ev := d.Candidate.Evidence
		for _, a := range slices.Concat(stringList(ev["accounts_out"]), stringList(ev["accounts_back"]), k.stillOut(d)) {
			if f := k.account(a); f.current && f.health == proactive.DataUnreadable {
				return true
			}
		}
	}
	return false
}

func (k *knownData) labelOf(key string) string {
	if k.label != nil {
		return oneLine(k.label(key), maxDigestSubject)
	}
	provider, account, ok := strings.Cut(key, "/")
	if !ok {
		return oneLine(key, maxDigestSubject)
	}
	return oneLine(account+" ("+provider+")", maxDigestSubject)
}

// accountFact is the one state of an account.
type accountFact struct {
	health proactive.DataHealth // DataOK or DataUnreadable
	// current: it is so now. closed: it cannot be known now, its market is shut.
	current, closed bool
	since, seen     time.Time
}

func (k *knownData) account(key string) accountFact {
	var f accountFact
	if ev := k.accounts[key]; len(ev) > 0 {
		last := len(ev) - 1
		first := last
		for first > 0 && ev[first-1].out == ev[last].out {
			first--
		}
		f.health, f.seen, f.since = proactive.DataOK, ev[last].at, ev[last].at
		if ev[last].out {
			f.health, f.since = proactive.DataUnreadable, time.Time{}
			if !ev[first].still {
				f.since = ev[first].at
			}
		}
	}
	l, ok := k.live[key]
	switch {
	case !ok, l.Health == proactive.DataUnknown:
		return f
	case l.Health == proactive.DataClosed:
		f.closed = l.Current
		return f
	case l.Health != f.health && l.Seen.Before(f.seen):
		return f // the notice is the later word
	}
	// Where the notice and the live state agree, either can have missed something. An outage
	// began at the earlier of the two times: every notice that an account is back follows one
	// that it was out, and a shut market breaks an outage up in the live state only. The
	// account came back at the later: the notices leave out an outage too soon after the last
	// one, and the live state one in which no account could be read.
	since := l.Since
	if l.Health == f.health && !f.since.IsZero() &&
		(since.IsZero() || f.since.Before(since) == (l.Health == proactive.DataUnreadable)) {
		since = f.since
	}
	return accountFact{health: l.Health, current: l.Current, since: since, seen: l.Seen}
}

// sourceNow is how a source stands at the end of its notices.
type sourceNow struct {
	bad, unreadable bool
	current         bool      // known now, not only from the last notice
	since           time.Time // of an outage with no notice; zero if nobody saw it begin
	seen            time.Time
}

func (k *knownData) source(name string) sourceNow {
	var s sourceNow
	if ev := k.sources[name]; len(ev) > 0 {
		last := ev[len(ev)-1]
		s = sourceNow{bad: last.bad, unreadable: last.unreadable, seen: last.at}
	}
	l := k.liveSrc[name]
	switch l.Health {
	case proactive.DataOK:
		if !s.bad || l.Seen.After(s.seen) {
			return sourceNow{current: l.Current, seen: l.Seen}
		}
	case proactive.DataUnreadable:
		if s.bad {
			s.current, s.unreadable = l.Current, true
		} else if l.Seen.After(s.seen) {
			since := l.Since
			if since.Before(s.seen) {
				since = time.Time{}
			}
			return sourceNow{bad: true, unreadable: true, current: l.Current, since: since, seen: l.Seen}
		}
	case proactive.DataQuiet:
		// Silence alone is also what a gateway that was off leaves behind: it confirms an
		// outage that was announced and announces none.
		s.current = s.bad && l.Current
	}
	return s
}

// ---- the lines -------------------------------------------------------------

// dataSection makes the lines of a digest's data_stale items. The first line of a source and
// the accounts are placed where their first item is.
type dataSection struct {
	k    *knownData
	thai bool
	now  time.Time

	lines    []*digestLine
	bySource map[string]*sourceLine
	accounts *digestLine
	mention  map[string]bool // the accounts the items are about
	extra    []string        // sentences about accounts that cannot be told apart
}

type sourceLine struct {
	name string
	from time.Time // the first item of the digest about it
	line *digestLine
}

// add takes an item, and reports false when the section has nothing to say about it. A
// non-nil line is new and takes its place among the digest's lines.
func (s *dataSection) add(d Decision) (line *digestLine, ok bool) {
	ev := d.Candidate.Evidence
	newLine := func() *digestLine {
		return &digestLine{group: groupData, heading: staleHeading(s.thai)}
	}
	names := append(slices.Clone(stringList(ev["accounts_back"])), s.k.stillOut(d)...)
	name, e, isSource := staleItem(d)
	if !isSource {
		key := d.Candidate.DedupKey
		if !strings.HasPrefix(key, kindPrefixAccountsOut) && !strings.HasPrefix(key, kindPrefixAccountsBack) {
			return nil, false
		}
		if names = append(names, stringList(ev["accounts_out"])...); len(names) == 0 {
			return nil, false
		}
		s.addNames(names)
		if s.accounts == nil {
			s.accounts = newLine()
			line = s.accounts
		}
		s.accounts.decisions++
		return line, true
	}
	s.addNames(names)
	if still := stillLine(d); still != "" && len(names) == len(stringList(ev["accounts_back"])) {
		s.extra = append(s.extra, still+" ("+stamp(itemTime(d), s.now, s.thai)+")")
	}
	l := s.bySource[name]
	if l == nil {
		line = newLine()
		l = &sourceLine{name: name, from: e.at, line: line}
		s.bySource[name] = l
	}
	if e.at.Before(l.from) {
		l.from = e.at
	}
	l.line.decisions++
	return line, true
}

func (s *dataSection) addNames(names []string) {
	for _, n := range names {
		s.mention[n] = true
	}
}

// finish writes the lines, once every item is in.
func (s *dataSection) finish() {
	for name, l := range s.bySource {
		text := s.sourceText(name, l.from)
		l.line.text = []string{text}
		l.line.tell = []Item{tellSource(name, text, s.k.source(name).bad, s.thai)}
	}
	portfolio := s.bySource[portfolioSource]
	if portfolio != nil && !s.k.source(portfolioSource).bad {
		// "Back to normal" is not the whole of it while an account cannot be read.
		for name, l := range s.k.live {
			if l.Health == proactive.DataUnreadable && l.Current {
				s.mention[name] = true
			}
		}
	}
	text, tell := s.accountText()
	for _, e := range s.extra {
		// Accounts named in the sentence of an older notice: which ones is not known here.
		tell = append(tell, Item{Candidate: proactive.Candidate{Facts: e}, untold: true})
	}
	text = append(text, s.extra...)
	switch {
	case s.accounts != nil:
		s.accounts.text, s.accounts.tell = text, tell
	case portfolio != nil:
		portfolio.line.text, portfolio.line.tell = append(portfolio.line.text, text...), append(portfolio.line.tell, tell...)
	}
}

// accountText is the accounts the digest is about, each once: those that cannot be read,
// those that can again, and those nothing is known of now. tell is the same for the agent,
// an item an account.
func (s *dataSection) accountText() (lines []string, tell []Item) {
	names := make([]string, 0, len(s.mention))
	for n := range s.mention {
		names = append(names, n)
	}
	slices.Sort(names)
	var out, back, unknown []accountState
	for _, n := range names {
		f := s.k.account(n)
		label := s.k.labelOf(n)
		readable := f.health == proactive.DataOK
		if !f.current {
			unknown = append(unknown, accountState{label, s.lastKnown(readable, f), !readable && !f.closed})
			continue
		}
		var when string
		switch {
		case f.since.IsZero() && s.thai:
			when = " (ณ " + s.at(f.seen) + ")"
		case f.since.IsZero():
			when = " (as of " + s.at(f.seen) + ")"
		case s.thai:
			when = " ตั้งแต่ " + s.at(f.since)
		default:
			when = " since " + s.at(f.since)
		}
		if readable {
			back = append(back, accountState{label, when, false})
		} else {
			out = append(out, accountState{label, when, true})
		}
	}
	for _, l := range []struct {
		en, th   string
		accounts []accountState
	}{
		{"Can't read: ", "อ่านไม่ได้: ", out},
		{"Can read again: ", "กลับมาอ่านได้แล้ว: ", back},
		{"Last known: ", "ทราบล่าสุด: ", unknown},
	} {
		if len(l.accounts) == 0 {
			continue
		}
		head := l.en
		if s.thai {
			head = l.th
		}
		var texts []string
		for _, a := range l.accounts[:min(len(l.accounts), maxDigestAccounts)] {
			texts = append(texts, a.label+a.when)
			tell = append(tell, tellAccount(head, a))
		}
		text := head + strings.Join(texts, ", ")
		if more := len(l.accounts) - maxDigestAccounts; more > 0 {
			if s.thai {
				text += " และอีก " + strconv.Itoa(more) + " บัญชี"
			} else {
				text += " and " + strconv.Itoa(more) + " more"
			}
		}
		lines = append(lines, text)
	}
	return lines, tell
}

// accountState is an account as a line shows it. down: it cannot be read, or could not when
// last known.
type accountState struct {
	label, when string
	down        bool
}

func (s *dataSection) lastKnown(readable bool, f accountFact) string {
	word, closed := " unreadable at ", " (market closed)"
	switch {
	case s.thai && readable:
		word = " อ่านได้เมื่อ "
	case s.thai:
		word = " อ่านไม่ได้เมื่อ "
	case readable:
		word = " readable at "
	}
	if s.thai {
		closed = " (ตลาดปิด)"
	}
	if !f.closed {
		closed = ""
	}
	return word + s.at(f.seen) + closed
}

// at is stamp for a time that may be in any zone.
func (s *dataSection) at(t time.Time) string {
	if !s.now.IsZero() {
		t = t.In(s.now.Location())
	}
	return stamp(t, s.now, s.thai)
}

// staleSegment is one stretch of a source's history in the digest.
type staleSegment struct {
	from, to   time.Time // to is zero while the source is still down
	unreadable bool
	backOnly   bool // no outage before it in the digest: from is when it came back
}

// sourceText is the one line of a data source: its outages since from, as stretches with
// local times, and the state it is in.
func (s *dataSection) sourceText(name string, from time.Time) string {
	var segs []staleSegment
	open := false
	for _, e := range s.k.sources[name] {
		switch {
		case e.at.Before(from):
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
	st := s.k.source(name)
	if st.bad && !open {
		segs = append(segs, staleSegment{from: st.since, unreadable: st.unreadable})
	}
	if len(segs) > 1 && segs[0].backOnly {
		segs = segs[1:]
	}
	more := 0
	if len(segs) > maxMergedOutages {
		more = len(segs) - maxMergedOutages
		segs = segs[len(segs)-maxMergedOutages:]
	}
	parts := make([]string, 0, len(segs))
	for i, seg := range segs {
		if i < len(segs)-1 {
			parts = append(parts, s.stretch(seg))
		} else {
			parts = append(parts, s.lastSegment(seg, st))
		}
	}
	out := sourceLabel(name, s.thai) + ": " + strings.Join(parts, "; ")
	if more > 0 {
		if s.thai {
			out += " (และก่อนหน้านี้อีก " + strconv.Itoa(more) + " ครั้ง)"
		} else {
			out += " (and " + strconv.Itoa(more) + " earlier)"
		}
	}
	return out
}

func (s *dataSection) stateWord(unreadable bool) string {
	switch {
	case s.thai && unreadable:
		return "อ่านไม่ได้"
	case s.thai:
		return "ไม่มีข้อมูลเข้า"
	case unreadable:
		return "unreadable"
	}
	return "paused"
}

// stretch is an outage that is over: "paused 19:10–21:13".
func (s *dataSection) stretch(g staleSegment) string {
	to := s.at(g.to)
	if g.to.Format(time.DateOnly) == g.from.Format(time.DateOnly) {
		to = g.to.Format("15:04")
	}
	return s.stateWord(g.unreadable) + " " + s.at(g.from) + "–" + to
}

// lastSegment also says how the source stands at the end.
func (s *dataSection) lastSegment(g staleSegment, st sourceNow) string {
	word := s.stateWord(g.unreadable || st.bad && st.unreadable)
	switch {
	case g.backOnly && s.thai:
		return "กลับมาปกติตอน " + s.at(g.from)
	case g.backOnly:
		return "back to normal at " + s.at(g.from)
	case !g.to.IsZero() && s.thai:
		return s.stretch(g) + " แล้วกลับมาปกติ"
	case !g.to.IsZero():
		return s.stretch(g) + ", back to normal"
	case !st.bad && s.thai: // it came back and no notice said so
		return word + "ตอน " + s.at(g.from) + " กลับมาปกติแล้วเมื่อดูตอน " + s.at(st.seen)
	case !st.bad:
		return word + " at " + s.at(g.from) + ", back to normal by " + s.at(st.seen)
	case !st.current && s.thai:
		return word + " ทราบล่าสุดเมื่อ " + s.at(st.seen)
	case !st.current:
		return word + " when last known, at " + s.at(st.seen)
	case g.from.IsZero() && s.thai:
		return word + " (ณ " + s.at(st.seen) + ")"
	case g.from.IsZero():
		return word + " as of " + s.at(st.seen)
	case s.thai:
		return word + "ตั้งแต่ " + s.at(g.from)
	}
	return word + " since " + s.at(g.from)
}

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
	ev.at = itemTime(d)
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
	case portfolioSource:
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
