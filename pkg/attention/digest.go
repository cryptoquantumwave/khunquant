package attention

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The daily digest.
//
// Decisions with disposition digest are queued in attention_digest_queue by
// Decide, in the same transaction as the decision. Once per owner-local day a
// caller asks PendingDigest whether a digest is due and, if it is, gets the
// unflushed items; it sends one message and reports back with CompleteDigest.
//
// When the digest is due. Each local day d has a digest instant S(d): the first
// minute at or after Profile.DigestTime on d that is inside the active hours
// (when DigestTime itself is active that is DigestTime; when it falls in quiet
// hours it is the first active minute after it, which for a DigestTime past the
// end of the active hours is on the next day). A digest is due when the owner's
// clock is inside the active hours now, S(d) has passed for some day d newer
// than the last digest day, and the newest such d is taken. The last digest day
// is stored in attention_meta, so a restart neither repeats a digest nor skips
// one, and a process that was down at S(d) sends it on its first tick inside
// the active hours. An item queued after a day's digest waits for the next one.
// An empty queue sends nothing and still marks the day done.
//
// Neither does a queue that holds only outages nobody was told of that have ended
// since, and their recoveries (see digest_ended.go). Those items are closed as
// dropped, not as delivered, and the day is marked done. The recovery of an outage
// the owner was told of is sent. So are items that have ended when a source or an
// account they name is known to be down again as the digest is due: that outage may
// have come too soon after the last notice to make an item of its own.
//
// A digest handed out is not handed out again for digestRetry, whether or not
// its send succeeded: that is both the retry spacing after a failed send and
// the lease that keeps two callers from sending it twice. The time of the last
// hand-out is in attention_meta too, so a restart does not retry sooner.

const (
	// digestRetry is the least time between two digest attempts.
	digestRetry = 10 * time.Minute

	metaDigestDay     = "digest_last_day"
	metaDigestAttempt = "digest_attempt_ms"

	// Rendering limits.
	maxDigestItems    = 12
	maxDigestLineRune = 160
	maxDigestSubject  = 60
	digestNoSubject   = "General"
)

// Digest is the batch of queued items a digest message is made from.
type Digest struct {
	// Day is the local calendar day ("2006-01-02") this digest is for.
	Day string
	// Items are the unflushed digest decisions, oldest first.
	Items []Decision
	// Thai says the owner's profile asks for Thai: the words code writes into the digest
	// (headings, merged lines, the title) are Thai then. It is the language the triggers
	// are given, so a digest does not mix the two.
	Thai bool
	// Now is when the digest was made, in the owner's zone: a time on another day
	// is written with its date.
	Now time.Time
	// Notices are the last decisions about data sources, oldest first, whatever became of
	// them: what the Items about data sources alone do not say (see digest_sources.go).
	Notices []Decision

	wait digestWait // the outbox's, while the digest waits for its words
}

// PendingDigest reports whether a digest is due now and returns its items. It
// returns nil, with no error, when none is due, when digests are disabled or
// the governor is not in live mode (shadow never delivers), or when the queue is
// empty (in which case the day is marked done). After a non-nil result the caller
// must report the send with CompleteDigest.
//
// With AttentionConfig.Digest false Decide still queues items for quiet hours, Info
// severity and the budget: they are recorded and never sent (the gateway logs one WARN
// about that at assembly). The only digest then is of alerts the owner set, which are in
// the queue because they could not be delivered as messages.
func (g *Governor) PendingDigest(ctx context.Context) (*Digest, error) {
	if g.mode != modeLive {
		return nil, nil
	}
	ownerOnly := !g.cfg.Digest
	now := g.clock()
	prof, loc := g.profile(ctx, now) // before the transaction: another package's store
	day, due := digestDay(prof, loc, now)
	if !due {
		return nil, nil
	}
	live := liveData(&g.dataView) // likewise: it takes the world model's locks

	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("attention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	last, err := getMeta(ctx, tx, metaDigestDay)
	if err != nil {
		return nil, err
	}
	if last >= day {
		return nil, nil
	}
	attempt, err := getMeta(ctx, tx, metaDigestAttempt)
	if err != nil {
		return nil, err
	}
	if ms, perr := strconv.ParseInt(attempt, 10, 64); perr == nil && now.UnixMilli() < ms+digestRetry.Milliseconds() {
		return nil, nil
	}

	if err := queueLostAlerts(ctx, tx, now); err != nil {
		return nil, err
	}
	items, err := queuedDigestItems(ctx, tx, ownerOnly, now)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && ownerOnly {
		return nil, nil // the day is not done: an alert may still be queued today
	}
	if len(items) == 0 {
		if err := setMeta(ctx, tx, metaDigestDay, day); err != nil {
			return nil, err
		}
		return nil, commit(tx)
	}
	notices, err := dataNotices(ctx, tx, loc)
	if err != nil {
		return nil, err
	}
	over, err := onlyEnded(ctx, tx, items)
	if err != nil {
		return nil, err
	}
	if over && !newKnownData(withItems(notices, items), live).down(items) {
		if err := closeEnded(ctx, tx, items, now); err != nil {
			return nil, err
		}
		if err := setMeta(ctx, tx, metaDigestDay, day); err != nil {
			return nil, err
		}
		return nil, commit(tx)
	}
	if err := setMeta(ctx, tx, metaDigestAttempt, strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		return nil, err
	}
	if err := commit(tx); err != nil {
		return nil, err
	}
	// The same instants, in the owner's zone: RenderDigest shows the time of a
	// delayed item and has no profile to ask.
	for i := range items {
		items[i].At = items[i].At.In(loc)
	}
	return &Digest{
		Day: day, Items: items, Thai: prof.Language == intent.LanguageThai, Now: now.In(loc), Notices: notices,
	}, nil
}

// CompleteDigest reports how sending dg went. With Delivered=true every item is
// marked delivered (through the same path as MarkDelivered, so each situation
// dedups from now on), flushed from the queue, and the day is recorded as done,
// all in one transaction. With Delivered=false nothing changes: the items stay
// queued and PendingDigest hands them out again after digestRetry.
func (g *Governor) CompleteDigest(ctx context.Context, dg *Digest, r Delivery) error {
	if g.mode != modeLive || dg == nil || !r.Delivered {
		return nil
	}
	at := r.At
	if at.IsZero() {
		at = g.clock()
	}
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("attention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, it := range dg.Items {
		if err := markDeliveredTx(ctx, tx, it.ID, at, r.InterventionID); err != nil {
			if errors.Is(err, errUnknownDecision) {
				continue // pruned while the digest was being sent
			}
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE attention_digest_queue SET flushed_ms = ? WHERE decision_id = ? AND flushed_ms IS NULL`,
			at.UnixMilli(), it.ID); err != nil {
			return fmt.Errorf("attention: flush digest item: %w", err)
		}
	}
	if err := setMeta(ctx, tx, metaDigestDay, dg.Day); err != nil {
		return err
	}
	return commit(tx)
}

// DeferToDigest turns an in-flight notify or escalate decision into a digest
// item: its row becomes a digest row (reason ReasonDeferred) and joins the digest
// queue, so the owner hears about it in the next digest instead of never. The
// outbox does this for a message it could not hand over in time (a full lane, or
// a wait past the decision's lease) and for one the deliverer did not take after
// its retries; RenderDigest marks such an item as delayed. Because the row stops being a notify, it no
// longer reserves budget.
//
// It is idempotent: a decision already in the queue is left there once, and one
// that was delivered or released, or that is no longer a notify or escalate, is
// left alone. A protective decision is refused: protective alerts are never
// deferred. Outside live mode it does nothing (no decision there is sendable).
func (g *Governor) DeferToDigest(ctx context.Context, d Decision) error {
	if g.mode != modeLive {
		return nil
	}
	if d.ID == "" {
		return errors.New("attention: decision has no id")
	}
	tx, err := g.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("attention: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		disp, reason string
		delivered    int
		releasedAt   sql.NullInt64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT disposition, reason, delivered, delivered_at_ms FROM attention_decisions WHERE id = ?`, d.ID).
		Scan(&disp, &reason, &delivered, &releasedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w %q", errUnknownDecision, d.ID)
	}
	if err != nil {
		return fmt.Errorf("attention: read decision: %w", err)
	}
	if reason == ReasonProtective {
		return fmt.Errorf("attention: decision %q is protective and cannot be deferred", d.ID)
	}
	switch {
	case disp == string(proactive.DispDigest):
		// Already a digest item: make sure it is queued, once.
	case (disp == string(proactive.DispNotify) || disp == string(proactive.DispEscalate)) &&
		delivered == 0 && !releasedAt.Valid:
		if _, err := tx.ExecContext(ctx,
			`UPDATE attention_decisions SET disposition = ?, reason = ? WHERE id = ? AND delivered = 0`,
			string(proactive.DispDigest), ReasonDeferred, d.ID); err != nil {
			return fmt.Errorf("attention: defer decision: %w", err)
		}
	default:
		return nil // delivered, released or not a message at all: nothing to defer
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO attention_digest_queue (decision_id, enqueued_ms) VALUES (?, ?)
		 ON CONFLICT(decision_id) DO NOTHING`, d.ID, g.clock().UnixMilli()); err != nil {
		return fmt.Errorf("attention: queue deferred decision: %w", err)
	}
	return commit(tx)
}

// queueLostAlerts moves to the digest queue the alerts the owner set whose message never
// went out and that nobody holds any more: decided more than a lease ago, neither delivered
// nor given up. That is what a crash leaves of a message in memory, and the alert that made
// it can be switched off by then. One the owner has heard from since is left alone.
func queueLostAlerts(ctx context.Context, tx *sql.Tx, now time.Time) error {
	const lost = `disposition IN ` + sentDispositions + ` AND delivered = 0 AND delivered_at_ms IS NULL
		    AND at_ms > ? AND at_ms <= ? AND ` + ownerMark + ` = 1
		    AND NOT EXISTS (SELECT 1 FROM attention_decisions n
		                     WHERE n.dedup_key = attention_decisions.dedup_key AND n.at_ms > attention_decisions.at_ms AND n.delivered = 1)`
	from, to := now.Add(-pendingDigestKeep).UnixMilli(), now.Add(-pendingLease).UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO attention_digest_queue (decision_id, enqueued_ms)
		 SELECT id, ? FROM attention_decisions WHERE `+lost+`
		 ON CONFLICT(decision_id) DO NOTHING`, now.UnixMilli(), from, to); err != nil {
		return fmt.Errorf("attention: queue lost alerts: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE attention_decisions SET disposition = ?, reason = ? WHERE `+lost,
		string(proactive.DispDigest), ReasonDeferred, from, to); err != nil {
		return fmt.Errorf("attention: queue lost alerts: %w", err)
	}
	return nil
}

// CleanLine reduces text that came from outside the process (a model's prose, a
// title) to one clean line of at most limit runes: line breaks and control and
// invisible format characters are removed, white space collapses, and a long line
// ends with an ellipsis. It is what the outbox applies to the titles and prose
// of a grouped message.
func CleanLine(s string, limit int) string { return oneLine(s, limit) }

// digestDay returns the local day whose digest is due at now, as "2006-01-02".
// See the comment at the top of the file for the rule. It reads the profile and
// is therefore called before any transaction opens.
func digestDay(prof intent.Profile, loc *time.Location, now time.Time) (string, bool) {
	if !prof.InActiveHours(now) {
		return "", false
	}
	hour, minute := digestClock(prof.DigestTime)
	local := now.In(loc)
	best := ""
	for back := 1; back >= 0; back-- { // yesterday first: a later day wins
		d := local.AddDate(0, 0, -back)
		at := time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, loc)
		for t := at; !t.After(now); t = t.Add(time.Minute) {
			if prof.InActiveHours(t) {
				best = at.Format("2006-01-02")
				break
			}
		}
	}
	return best, best != ""
}

// digestClock parses a zero-padded "HH:MM", falling back to the default digest
// time for anything else.
func digestClock(s string) (hour, minute int) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		t, _ = time.Parse("15:04", intent.DefaultDigestTime)
	}
	return t.Hour(), t.Minute()
}

// queuedDigestItems reads the unflushed digest decisions, oldest first. A row
// whose stored candidate no longer parses still yields an item, carrying only
// what the columns say. ownerOnly leaves out all but the alerts the owner set, and those
// too once they are older than pendingDigestKeep: with the digest off none was ever sent.
func queuedDigestItems(ctx context.Context, tx *sql.Tx, ownerOnly bool, now time.Time) ([]Decision, error) {
	only, args := "", []any{}
	if ownerOnly {
		only = ` AND d.at_ms > ? AND ` + ownerMark + ` = 1`
		args = append(args, now.Add(-pendingDigestKeep).UnixMilli())
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT d.id, d.at_ms, d.reason, d.dedup_key, d.trigger_id, d.severity, d.candidate_json
		   FROM attention_digest_queue q
		   JOIN attention_decisions d ON d.id = q.decision_id
		  WHERE q.flushed_ms IS NULL AND d.delivered = 0 AND d.disposition = 'digest'`+only+`
		  ORDER BY q.enqueued_ms, q.decision_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("attention: read digest queue: %w", err)
	}
	var items []Decision
	for rows.Next() {
		var (
			id, reason, key, trig, js string
			atMs                      int64
			sev                       int
		)
		if err := rows.Scan(&id, &atMs, &reason, &key, &trig, &sev, &js); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("attention: read digest queue: %w", err)
		}
		c, ok := decodeCandidate(js)
		if !ok {
			c = proactive.Candidate{DedupKey: key, TriggerID: trig, Severity: proactive.Severity(sev)}
		}
		items = append(items, Decision{
			ID:          id,
			Disposition: proactive.DispDigest,
			Reason:      reason,
			Candidate:   c,
			At:          time.UnixMilli(atMs),
		})
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("attention: read digest queue: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("attention: read digest queue: %w", err)
	}
	return items, nil
}

// getMeta returns the attention_meta value for key, "" when absent.
func getMeta(ctx context.Context, q Queryer, key string) (string, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM attention_meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("attention: read meta %s: %w", key, err)
	}
	return v, nil
}

func setMeta(ctx context.Context, tx *sql.Tx, key, value string) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO attention_meta (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value); err != nil {
		return fmt.Errorf("attention: write meta %s: %w", key, err)
	}
	return nil
}

// ---- rendering -------------------------------------------------------------

// RenderDigest renders the items of a digest as a title and a body, without any
// I/O. Items are ranked by severity (highest first), then salience, then age
// (oldest first); the first maxDigestItems are shown, grouped by Subject in the
// order their best item ranks, and the rest are summarised as "and N more".
// Titles and subjects can carry text from outside the process, so each is
// reduced to one clean line here: a newline in a title never becomes a second
// item line. A line opens with the time the thing happened, in the zone of the
// item's At, and an item deferred from a message that could not be delivered
// (ReasonDeferred) ends with a "delayed" note. The message carries no footer; the
// one kind of item that needs the owner's answer, a memory suggestion, is
// rendered apart (see renderMemoryBlock).
func RenderDigest(items []Decision) (title, body string) {
	title, body, _ = renderDigest(items, false)
	return title, body
}

func renderDigest(items []Decision, thai bool) (title, body, sessionBody string) {
	return (&Digest{Items: items, Thai: thai}).render(proactive.DataView{})
}

// render is the title and body of the digest, plus the session form of the body. That is
// non-empty only when the digest carries a memory or reflection suggestion or the quote of
// a news item: the suggested fact and the quote are shown to the owner in the chat and are
// not kept in the session a model reads (SessionWithheld stands in for them), so that a
// fact nobody approved, and text from outside, is in no prompt. live is what is known
// of the data sources at this moment. With a zero Now no time is taken to be old.
func (dg *Digest) render(live proactive.DataView) (title, body, sessionBody string) {
	title, body, sessionBody, _ = dg.write(live)
	return title, body, sessionBody
}

// write is render, and what the agent may tell of the same digest in its own words.
func (dg *Digest) write(live proactive.DataView) (title, body, sessionBody string, w digestWords) {
	items, thai := dg.Items, dg.Thai
	if len(items) == 0 {
		return "", "", "", w
	}
	var memory, reflect, others []Decision
	for _, d := range items {
		switch {
		case isMemoryItem(d):
			memory = append(memory, d)
		case isReflectionItem(d):
			reflect = append(reflect, d)
		default:
			others = append(others, d)
		}
	}
	// What the title counts is what a reader sees: two notes about one source are one line.
	listed := len(memory) + min(len(reflect), maxDigestReflection)
	var quotedBody func(n int) string
	if len(others) > 0 {
		lines, more := digestLines(others, newKnownData(withItems(dg.Notices, others), live), thai, dg.Now)
		listed += more
		for _, l := range lines {
			listed += len(l.text)
		}
		w.quoted = rankQuotes(lines)
		body = bulletLines(lines, more, thai, 0)
		quotedBody = func(n int) string { return bulletLines(lines, more, thai, n) }
		w.facts, w.items = shortLines(lines, more, thai, dg.Now, 0), toldItems(lines)
		w.factsQuoting = func(n int) string { return shortLines(lines, more, thai, dg.Now, n) }
		if inOwnWords(others) {
			w.own = ownDigest(lines, more, thai, dg.Now, 0)
			w.ownQuoting = func(n int) string { return ownDigest(lines, more, thai, dg.Now, n) }
		}
	}
	if len(memory)+len(reflect) > 0 {
		// First, so that a body cut to the channel's length loses the end of the ordinary
		// items and never the end of a fact or a change the owner is about to approve.
		w.first = joinBlocks(renderMemoryBlock(memory, true), renderReflectionBlock(reflect, true))
		w.firstInSession = joinBlocks(renderMemoryBlock(memory, false), renderReflectionBlock(reflect, false), SessionWithheld)
		sessionBody = joinBlocks(w.firstInSession, body)
		body = joinBlocks(w.first, body)
	}
	if w.quoted > 0 {
		chat, n := fitQuotes(w.quoted, func(n int) string { return joinBlocks(w.first, quotedBody(n)) })
		if n > 0 {
			if sessionBody == "" {
				sessionBody = body
			}
			body, sessionBody = chat, joinBlocks(sessionBody, SessionWithheld)
		}
	}
	return digestTitle(listed, thai), body, sessionBody, w
}

// withItems is notices and those of items that are not among them.
func withItems(notices, items []Decision) []Decision {
	seen := map[string]bool{}
	for _, d := range notices {
		seen[d.ID] = true
	}
	out := append([]Decision(nil), notices...)
	for _, d := range items {
		if !seen[d.ID] || d.ID == "" {
			out = append(out, d)
		}
	}
	return out
}

// maxDigestMemory is how many memory suggestions a digest shows: each is answered with
// two buttons, and a message carries at most bus.MaxActions of them.
const maxDigestMemory = 4

// isMemoryItem reports whether d announces a memory suggestion, and has the fact to show.
func isMemoryItem(d Decision) bool {
	return strings.HasPrefix(d.Candidate.TriggerID, proactive.MemoryTriggerPrefix) && strings.TrimSpace(d.Candidate.Quote) != ""
}

// MemorySuggestion is a memory suggestion as a digest shows it: its proposal code and the
// fact, exactly as rendered.
type MemorySuggestion struct{ Code, Fact string }

// MemorySuggestions returns the suggestions a digest shows, in the order it shows them, so
// that a deliverer can attach buttons only where the stored proposal says what the owner
// was shown.
func MemorySuggestions(decisions []Decision) []MemorySuggestion {
	var out []MemorySuggestion
	for _, d := range rankedMemory(decisions) {
		out = append(out, MemorySuggestion{Code: memoryCode(d), Fact: memoryFact(d)})
	}
	return out
}

func memoryCode(d Decision) string {
	return oneLine(strings.TrimPrefix(d.Candidate.TriggerID, proactive.MemoryTriggerPrefix), 16)
}

// memorySource is who suggested the memory, on a line of its own that the fact (a "> "
// line) cannot imitate. The name is remote-authored, so it is flattened to one line again
// here; a candidate queued before the source was recorded says it is unknown.
func memorySource(d Decision) string {
	s := oneLine(d.Candidate.Source, 64)
	if s == "" {
		return "unknown"
	}
	return s
}

func memoryFact(d Decision) string { return oneLine(d.Candidate.Quote, proactive.MaxQuoteRunes) }

func rankedMemory(decisions []Decision) []Decision {
	var out []Decision
	for _, d := range decisions {
		if isMemoryItem(d) {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return ranksBefore(out[i], out[j]) })
	return out[:min(len(out), maxDigestMemory)]
}

// renderMemoryBlock lists the memory suggestions of a digest: the headline built by code,
// the fact as a quoted block, and how to answer. The fact is shown whole (it was cleaned
// to one line of at most MaxQuoteRunes when it was suggested, and is stored as shown), so
// that what the owner approves is exactly what is saved. withFacts=false is the session form.
func renderMemoryBlock(memory []Decision, withFacts bool) string {
	shown := rankedMemory(memory)
	if len(shown) == 0 {
		return ""
	}
	lines := []string{"Memory suggestions - saved only if you approve them:"}
	for _, d := range shown {
		lines = append(lines, "• "+oneLine(d.Candidate.Title, maxDigestLineRune))
		if withFacts {
			lines = append(lines, "  suggested by: "+memorySource(d), "  > "+memoryFact(d))
		}
		code := memoryCode(d)
		lines = append(lines, "  Save: /approve "+code+"   Discard: /reject "+code)
	}
	if extra := len(memory) - len(shown); extra > 0 {
		lines = append(lines, "and "+strconv.Itoa(extra)+" more memory suggestions, shown in a later digest")
	}
	return strings.Join(lines, "\n")
}

// maxDigestReflection is how many reflection suggestions a digest shows: the proposal
// bound, so every pending one is listed. Buttons go to as many as fit a message.
const maxDigestReflection = 5

// isReflectionItem reports whether d announces a change the nightly reflection suggests.
func isReflectionItem(d Decision) bool {
	return strings.HasPrefix(d.Candidate.TriggerID, proactive.ReflectionTriggerPrefix) && strings.TrimSpace(d.Candidate.Quote) != ""
}

// ReflectionSuggestion is a reflection suggestion as a digest shows it: the proposal code
// and the change, exactly as rendered.
type ReflectionSuggestion struct{ Code, Change string }

func rankedReflection(decisions []Decision) []Decision {
	var out []Decision
	for _, d := range decisions {
		if isReflectionItem(d) {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return ranksBefore(out[i], out[j]) })
	return out[:min(len(out), maxDigestReflection)]
}

func reflectionCode(d Decision) string {
	return oneLine(strings.TrimPrefix(d.Candidate.TriggerID, proactive.ReflectionTriggerPrefix), 16)
}

func reflectionChange(d Decision) string { return oneLine(d.Candidate.Quote, proactive.MaxQuoteRunes) }

// ReflectionSuggestions returns the suggestions a digest shows, in the order it shows
// them, so that a deliverer can attach buttons only where the stored proposal says what
// the owner was shown.
func ReflectionSuggestions(decisions []Decision) []ReflectionSuggestion {
	var out []ReflectionSuggestion
	for _, d := range rankedReflection(decisions) {
		out = append(out, ReflectionSuggestion{Code: reflectionCode(d), Change: reflectionChange(d)})
	}
	return out
}

// renderReflectionBlock lists the reflection suggestions of a digest: the headline and
// the change built by code, the model's reason under a "Why" label (prose, never parsed),
// and how to answer. withFacts=false is the session form: headlines only.
func renderReflectionBlock(reflect []Decision, withFacts bool) string {
	shown := rankedReflection(reflect)
	if len(shown) == 0 {
		return ""
	}
	lines := []string{"Suggested changes - made only if you approve them:"}
	for _, d := range shown {
		lines = append(lines, "• "+oneLine(d.Candidate.Title, maxDigestLineRune))
		if withFacts {
			lines = append(lines, "  > "+reflectionChange(d))
			if why, _ := d.Candidate.Evidence["why"].(string); strings.TrimSpace(why) != "" {
				lines = append(lines, "  Why: "+oneLine(why, 300))
			}
		}
		code := reflectionCode(d)
		lines = append(lines, "  Approve: /approve "+code+"   Discard: /reject "+code)
	}
	return strings.Join(lines, "\n")
}

// ranksBefore orders decisions by severity (high first), then the alerts the owner set, so
// that a list cut to its length does not lose them, then salience (high first), then time
// (old first), then ID, so that the order is total.
func ranksBefore(a, b Decision) bool {
	if a.Candidate.Severity != b.Candidate.Severity {
		return a.Candidate.Severity > b.Candidate.Severity
	}
	if a.Candidate.OwnerRequested != b.Candidate.OwnerRequested {
		return a.Candidate.OwnerRequested
	}
	if a.Candidate.Salience != b.Candidate.Salience {
		return a.Candidate.Salience > b.Candidate.Salience
	}
	if !a.At.Equal(b.At) {
		return a.At.Before(b.At)
	}
	return a.ID < b.ID
}

// oneLine reduces s to a single line of at most limit runes: control and
// invisible format characters (which include every line break) are dropped or
// turned into a space, runs of white space collapse, and a long line ends with an
// ellipsis. notify cleans text again before sending; this keeps a title from
// becoming more than one item line before it gets there.
func oneLine(s string, limit int) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	s = strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return strings.TrimRight(string([]rune(s)[:limit-1]), " ") + "…"
}
