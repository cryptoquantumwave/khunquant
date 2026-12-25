package sources

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
)

const (
	// PortfolioName is the portfolio source's name.
	PortfolioName = "portfolio"

	defaultSnapshotInterval = 15 * time.Minute
	// defaultPortfolioDelay keeps the first collection off the moment the gateway
	// starts, when the daily loss guard's sampler collects the same balances.
	defaultPortfolioDelay = 30 * time.Second
	maxPortfolioTimeout   = 5 * time.Minute
	maxPortfolioInterval  = time.Hour
	defaultKeepDays       = 30
	defaultPruneEvery     = 24 * time.Hour

	// maxPortfolioRows bounds the positions in one event; ByClass still covers all.
	maxPortfolioRows = 200

	// partialAfter is how many collections in a row an account must fail before it
	// is left out of a snapshot. One timeout must not move any baseline.
	partialAfter = 3

	// While an account is on its way to partialAfter the next collection comes
	// after retryEvery, so that the readable accounts are not blind for hours. At
	// most maxFastRetries such collections are made in retryWindow (or in one
	// interval, if longer), whatever the accounts do; after that the schedule is
	// the usual one. retryWindow is longer than the retries take, so that they
	// cannot renew their own allowance.
	retryEvery     = 5 * time.Minute
	maxFastRetries = 4
	retryWindow    = time.Hour
)

// PortfolioPosition is one holding in a PortfolioSnapshotPayload: the amount of one
// asset at one venue, summed over its wallets.
type PortfolioPosition struct {
	Asset  string  `json:"asset"`
	Source string  `json:"source"` // venue: "binance", "settrade", ...
	Class  string  `json:"class"`  // perception.AssetClass
	Value  float64 `json:"value"`  // in the payload's Quote
	Qty    float64 `json:"qty"`    // units of Asset
}

// PortfolioSnapshotPayload is the Payload of a perception.portfolio.snapshot event:
// a valuation of the configured accounts. An account that could not be read for
// partialAfter collections in a row is left out whole and named in MissingAccounts;
// before that the collection is discarded (see SourceHealthPayload).
//
// Unpriced lists assets that were held but could not be priced (a delisted or dust
// token): the values below EXCLUDE them. Two snapshots whose Unpriced sets differ
// must not be compared as a change in value, because the difference may be an asset
// entering or leaving the valuation and not the market. This source only carries the
// data; the consumers (the world model, the drawdown trigger) enforce the rule.
type PortfolioSnapshotPayload struct {
	SnapshotID int64     `json:"snapshot_id,omitempty"` // 0 when the snapshot could not be saved
	TakenAt    time.Time `json:"taken_at"`
	// Quote is the currency of every value below: USDT, which is counted 1:1 as USD.
	Quote         string  `json:"quote"`
	TotalValueUSD float64 `json:"total_value_usd"`
	// ByClass is the value of each asset class, over all positions.
	ByClass map[string]float64 `json:"by_class"`
	// Positions are the largest holdings, by value, at most 200.
	Positions []PortfolioPosition `json:"positions"`
	Truncated bool                `json:"truncated,omitempty"`
	// Unpriced is sorted, entries are "exchange/account:ASSET", and it is the same
	// list the saved snapshot's note records (snapshot.UnpricedFromNote), bounded
	// to snapshot.MaxUnpriced; UnpricedTruncated says more were left out.
	Unpriced          []string `json:"unpriced,omitempty"`
	UnpricedTruncated bool     `json:"unpriced_truncated,omitempty"`
	// MissingAccounts is sorted, entries are "exchange/account": the accounts that
	// could not be read, whose holdings are not in any figure above. Snapshots that
	// differ in it must not be compared, as with Unpriced.
	MissingAccounts []string `json:"missing_accounts,omitempty"`
	// MissingClasses says why each missing account could not be read.
	MissingClasses map[string]perception.FailureClass `json:"missing_classes,omitempty"`
	// ReadAccounts are the accounts that were read, empty ones included: an account
	// that stops being missing has come back only if it is here.
	ReadAccounts []string `json:"read_accounts,omitempty"`
}

// PortfolioCollector is snapshot.CollectFromExchanges, as a seam.
type PortfolioCollector func(ctx context.Context, cfg *config.Config, opts snapshot.CollectOptions) (*snapshot.CollectResult, error)

// PortfolioStore is the part of snapshot.Store the source writes through.
type PortfolioStore interface {
	SaveAutoSnapshot(ctx context.Context, snap *snapshot.Snapshot) (int64, error)
	PruneAuto(ctx context.Context, keepDays int) (int, error)
}

// PortfolioOptions configures a Portfolio source. Zero values take the defaults.
type PortfolioOptions struct {
	Cfg     *config.Config
	Collect PortfolioCollector // default snapshot.CollectFromExchanges
	Store   PortfolioStore
	Clock   perception.Clock // default the wall clock

	Interval     time.Duration // default 15 minutes
	InitialDelay time.Duration // default 30 seconds; negative: none
	Timeout      time.Duration // one collection; default 2/3 of Interval, at most 5 minutes
	KeepDays     int           // default 30
	PruneEvery   time.Duration // default 24 hours
}

// PortfolioStats are the source's counters since it was built.
type PortfolioStats struct {
	Cycles  uint64 // collections attempted
	Saved   uint64 // snapshots saved
	Partial uint64 // collections with a failed account: discarded or left out, a degraded signal sent
	Failed  uint64 // collections that failed outright, or whose snapshot could not be saved
	Dropped uint64 // snapshots dropped for a non-finite or negative number
	Pruned  uint64 // automatic snapshots deleted

	WithUnpriced uint64 // snapshots saved and emitted although some assets could not be priced
}

// Portfolio takes a portfolio snapshot on a schedule, saves it (labelled auto) and
// emits it.
//
// It reads: balances and prices through snapshot.CollectFromExchanges, the same
// call take_snapshot makes, and so it asks nothing of an account that take_snapshot
// would not (that call applies no permission scope). It writes only the snapshot
// store. It does not feed the daily loss guard: the guard's own sampler does, on
// its own cadence, and a 15-minute source in its place would let samples go stale
// and refuse orders.
//
// Every request this source makes is a balance or price read; none is an order.
type Portfolio struct {
	cfg      *config.Config
	collect  PortfolioCollector
	store    PortfolioStore
	clock    perception.Clock
	interval time.Duration
	delay    time.Duration
	timeout  time.Duration
	keepDays int
	pruneGap time.Duration

	health healthTracker

	// run is held (capacity one) for the whole of a collection, so that Start's
	// loop and a Reconcile never collect at once: two collections would read every
	// account twice and save two automatic snapshots. It is a channel and not a
	// mutex so that a Reconcile that waits can be given up by its context. The
	// three fields below are touched only while it is held.
	run      chan struct{}
	inflight perception.InFlight
	lastPrun time.Time // when the old snapshots were last pruned
	// lastDone and lastErr are when the last collection that was not cut short
	// ended, and what it returned.
	lastDone time.Time
	lastErr  error

	cycles, saved, partial, failed, dropped, pruned, withUnpriced atomic.Uint64

	lastUnpriced string // the unpriced list of the last snapshot, to log a change once (run held)
	// failures counts, per account, the collections in a row in which it could not
	// be read (run held). A restart starts again from none.
	failures map[string]int
	// retrySoon says the last collection was discarded only because an account has
	// not yet failed partialAfter times. retriesFrom and retries count the fast
	// retries against maxFastRetries. All are touched with run held.
	retrySoon   bool
	retriesFrom time.Time
	retries     int
}

// reconcileReuse is how recent the last collection may be for Reconcile to return
// its result instead of collecting again: a Reconcile that found a collection in
// flight waits for it, and one that comes soon after another is not a reason to
// read every account a second time and save a second snapshot.
const reconcileReuse = 60 * time.Second

// NewPortfolio builds the source. Store may be nil, in which case snapshots are
// emitted and not saved.
func NewPortfolio(o PortfolioOptions) *Portfolio {
	p := &Portfolio{
		cfg: o.Cfg, collect: o.Collect, store: o.Store, clock: o.Clock,
		interval: o.Interval, delay: o.InitialDelay, timeout: o.Timeout,
		keepDays: o.KeepDays, pruneGap: o.PruneEvery,
		run: make(chan struct{}, 1),
	}
	if p.collect == nil {
		p.collect = snapshot.CollectFromExchanges
	}
	if p.clock == nil {
		p.clock = perception.RealClock{}
	}
	if p.interval <= 0 {
		p.interval = defaultSnapshotInterval
	}
	switch {
	case p.delay == 0:
		p.delay = defaultPortfolioDelay
	case p.delay < 0:
		p.delay = 0
	}
	if p.timeout <= 0 {
		p.timeout = min(p.interval*2/3, maxPortfolioTimeout)
	}
	if p.keepDays <= 0 {
		p.keepDays = defaultKeepDays
	}
	if p.pruneGap <= 0 {
		p.pruneGap = defaultPruneEvery
	}
	p.health.expected = p.interval
	return p
}

// Name is "portfolio".
func (p *Portfolio) Name() string { return PortfolioName }

// Health reports the failure streak and the last failure. A failure's text is a
// fixed description plus account names.
func (p *Portfolio) Health() perception.SourceHealth { return p.health.report() }

// Stats returns the counters.
func (p *Portfolio) Stats() PortfolioStats {
	return PortfolioStats{
		Cycles: p.cycles.Load(), Saved: p.saved.Load(), Partial: p.partial.Load(),
		Failed: p.failed.Load(), Dropped: p.dropped.Load(), Pruned: p.pruned.Load(),
		WithUnpriced: p.withUnpriced.Load(),
	}
}

// Start collects after the initial delay and then every Interval (longer after
// failures: doubled, at most one hour) until ctx is done. A panic is the Manager's
// to recover.
func (p *Portfolio) Start(ctx context.Context, out perception.Emitter) error {
	if p.delay > 0 {
		select {
		case <-p.clock.After(p.delay):
		case <-ctx.Done():
			return nil
		}
	}
	for {
		wait := p.cycle(ctx, out)
		select {
		case <-p.clock.After(wait):
		case <-ctx.Done():
			return nil
		}
	}
}

// Reconcile collects once now, unless a collection ended less than reconcileReuse
// ago (the schedule's, or another Reconcile's): then it returns that one's result.
// If a collection is in flight it waits for it first, and gives up if ctx ends.
func (p *Portfolio) Reconcile(ctx context.Context, out perception.Emitter) error {
	select {
	case p.run <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-p.run }()
	if !p.lastDone.IsZero() {
		if age := p.clock.Now().Sub(p.lastDone); age >= 0 && age < reconcileReuse {
			return p.lastErr
		}
	}
	return p.collectLocked(ctx, out)
}

// wait is the delay to the next collection: the interval, doubled for each of the
// first two consecutive failures, never above an hour.
func (p *Portfolio) wait() time.Duration {
	n := min(p.health.streak(), 2)
	return min(p.interval<<n, max(maxPortfolioInterval, p.interval))
}

// nextWait is wait, or retryEvery while a failing account is still being counted
// and the fast retries are not spent. The caller holds p.run.
func (p *Portfolio) nextWait() time.Duration {
	if !p.retrySoon {
		return p.wait()
	}
	if now := p.clock.Now(); p.retriesFrom.IsZero() || now.Sub(p.retriesFrom) >= max(p.interval, retryWindow) {
		p.retriesFrom, p.retries = now, 0
	}
	if p.retries >= maxFastRetries {
		return p.wait()
	}
	p.retries++
	return min(p.interval, retryEvery)
}

func (p *Portfolio) fail(msg string) error {
	p.failed.Add(1)
	p.health.fail(p.clock.Now(), msg)
	return fmt.Errorf("portfolio: %s", msg)
}

// Idle is true when no collection is running (perception.Idler). The next scheduled
// collection is a timer, not busy.
func (p *Portfolio) Idle() bool { return p.inflight.Idle() }

// cycle runs one collection of the schedule, after any collection in flight, and
// returns how long to wait for the next.
func (p *Portfolio) cycle(ctx context.Context, out perception.Emitter) time.Duration {
	select {
	case p.run <- struct{}{}:
	case <-ctx.Done():
		return p.interval // stopping
	}
	defer func() { <-p.run }()
	_ = p.collectLocked(ctx, out) // recorded in health and lastErr
	return p.nextWait()
}

// collectLocked runs one collection and remembers how it ended. The caller holds
// p.run.
func (p *Portfolio) collectLocked(ctx context.Context, out perception.Emitter) error {
	defer p.inflight.Enter()()
	err := p.collectOnce(ctx, out)
	if ctx.Err() == nil {
		p.lastDone, p.lastErr = p.clock.Now(), err
	}
	return err
}

// collectOnce is the collection itself. The caller holds p.run.
func (p *Portfolio) collectOnce(ctx context.Context, out perception.Emitter) error {
	p.cycles.Add(1)
	p.retrySoon = false
	defer p.pruneIfDue(ctx)

	cctx, cancel := context.WithTimeout(ctx, p.timeout)
	res, err := p.collect(cctx, p.cfg, snapshot.CollectOptions{
		Quote: "USDT", Label: snapshot.LabelAuto, LastPriceFallback: true,
	})
	cancel()
	if ctx.Err() != nil {
		return nil // stopping: whatever came back may be cut short, and is not reported
	}
	if err != nil {
		logger.WarnCF("perception", "Portfolio snapshot failed", map[string]any{"error": err.Error()})
		return p.fail("collection failed")
	}
	if res == nil || res.Snapshot == nil {
		return p.fail("collection returned no snapshot")
	}

	// A total that leaves an account out reads as a loss, so a collection with a
	// failed account is discarded until that account has failed partialAfter times
	// in a row; then it is left out whole and the snapshot names it. An asset that
	// could not be PRICED is another matter when it is the only problem: a dust or
	// delisted token would otherwise suppress every snapshot of an account for
	// good. Then the snapshot is saved and emitted, with the unpriced assets listed
	// and left out of the values.
	missing, ok := p.leaveOut(res)
	if !ok {
		return p.degraded(out, res)
	}
	read := readAccounts(res, missing)
	var classes map[string]perception.FailureClass
	if len(missing) > 0 {
		p.partial.Add(1)
		logFailedAccounts(res)
		classes = classesOf(res, missing)
		res = withoutAccounts(res, missing)
	}

	payload, ok := p.payload(res)
	if !ok {
		p.dropped.Add(1)
		logger.WarnCF("perception", "Portfolio snapshot dropped: it holds a non-finite or negative number", nil)
		return p.fail("snapshot dropped: bad number")
	}

	// The lists travel with the saved row (in its note) and in the event.
	shown := make([]string, len(missing))
	for i, m := range missing {
		shown[i] = perception.DisplayAccountKey(m)
	}
	note := snapshot.AutoNoteFor(res.Unpriced(), shown)
	payload.MissingAccounts = missing
	payload.MissingClasses = classes
	payload.ReadAccounts = read
	payload.Unpriced = snapshot.UnpricedFromNote(note)
	payload.UnpricedTruncated = len(res.Unpriced()) > len(payload.Unpriced)
	p.noteUnpriced(payload.Unpriced)

	var saveErr error
	if p.store != nil {
		snap := res.Snapshot
		snap.Note = note
		if id, err := p.store.SaveAutoSnapshot(ctx, snap); err != nil {
			saveErr = err
			logger.WarnCF("perception", "Automatic portfolio snapshot not saved", map[string]any{"error": err.Error()})
		} else {
			payload.SnapshotID = id
			p.saved.Add(1)
		}
	}

	out.Emit(events.Event{
		Kind:     events.KindPerceptionPortfolioSnapshot,
		Time:     p.clock.Now(),
		Source:   events.Source{Component: "perception", Name: PortfolioName},
		Severity: events.SeverityInfo,
		Payload:  payload,
		Attrs:    map[string]any{"subject": PortfolioName},
		Trust:    events.TrustPtr(proactive.TrustExchange),
	})
	// After the snapshot, and with Emit so that it cannot overtake it: the report
	// is about accounts that the snapshot has already said are missing.
	if len(missing) > 0 {
		out.Emit(p.degradedEvent(SourceHealthPayload{
			Reason:         "accounts that cannot be read are left out of the portfolio snapshot",
			FailedAccounts: missing, FailureClasses: classes,
		}))
	}
	if saveErr != nil {
		return p.fail("snapshot not saved")
	}
	p.health.ok()
	return nil
}

// noteUnpriced counts a snapshot with unpriced assets and logs the list when it
// changes.
func (p *Portfolio) noteUnpriced(list []string) {
	key := strings.Join(list, ",")
	if len(list) > 0 {
		p.withUnpriced.Add(1)
	}
	if key == p.lastUnpriced {
		return
	}
	p.lastUnpriced = key
	logger.InfoCF("perception", "Portfolio snapshot values exclude assets that could not be priced",
		map[string]any{"count": len(list), "assets": key})
}

// leaveOut counts the accounts that failed and says which of them to leave out of
// the snapshot. ok is false when the collection has to be discarded: an account
// has not failed often enough yet, no account could be read, or an error cannot be
// tied to an account. Both are empty and true when nothing but unpriced assets is
// wrong.
func (p *Portfolio) leaveOut(res *snapshot.CollectResult) (missing []string, ok bool) {
	failed, attributed := res.UnreadAccounts()
	if !attributed {
		return nil, false
	}
	counts := make(map[string]int, len(failed))
	ready := true
	for _, label := range failed {
		counts[label] = p.failures[label] + 1
		ready = ready && counts[label] >= partialAfter
	}
	p.failures = counts
	if len(failed) == 0 {
		return nil, len(res.Errors) == 0 || res.OnlyUnpricedErrors()
	}
	if !anyReadable(res, counts) {
		return nil, false
	}
	if !ready {
		p.retrySoon = true
		return nil, false
	}
	return failed, true
}

// anyReadable reports whether the collection holds an account that did not fail; an
// empty one counts.
func anyReadable(res *snapshot.CollectResult, failed map[string]int) bool {
	good := func(label string) bool { _, bad := failed[label]; return !bad }
	for label := range res.AccountTotals {
		if good(label) {
			return true
		}
	}
	for label := range res.UnpricedByAccount {
		if good(label) {
			return true
		}
	}
	for _, pos := range res.Snapshot.Positions {
		if good(positionAccount(pos)) {
			return true
		}
	}
	return false
}

// positionAccount is the collector's "exchange/account" label of a position.
func positionAccount(p snapshot.Position) string {
	if p.Account == "" {
		return p.Source
	}
	return p.Source + "/" + p.Account
}

// withoutAccounts is res without anything of the given accounts: their positions
// and unpriced assets go, and the total is that of the positions that stay, at the
// collector's own rates.
func withoutAccounts(res *snapshot.CollectResult, accounts []string) *snapshot.CollectResult {
	snap := *res.Snapshot
	snap.Positions, snap.TotalValue = nil, 0
	for _, pos := range res.Snapshot.Positions {
		if slices.Contains(accounts, positionAccount(pos)) {
			continue
		}
		snap.Positions = append(snap.Positions, pos)
		if pos.Value > 0 {
			// A position with no rate belongs to a failed account, which is left out;
			// payload() refuses one that is not.
			snap.TotalValue += pos.Value * res.QuoteRates[pos.Quote]
		}
	}
	out := &snapshot.CollectResult{Snapshot: &snap, QuoteRates: res.QuoteRates}
	for label, assets := range res.UnpricedByAccount {
		if !slices.Contains(accounts, label) {
			if out.UnpricedByAccount == nil {
				out.UnpricedByAccount = map[string][]string{}
			}
			out.UnpricedByAccount[label] = assets
		}
	}
	return out
}

// logFailedAccounts writes the exchange's messages to the log, as the loss guard's
// do; they go nowhere else. It returns the accounts that could not be read. An account
// whose only problem is unpriced assets was read, and is not one of them.
func logFailedAccounts(res *snapshot.CollectResult) []string {
	failed, _ := res.UnreadAccounts()
	for _, label := range failed {
		if msg, ok := res.ErrorsByAccount[label]; ok {
			logger.WarnCF("perception", "Portfolio snapshot: account failed", map[string]any{"account": label, "error": msg})
		}
		if msg, ok := res.WalletErrorsByAccount[label]; ok {
			logger.WarnCF("perception", "Portfolio snapshot: wallet failed", map[string]any{"account": label, "error": msg})
		}
	}
	return failed
}

// readAccounts lists, sorted, the accounts of a collection that are not in missing
// and were read.
func readAccounts(res *snapshot.CollectResult, missing []string) []string {
	var out []string
	for label := range res.AccountTotals {
		out = append(out, label)
	}
	for label := range res.UnpricedByAccount {
		out = append(out, label)
	}
	out = slices.DeleteFunc(out, func(l string) bool { return slices.Contains(missing, l) })
	slices.Sort(out)
	return slices.Compact(out)
}

// classesOf is why each of the given accounts could not be read.
func classesOf(res *snapshot.CollectResult, accounts []string) map[string]perception.FailureClass {
	all := res.FailureClasses()
	out := make(map[string]perception.FailureClass, len(accounts))
	for _, a := range accounts {
		if c, ok := all[a]; ok {
			out[a] = c
		}
	}
	return out
}

// degradedEvent reports accounts that could not be read: their names, the class of
// each failure and a fixed reason, no exchange text.
func (p *Portfolio) degradedEvent(payload SourceHealthPayload) events.Event {
	payload.Source, payload.State = PortfolioName, "degraded"
	return events.Event{
		Kind:     events.KindPerceptionSourceHealth,
		Time:     p.clock.Now(),
		Source:   events.Source{Component: "perception", Name: PortfolioName},
		Severity: events.SeverityWarn,
		Payload:  payload,
		Attrs:    map[string]any{"subject": PortfolioName},
		Trust:    events.TrustPtr(proactive.TrustSystem),
	}
}

// degraded discards a collection with a failed account and reports it.
func (p *Portfolio) degraded(out perception.Emitter, res *snapshot.CollectResult) error {
	p.partial.Add(1)
	failed := logFailedAccounts(res)
	out.EmitLatest(p.degradedEvent(SourceHealthPayload{
		Reason:         "partial portfolio snapshot discarded; the previous baseline stands",
		FailedAccounts: failed, FailureClasses: classesOf(res, failed),
		// Set when the collection was discarded only for an account still being counted.
		SomeRead: p.retrySoon,
	}))
	p.health.fail(p.clock.Now(), fmt.Sprintf("partial snapshot: %d account(s) failed %v", len(failed), failed))
	return fmt.Errorf("portfolio: partial snapshot, accounts failed: %v", failed)
}

// payload builds the event from a complete collection. ok is false when any number
// in it is non-finite or negative.
func (p *Portfolio) payload(res *snapshot.CollectResult) (PortfolioSnapshotPayload, bool) {
	snap := res.Snapshot
	if !nonNegative(snap.TotalValue) {
		return PortfolioSnapshotPayload{}, false
	}
	type key struct{ source, asset, class string }
	agg := map[key]*PortfolioPosition{}
	byClass := map[string]float64{}
	for _, pos := range snap.Positions {
		if !nonNegative(pos.Quantity) || !nonNegative(pos.Price) || !nonNegative(pos.Value) {
			return PortfolioSnapshotPayload{}, false
		}
		if pos.Value == 0 {
			continue // not valued (and not in the total)
		}
		rate, known := res.QuoteRates[pos.Quote]
		if !known || !finite(rate) || rate <= 0 {
			return PortfolioSnapshotPayload{}, false
		}
		value := pos.Value * rate
		if !nonNegative(value) {
			return PortfolioSnapshotPayload{}, false
		}
		class := string(perception.ClassifyPosition(pos.Source, pos.Category, pos.Asset))
		k := key{pos.Source, pos.Asset, class}
		row := agg[k]
		if row == nil {
			row = &PortfolioPosition{Asset: pos.Asset, Source: pos.Source, Class: class}
			agg[k] = row
		}
		row.Value += value
		row.Qty += pos.Quantity
		byClass[class] += value
	}
	rows := make([]PortfolioPosition, 0, len(agg))
	for _, r := range agg {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Value != rows[j].Value {
			return rows[i].Value > rows[j].Value
		}
		if rows[i].Source != rows[j].Source {
			return rows[i].Source < rows[j].Source
		}
		return rows[i].Asset < rows[j].Asset
	})
	out := PortfolioSnapshotPayload{
		TakenAt: snap.TakenAt, Quote: snap.Quote, TotalValueUSD: snap.TotalValue, ByClass: byClass,
	}
	if len(rows) > maxPortfolioRows {
		rows, out.Truncated = rows[:maxPortfolioRows], true
	}
	out.Positions = rows
	return out, true
}

// pruneIfDue deletes old automatic snapshots, at most once per PruneEvery.
func (p *Portfolio) pruneIfDue(ctx context.Context) {
	if p.store == nil || ctx.Err() != nil {
		return
	}
	now := p.clock.Now()
	if !p.lastPrun.IsZero() && now.Sub(p.lastPrun) < p.pruneGap {
		return
	}
	p.lastPrun = now
	n, err := p.store.PruneAuto(ctx, p.keepDays)
	if err != nil {
		logger.WarnCF("perception", "Pruning automatic snapshots failed", map[string]any{"error": err.Error()})
		return
	}
	p.pruned.Add(uint64(n))
	if n > 0 {
		logger.InfoCF("perception", "Pruned old automatic snapshots", map[string]any{"deleted": n, "keep_days": p.keepDays})
	}
}
