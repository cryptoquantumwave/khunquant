package triggers

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/calendar"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

const (
	maxStaleSources = 8
	// staleUnreadableAfter is how many degraded reports in a row make a source
	// "unreadable" even though it keeps talking (a source that only reports failures
	// bumps its last-event time, so silence alone would call it healthy).
	staleUnreadableAfter = 3
	staleWindow          = 24 * time.Hour
	staleRecoveredWindow = time.Hour
	maxOutageCounter     = 9999

	// staleResumeGrace is added to a source's expected period after a resume: a laptop
	// that has just woken needs a moment to find its network before a poll can work.
	staleResumeGrace = 2 * time.Minute
	// staleSuspendFloor and staleSuspendFactor set how long a gap between two
	// evaluations must be before it is taken for a suspension when the clock cannot tell
	// (see suspendedFor): the larger of the floor and this many of the slowest watched
	// source's periods.
	staleSuspendFloor  = 30 * time.Minute
	staleSuspendFactor = 3
	// staleMonoSkew is the least difference between the wall clock and the monotonic
	// clock that counts as a suspension; anything smaller is clock slewing.
	staleMonoSkew = time.Minute

	// staleErrRunes bounds the last error quoted in a notice.
	staleErrRunes = 120
	// maxAccountRunes bounds the account lines of the source's own notice, which has
	// two more lines of its own.
	maxAccountRunes = 450
)

type staleState struct {
	S map[string]staleSrc `json:"s,omitempty"`
	// A is what was said about single accounts, and AN how many such notices
	// there have been.
	A  map[string]staleAccount `json:"a,omitempty"`
	AN int                     `json:"an,omitempty"`
}

type staleSrc struct {
	Stale bool `json:"x,omitempty"`
	N     int  `json:"n"`
	// E is the expected period the outage was announced at.
	E time.Duration `json:"e,omitempty"`
}

type dataStale struct {
	id  string
	p   StaleParams
	cfg PortfolioConfig
	// t0 is the time of the first evaluation of this build of the trigger. A source
	// is never called quiet for time before it, whatever the restored world model
	// says: after a restart every "last event" is as old as the downtime.
	t0 atomic.Int64

	// mu guards prev and resumeAt.
	mu sync.Mutex
	// prev is the time of the previous evaluation, as the clock gave it (monotonic
	// reading included when it has one).
	prev time.Time
	// resumeAt is when this process was last seen to resume from a suspension (the
	// host slept, or the process was stopped): zero if it never was. Like t0, a source
	// is never called quiet for time before it, and it is given one expected period
	// (plus staleResumeGrace) to speak after it.
	resumeAt time.Time
	// since is when each source with an Active func first became active (see activeSince).
	since activeSince
}

// noteEvaluation records an evaluation at now and returns when the process last
// resumed, if it ever did; this evaluation may be the one that shows it.
func (t *dataStale) noteEvaluation(now time.Time, longest time.Duration) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.prev.IsZero() && now.After(t.prev) && suspendedFor(t.prev, now, longest) > 0 {
		t.resumeAt = now
	}
	if t.prev.IsZero() || now.After(t.prev) {
		t.prev = now
	}
	return t.resumeAt
}

// hasMono says whether t carries a monotonic clock reading (Round(0) strips it).
func hasMono(t time.Time) bool { return t != t.Round(0) }

// suspendedFor says how long the process was not running between two evaluations, or
// zero when it was running (or nothing can be said).
//
// The reliable signal is the difference between the wall clock and the monotonic
// clock. Go's monotonic reading on macOS (mach_absolute_time) and Linux
// (CLOCK_MONOTONIC) does not advance while the machine sleeps, the wall clock does, so
// for two readings that both carry one, wall elapsed minus monotonic elapsed is the
// time slept: exact, whatever the cadence of the evaluations. A long gap whose two
// clocks agree is a source that stayed quiet while the gateway was awake, and is
// reported. (Where the monotonic clock does include sleep the skew is zero and the
// suspension goes unseen: the outage notice then comes as it did before.)
//
// A clock with no monotonic reading (a simulated or replayed clock, or a time that
// went through In/UTC/Round) cannot say. Then a gap longer than the larger of
// staleSuspendFloor and staleSuspendFactor of the slowest watched period counts: the
// events data_stale is evaluated on come at least that often while the gateway runs,
// so such a gap is the gateway not running. A real outage that also silences every
// event for that long is therefore reported one grace later, not lost.
func suspendedFor(prev, now time.Time, longest time.Duration) time.Duration {
	wall := now.Round(0).Sub(prev.Round(0))
	if hasMono(prev) && hasMono(now) {
		if skew := wall - now.Sub(prev); skew >= staleMonoSkew {
			return skew
		}
		return 0
	}
	if wall > max(staleSuspendFloor, staleSuspendFactor*longest) {
		return wall
	}
	return 0
}

func staleFactory(cfg PortfolioConfig) Factory {
	return func(spec Spec) (Trigger, error) {
		p, err := decodeParams(spec.Params, DefaultStaleParams())
		if err != nil {
			return nil, err
		}
		return &dataStale{id: spec.Kind + ":" + spec.ID, p: p, cfg: cfg}, nil
	}
}

func (t *dataStale) ID() string { return t.id }

// Kinds: the events that arrive on their own rhythm and so give the trigger a chance
// to notice a source that did not. A pipeline that receives no event at all cannot be
// asked anything: total silence is outside what an event-driven evaluator can see.
func (t *dataStale) Kinds() []events.Kind {
	return []events.Kind{
		events.KindPerceptionPortfolioSnapshot, events.KindPerceptionFuturesPositions,
		events.KindPerceptionSourceHealth, events.KindPerceptionMarketTick,
		events.KindPerceptionClockSession, events.KindPerceptionClockDayStart,
		events.KindPerceptionMarketCandleClosed,
	}
}

func (t *dataStale) Demands() []perception.Demand { return nil }

// Evaluate reports a source that has said nothing for factor times its expected
// period, or that keeps reporting it cannot read what it should, while its market is
// open and something depends on it. It fires once per outage (the outage number is in
// the key) and once, as Info, on recovery.
func (t *dataStale) Evaluate(_ context.Context, v worldmodel.View, _ worldmodel.Diff, st *State) ([]proactive.Candidate, error) {
	if t.cfg.StaleSources == nil {
		return nil, nil
	}
	now := v.Now()
	t.t0.CompareAndSwap(0, now.UnixNano())
	t0 := time.Unix(0, t.t0.Load())
	srcs := slices.Clone(t.cfg.StaleSources())
	if len(srcs) > maxStaleSources {
		srcs = srcs[:maxStaleSources]
	}
	var longest time.Duration
	for _, src := range srcs {
		if !src.FailuresOnly { // its silence says nothing about whether the gateway ran
			longest = max(longest, src.ExpectedEvery)
		}
	}
	// resumeAt: the host slept (or the process was stopped) since the last evaluation.
	// That time is the gateway's own gap, not a source's silence; the poller has not
	// had a chance to run yet.
	resumeAt := t.noteEvaluation(now, longest)
	floor := t0
	if resumeAt.After(floor) {
		floor = resumeAt
	}
	slices.SortFunc(srcs, func(a, b StaleSource) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	var s staleState
	if len(st.Raw) > 0 && json.Unmarshal(st.Raw, &s) != nil {
		s = staleState{}
	}
	if s.S == nil {
		s.S = map[string]staleSrc{}
	}
	before := fmt.Sprint(s)
	var out []proactive.Candidate
	for _, src := range srcs {
		if src.ExpectedEvery <= 0 || src.Name == "" {
			continue
		}
		cur := s.S[src.Name]
		active := src.Active == nil || src.Active(v)
		demanded := src.SilenceFromActive && src.Active != nil
		base := notQuietBefore(floor, t.since.note(src.Name, demanded, active, now))
		shrunk := t.since.shrunk(src.Name, demanded && active, src.ExpectedEvery, now)
		switch {
		case !cur.Stale:
			// A shorter demand than before has had no chance to be met yet.
			base = notQuietBefore(base, shrunk)
		case cur.E > 0:
			// Dropping the short demand that made it stale is not news from the source.
			src.ExpectedEvery = min(src.ExpectedEvery, cur.E)
		}
		if !active {
			cur.Stale = false // nothing depends on it now: no outage, and nothing to announce
			s.S[src.Name] = cur
			continue
		}
		m := src.Market
		if m == "" {
			m = calendar.Crypto
		}
		if !t.cfg.open(m, now) {
			continue // a closed market is not an outage; the state stays as it was
		}
		quiet, unreadable := false, false
		silent := now.Sub(base)
		h, hok := v.Source(src.Name)
		if hok {
			ref := h.LastEventAt
			if ref.Before(base) {
				ref = base
			}
			silent = now.Sub(ref)
		}
		sv, _ := v.SourceState(src.Name)
		// heard: since the last resume the source has said something that was not a
		// failure. Until it has, silence measured from the resume proves nothing.
		// A partial portfolio is a source that works: only some accounts do not.
		broken := sv.Degraded && !sv.Partial
		heard := resumeAt.IsZero() || (hok && !broken && heardSince(h, sv, resumeAt))
		// A demanded source reports a failure once and then backs off, so a failure
		// reported since the resume is not held for a period that may be a whole bar.
		failed := demanded && sv.Degraded && !sv.LastErrorAt.Before(resumeAt) &&
			now.Sub(resumeAt) >= PriceCrossPollInterval+staleResumeGrace
		if !src.FailuresOnly && !heard && !failed && now.Sub(resumeAt) < src.ExpectedEvery+staleResumeGrace {
			// Just resumed and the source has not spoken yet: it has had no chance. No
			// new outage is announced, and one announced before the suspension is
			// neither renewed nor cleared on no news.
			s.S[src.Name] = cur
			continue
		}
		limit := time.Duration(float64(src.ExpectedEvery) * t.p.Factor)
		quiet = silent > limit && !src.FailuresOnly
		need := staleUnreadableAfter
		if src.UnreadableAfter > 0 {
			need = src.UnreadableAfter
		}
		if broken && sv.ConsecutiveDegraded >= need {
			unreadable = true
		}
		// With nothing read and every failing account shut with its market, nothing is
		// wrong: neither unreadable nor quiet.
		if src.Name == worldmodel.PortfolioSource && broken && !sv.SomeRead &&
			len(sv.Failed) > 0 && len(failedAccounts(sv)) == 0 {
			quiet, unreadable = false, false
		}
		bad := quiet || unreadable
		fired := false
		var recovery map[string]any // the evidence of this evaluation's "is back"
		switch {
		case bad && !cur.Stale:
			cur.Stale, cur.E = true, 0
			if demanded {
				cur.E = src.ExpectedEvery
			}
			if cur.N < maxOutageCounter {
				cur.N++
			}
			fired = true
			out = append(out, t.staleCandidate(src, cur.N, silent, unreadable, now, v))
			t.cfg.stats().StaleFired.Add(1)
		// Not back while it still reports a failure, however few reports since a
		// restart; nor, for a source judged by its reports alone, before one says so.
		case !bad && !broken && cur.Stale && heard && (!src.FailuresOnly || !sv.LastOKAt.IsZero()):
			cur.Stale = false
			back := t.recoveredCandidate(src, cur.N, now)
			back.Detail = t.stillMissing(src.Name, v)
			if back.Detail != "" {
				pf, _ := v.Portfolio()
				back.Evidence["accounts_still"] = notClosed(pf.Missing, pf.MissingClasses)
			}
			recovery = back.Evidence
			out = append(out, back)
			t.cfg.stats().StaleRecovered.Add(1)
		}
		s.S[src.Name] = cur
		if src.Name == worldmodel.PortfolioSource {
			out = append(out, t.accountNotices(v, &s, fired, recovery, now)...)
		}
	}
	if fmt.Sprint(s) != before {
		marshalState(st, s)
	}
	return out, nil
}

// sourceNoun is how the owner calls a data source the gateway wires; any other name (a
// clean token built from the source's own name) is "the <name> data".
func sourceNoun(thai bool, name string) string {
	switch name {
	case "market":
		return say(thai, "Market data", "ข้อมูลตลาด")
	case "portfolio":
		return say(thai, "Portfolio data", "ข้อมูลพอร์ต")
	case "futures":
		return say(thai, "Futures data", "ข้อมูลฟิวเจอร์ส")
	case newsSource:
		return say(thai, "News", "ข่าว")
	}
	return say(thai, "The "+name+" data", "ข้อมูล "+name)
}

// heardSince says whether the source has worked since at: it spoke without a failure
// report, at or after at, so the silence since a resume is over.
func heardSince(h perception.SourceHealth, sv worldmodel.SourceView, at time.Time) bool {
	ok := sv.LastOKAt
	if ok.IsZero() {
		ok = h.LastEventAt
	}
	return !ok.Before(at)
}

// staleNextStep is the one thing the owner can do about a source that is not
// answering, or "" when nothing is known for the source.
func staleNextStep(name string, thai bool) string {
	switch name {
	case "portfolio", "futures", "market":
		if thai {
			return "ตรวจการเชื่อมต่อกับกระดานเทรดและ API key ในคอนโซล หรือรัน khunquant status"
		}
		return "Check the exchange connection and API keys in the console, or run `khunquant status`."
	}
	return ""
}

func (t *dataStale) staleCandidate(src StaleSource, n int, silent time.Duration, unreadable bool, at time.Time, v worldmodel.View) proactive.Candidate {
	thai := t.cfg.isThai()
	reason := "quiet"
	if unreadable {
		reason = "unreadable"
	}
	sv, _ := v.SourceState(src.Name)
	h, _ := v.Source(src.Name)
	// When it last worked. A failure report also moves "last event", so for an unreadable
	// source only a real success counts; a quiet one falls back to the last thing it said.
	lastOK := sv.LastOKAt
	if lastOK.IsZero() && !unreadable {
		lastOK = h.LastEventAt
	}
	// The last error it reported, unless a success came after it (then it is not why the
	// source is quiet now).
	lastErr := ""
	if e := firstNonEmpty(sv.Reason, h.LastError); e != "" && (sv.Degraded || lastOK.IsZero() || !h.LastErrorAt.Before(lastOK)) {
		lastErr = cleanNoticeText(e, staleErrRunes)
	}
	who := sourceNoun(thai, src.Name)
	silentFor, every := durationText(thai, silent), durationText(thai, src.ExpectedEvery)
	justNow := silent < time.Minute
	var title string
	switch {
	case thai && unreadable && justNow:
		title = who + " อ่านไม่ได้ครับ รายงานข้อผิดพลาดต่อเนื่อง"
	case thai && unreadable:
		title = who + " อ่านไม่ได้ครับ รายงานข้อผิดพลาดต่อเนื่อง และไม่มีข้อมูลเข้ามา " + silentFor + "แล้ว"
	case thai:
		title = who + " เงียบไปครับ ไม่มีข้อมูลเข้ามา " + silentFor + "แล้ว ทั้งที่ปกติอัปเดตทุก " + every
	case unreadable && justNow:
		title = who + " can't be read: it keeps reporting an error."
	case unreadable:
		title = who + " can't be read: it keeps reporting an error, and nothing has come through for " + silentFor + "."
	default:
		title = who + " has gone quiet: nothing has come through for " + silentFor + ", when it normally updates every " + every + "."
	}
	// The detail is what #286 added (the last error, when it last worked, what to try), in
	// sentences, then what the silence means for the owner's alerts.
	// With accounts to name, each with its own reason and fix, they stand in for the
	// last error and the general step.
	named := src.Name == worldmodel.PortfolioSource && len(sv.Failed) > 0
	var lines []string
	if named {
		lines = accountLines(thai, sv.Failed, sv.FailedClasses, maxAccountRunes)
	} else if lastErr != "" {
		lines = append(lines, say(thai, "The last error it reported was: "+lastErr, "ข้อผิดพลาดล่าสุดที่รายงานคือ: "+lastErr))
	}
	switch {
	case !lastOK.IsZero():
		lines = append(lines, say(thai, "It last worked at "+localStamp(lastOK, at)+".", "ทำงานได้ล่าสุดเมื่อ "+localStamp(lastOK, at)+" ครับ"))
	default:
		lines = append(lines, say(thai, "It hasn't been read successfully since I started.", "ยังไม่เคยอ่านได้สำเร็จตั้งแต่เริ่มระบบครับ"))
	}
	if step := staleNextStep(src.Name, thai); step != "" && !named {
		lines = append(lines, say(thai, "What to try: "+step, "สิ่งที่ลองทำได้: "+step))
	}
	lines = append(lines, say(thai,
		"Alerts that rely on it aren't being checked until it's back.",
		"การแจ้งเตือนที่ใช้ข้อมูลนี้จะยังไม่ถูกตรวจจนกว่าจะกลับมาครับ"))
	detail := strings.Join(lines, "\n")
	state := say(thai, "nothing for ", "เงียบไป ") + silentFor
	switch {
	case unreadable && justNow:
		state = say(thai, "can't be read", "อ่านไม่ได้")
	case unreadable:
		state = say(thai, "can't be read, ", "อ่านไม่ได้ ") + state
	}
	facts := factsLine(who, state, say(thai, "normally every ", "ปกติทุก ")+every)
	if src.Name == newsSource {
		title, detail, facts = newsStaleText(thai, sv.Reason, lastOK, at)
	}
	ev := map[string]any{
		"source": src.Name, "reason": reason, "silent_seconds": int64(silent / time.Second),
		"expected_seconds": int64(src.ExpectedEvery / time.Second), "outage": n,
	}
	if named {
		ev["accounts_out"] = failedAccounts(sv)
	}
	if lastErr != "" {
		ev["last_error"] = lastErr
	}
	if !lastOK.IsZero() {
		ev["last_ok_unix"] = lastOK.Unix()
	}
	return proactive.Candidate{
		DedupKey: StaleKey(src.Name, n),
		Severity: proactive.SeverityWarning, Salience: 0.6, Subject: "source:" + cleanKeyToken(src.Name),
		Title: title, Detail: detail, Facts: facts,
		Evidence: ev,
		Trust:    proactive.TrustSystem, Compose: proactive.ComposeTemplate, DedupWindow: staleWindow, At: at,
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// localStamp is a time in the clock's own zone: the hour and minute for today, with the
// date before it for any other day.
func localStamp(t, now time.Time) string {
	t = t.In(now.Location())
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}

// secretAssign matches a credential-named key with its value ("api_key=..", "token: ..")
// and secretBearer an authorization scheme with its credential, for a source error that
// quotes its request.
var (
	secretAssign = regexp.MustCompile(`(?i)\b(api[-_ ]?key|secret|token|passphrase|password|signature|authorization)\b(\s*[=:]\s*)("[^"]*"|\S+)`)
	secretBearer = regexp.MustCompile(`(?i)\b(bearer|basic)\s+\S+`)
)

// cleanNoticeText makes text from outside fit in one line of a notice: registered
// secrets are redacted the way logs redact them, credential-looking pairs are masked,
// control characters and runs of space become one space, and the result is cut at
// limit runes.
func cleanNoticeText(s string, limit int) string {
	s = logger.Redact(s)
	s = secretBearer.ReplaceAllString(s, "$1 ***")
	s = secretAssign.ReplaceAllString(s, "$1$2***")
	var b strings.Builder
	space := false
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			r = ' '
		}
		if r == ' ' {
			if space || b.Len() == 0 {
				continue
			}
			space = true
		} else {
			space = false
		}
		if n >= limit {
			return strings.TrimSpace(b.String()) + "…"
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// stillMissing names the accounts a portfolio that is back still leaves out.
func (t *dataStale) stillMissing(source string, v worldmodel.View) string {
	pf, ok := v.Portfolio()
	if !ok || source != worldmodel.PortfolioSource {
		return ""
	}
	missing := notClosed(pf.Missing, pf.MissingClasses)
	if len(missing) == 0 {
		return ""
	}
	thai := t.cfg.isThai()
	names := accountNames(thai, missing, maxAccountLines)
	return say(thai, "Still can't read: "+names+".", "ยังอ่านไม่ได้: "+names+" ครับ")
}

func (t *dataStale) recoveredCandidate(src StaleSource, n int, at time.Time) proactive.Candidate {
	thai := t.cfg.isThai()
	title := sourceNoun(thai, src.Name) + say(thai, " is back.", " กลับมาแล้วครับ")
	return proactive.Candidate{
		DedupKey: StaleClearKey(src.Name, n),
		Severity: proactive.SeverityInfo, Salience: 0.2, Subject: "source:" + cleanKeyToken(src.Name),
		Title:    title,
		Facts:    factsLine(sourceNoun(thai, src.Name), say(thai, "back", "กลับมาแล้ว")),
		Evidence: map[string]any{"source": src.Name, "outage": n},
		Trust:    proactive.TrustSystem, Compose: proactive.ComposeTemplate, DedupWindow: staleRecoveredWindow, At: at,
	}
}
