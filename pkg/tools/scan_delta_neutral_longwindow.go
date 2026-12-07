package tools

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
	"golang.org/x/sync/errgroup"

	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// Long-window ranking for the delta-neutral scan: trailing 3-month and 6-month
// average funding APR (and, where earn history exists, earn and combined APY) for
// many pairs in one call. Every figure is a mean over rows the exchange actually
// returned; a window the history does not reach is shown as '-', never as a shorter
// window relabelled and never extrapolated.

// longWindow is one trailing window of the long-window table.
type longWindow struct {
	label string // column label, e.g. "3M"
	days  int
}

var longWindows = [2]longWindow{{"3M", 90}, {"6M", 180}}

// The coverage rule (a window is shown only if the history reaches back over it) and the
// per-exchange history depth are shared with the summary tool and the monitor:
// deltaneutral.HistoryCovers, FundingWindowMeanCovered and KnownFundingHistoryDays. The depth
// is used here only to avoid fetches that cannot cover a window the table is sorted by.

const (
	// longEarnShortlist bounds how many rows a combined_apy_3m/6m sort fetches earn
	// history for (OKX earn history is hourly: about 22 requests per asset for 3M).
	longEarnShortlist = 20
	// longEarnDisplayCap bounds the earn-history fetches made only to fill displayed rows.
	longEarnDisplayCap = 40
	// stabilityDays is how far back the default stability stage reads: its longest window
	// (30d) plus a margin.
	stabilityDays = 33
)

// stabilityHistoryLimit is the row limit of the default stability stage: stabilityDays of
// rows at the row's funding cadence. Binance serves 500 rows a page when there is no
// startTime, so this is one request per symbol at 8h (99 rows) and 4h (198), two at 1h (792),
// where a limit sized for the 6M stage would double the requests of every default scan
// against Binance's shared 500 per 5 minutes per IP limit.
func stabilityHistoryLimit(r *opportunityRow) int {
	ppd := r.fundingPeriodsPerDay
	if ppd <= 0 {
		ppd = 3
	}
	return int(math.Ceil(stabilityDays * ppd))
}

// longSortSpec reports whether sortBy is a long-window sort, and which window it ranks
// on (index into longWindows) and whether it ranks on funding + earn.
func longSortSpec(sortBy string) (win int, combined, ok bool) {
	switch sortBy {
	case "apr_3m":
		return 0, false, true
	case "apr_6m":
		return 1, false, true
	case "combined_apy_3m":
		return 0, true, true
	case "combined_apy_6m":
		return 1, true, true
	}
	return 0, false, false
}

// ---- funding-history cache ---------------------------------------------------

// fundingHistoryTTL matches the earn-rate-history TTL: funding history moves one row
// per funding interval, so a follow-up question inside half an hour must not refetch.
const fundingHistoryTTL = broker.EarnRateHistoryTTL

const maxCachedFundingHistories = 256

type fundingHistoryEntry struct {
	rows  []ccxt.FundingRateHistory
	limit int // the row limit the fetch asked for
	at    time.Time
}

// fundingHistoryCache is a small TTL cache of public funding-rate history, owned by one
// scan tool. An entry serves a request for the same or a smaller limit: a fetch that
// asked for N rows returned either N or everything the exchange has.
type fundingHistoryCache struct {
	mu  sync.Mutex
	m   map[string]fundingHistoryEntry
	now func() time.Time
}

func newFundingHistoryCache() *fundingHistoryCache {
	return &fundingHistoryCache{m: map[string]fundingHistoryEntry{}, now: time.Now}
}

func (c *fundingHistoryCache) get(key string, limit int) ([]ccxt.FundingRateHistory, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	if !ok || c.now().Sub(e.at) >= fundingHistoryTTL || e.limit < limit {
		return nil, false
	}
	return e.rows, true
}

func (c *fundingHistoryCache) put(key string, limit int, rows []ccxt.FundingRateHistory) {
	// Keep only what the scan reads (time and rate): the raw rows carry the exchange's
	// whole payload.
	slim := make([]ccxt.FundingRateHistory, 0, len(rows))
	for _, r := range rows {
		if r.Timestamp == nil || r.FundingRate == nil {
			continue
		}
		slim = append(slim, ccxt.FundingRateHistory{Timestamp: r.Timestamp, FundingRate: r.FundingRate})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.m[key]; !exists && len(c.m) >= maxCachedFundingHistories {
		oldest, oldestAt := "", c.now()
		for k, v := range c.m {
			if oldest == "" || v.at.Before(oldestAt) {
				oldest, oldestAt = k, v.at
			}
		}
		delete(c.m, oldest)
	}
	c.m[key] = fundingHistoryEntry{rows: slim, limit: limit, at: c.now()}
}

// fundingHistory returns the funding history of one symbol, from the cache when a fresh
// entry covers limit, else from the exchange (and then cached). Errors are not cached.
func (t *ScanDeltaNeutralOpportunitiesTool) fundingHistory(ctx context.Context, fp broker.FuturesProvider, exchange, account, symbol string, limit int) ([]ccxt.FundingRateHistory, error) {
	key := exchange + "|" + account + "|" + symbol
	if rows, ok := t.hist.get(key, limit); ok {
		return rows, nil
	}
	rows, err := fp.FetchPublicFundingRateHistory(ctx, symbol, nil, limit)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 {
		t.hist.put(key, limit, rows)
	}
	return rows, nil
}

// ---- window computation ------------------------------------------------------

// longHistoryLimit is the row limit that reaches 6 months back at the row's funding
// cadence (or as far as the exchange keeps history), and no more. A cached entry serves a
// smaller request, so a long-window scan after a default one refetches.
func longHistoryLimit(r *opportunityRow) int {
	days := longWindows[1].days
	if d := deltaneutral.KnownFundingHistoryDays[r.exchange]; d > 0 && d < days {
		days = d
	}
	ppd := r.fundingPeriodsPerDay
	if ppd <= 0 {
		ppd = 3
	}
	n := int(math.Ceil(float64(days)*ppd)) + int(3*ppd)
	return n
}

// applyFundingWindows fills the row's 3M/6M funding APR from its history. A window
// the history does not reach stays nil.
func applyFundingWindows(r *opportunityRow, history []ccxt.FundingRateHistory, limit int, now time.Time) {
	r.histFetched = true
	// A fetch that returned as many rows as it asked for was ended by the limit, not by the
	// listing: all it says about the symbol's age is that it is at least this old.
	r.histLimited = limit > 0 && len(history) >= limit
	oldest := deltaneutral.OldestFundingRow(history)
	if oldest == 0 {
		return
	}
	r.histDays = int(now.Sub(time.UnixMilli(oldest)).Hours() / 24)
	for i, w := range longWindows {
		mean, _, ok := deltaneutral.FundingWindowMeanCovered(history, time.Duration(w.days)*24*time.Hour, now)
		if !ok {
			continue
		}
		apr := deltaneutral.AnnualizeFundingRatePct(mean, r.interval)
		r.lw[i].apr = &apr
	}
}

// applyEarnWindows fills the row's earn 3M/6M means and the combined figures from its
// earn-rate history. A window the history does not reach stays nil; combined needs both.
func applyEarnWindows(r *opportunityRow, points []broker.EarnRatePoint, now time.Time) {
	var oldest int64
	for _, p := range points {
		if oldest == 0 || p.Timestamp < oldest {
			oldest = p.Timestamp
		}
	}
	for i, w := range longWindows {
		dur := time.Duration(w.days) * 24 * time.Hour
		if !deltaneutral.HistoryCovers(oldest, dur, now) {
			continue
		}
		mean, n := earnWindowMeanPct(points, dur, now)
		if n == 0 {
			continue
		}
		e := mean
		r.lw[i].earn = &e
		if r.lw[i].apr != nil {
			c := *r.lw[i].apr + e
			r.lw[i].combined = &c
		}
	}
}

// ---- stages ------------------------------------------------------------------

// fetchLongHistory fetches (cache first) the funding history of the rows at idx, four at
// a time, and fills their windows.
func (t *ScanDeltaNeutralOpportunitiesTool) fetchLongHistory(ctx context.Context, rows []opportunityRow, idx []int, provHandles map[string]broker.FuturesProvider, account string, now time.Time) {
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(4)
	var mu sync.Mutex
	for _, i := range idx {
		fp := provHandles[rows[i].exchange]
		if fp == nil || rows[i].histFetched {
			continue
		}
		eg.Go(func() error {
			limit := longHistoryLimit(&rows[i])
			history, err := t.fundingHistory(egCtx, fp, rows[i].exchange, account, rows[i].symbol, limit)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || len(history) == 0 {
				rows[i].histFetched = true
				return nil
			}
			applyFundingWindows(&rows[i], history, limit, now)
			return nil
		})
	}
	_ = eg.Wait() // partial failures leave the window as '-'
}

// fetchLongEarn fetches earn-rate history for the rows at idx that have a savings product
// and at least one funding window, four at a time, and fills their earn/combined windows.
// staking-defi products have no rate history, so their long windows stay '-'.
func (t *ScanDeltaNeutralOpportunitiesTool) fetchLongEarn(ctx context.Context, rows []opportunityRow, idx []int, account string, now time.Time) (failed int) {
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(4)
	var mu sync.Mutex
	for _, i := range idx {
		r := &rows[i]
		if r.earnProductID == "" || r.earnProductType == "staking-defi" || r.earnHistFetched {
			continue
		}
		need := 0
		for k, w := range longWindows {
			if r.lw[k].apr != nil {
				need = w.days
			}
		}
		if need == 0 {
			continue
		}
		ep, err := earnProvider(egCtx, t.cfg, r.exchange, account)
		if err != nil {
			continue
		}
		since := now.Add(-time.Duration(need+2) * 24 * time.Hour).UnixMilli()
		productID, asset := r.earnProductID, r.asset
		r.earnHistFetched = true
		eg.Go(func() error {
			points, err := ep.FetchFlexibleEarnRateHistory(egCtx, productID, asset, &since, 9000)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || len(points) == 0 {
				failed++
				return nil
			}
			applyEarnWindows(r, points, now)
			return nil
		})
	}
	_ = eg.Wait()
	return failed
}

// longWindowScan is the long-window path of Execute: it replaces the 7d/14d/30d stages.
// opportunities already carry funding, earn products and combinedApy; rows are tagged
// with their exchange and a handle in provHandles.
func (t *ScanDeltaNeutralOpportunitiesTool) longWindowScan(
	ctx context.Context,
	opportunities []opportunityRow,
	provHandles map[string]broker.FuturesProvider,
	account string,
	sortBy, sortOrder string,
	limitResults int,
	includeEarn bool,
	scanProviders, providerErrs, earnErrs []string,
) string {
	now := time.Now()
	winIdx, combinedSort, _ := longSortSpec(sortBy)
	winDays := longWindows[winIdx].days

	// Sorting needs the window for every candidate (bounded), most-capitalised first.
	sort.SliceStable(opportunities, func(i, j int) bool { return opportunities[i].rank < opportunities[j].rank })
	var fetchIdx []int
	for i := range opportunities {
		if len(fetchIdx) >= maxStabilityFetch {
			break
		}
		// An exchange that cannot reach the sorted window gets no up-front fetch: its rows
		// sink to the bottom whatever their history says. They are fetched below only if
		// they end up displayed.
		if d := deltaneutral.KnownFundingHistoryDays[opportunities[i].exchange]; d > 0 && d < winDays {
			continue
		}
		fetchIdx = append(fetchIdx, i)
	}
	t.fetchLongHistory(ctx, opportunities, fetchIdx, provHandles, account, now)

	// Earn history: for a combined sort, for the best candidates by funding magnitude in
	// the window (earn history is costly on OKX); otherwise only for displayed rows.
	earnFailed := 0
	if includeEarn && combinedSort {
		cands := make([]int, 0, len(opportunities))
		for i := range opportunities {
			if opportunities[i].lw[winIdx].apr != nil {
				cands = append(cands, i)
			}
		}
		sort.SliceStable(cands, func(a, b int) bool {
			return math.Abs(*opportunities[cands[a]].lw[winIdx].apr) > math.Abs(*opportunities[cands[b]].lw[winIdx].apr)
		})
		var short []int
		for _, i := range cands {
			if opportunities[i].earnProductID == "" || opportunities[i].earnProductType == "staking-defi" {
				continue
			}
			if short = append(short, i); len(short) >= longEarnShortlist {
				break
			}
		}
		earnFailed += t.fetchLongEarn(ctx, opportunities, short, account, now)
	}

	sortOpportunities(opportunities, sortBy, sortOrder)

	// Displayed rows still lacking data (deferred exchange, or earn for a funding sort).
	shown := limitResults
	if shown > len(opportunities) {
		shown = len(opportunities)
	}
	var missing []int
	for i := 0; i < shown; i++ {
		if !opportunities[i].histFetched {
			missing = append(missing, i)
		}
	}
	if len(missing) > 0 {
		t.fetchLongHistory(ctx, opportunities, missing, provHandles, account, now)
	}
	if includeEarn {
		var disp []int
		for i := 0; i < shown && len(disp) < longEarnDisplayCap; i++ {
			disp = append(disp, i)
		}
		earnFailed += t.fetchLongEarn(ctx, opportunities, disp, account, now)
	}
	sortOpportunities(opportunities, sortBy, sortOrder)

	return formatLongWindowResults(opportunities, limitResults, includeEarn, combinedSort, scanProviders, providerErrs, earnErrs, earnFailed, sortBy, sortOrder)
}

// ---- output ------------------------------------------------------------------

func pctCell(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%+.2f", *v)
}

// formatLongWindowResults renders the long-window table: the current funding APR and
// the 3M/6M columns only (the 7d/14d/30d stability columns are dropped to keep it narrow).
func formatLongWindowResults(opportunities []opportunityRow, limitResults int, includeEarn, combinedSort bool, scannedProviders, providerErrs, earnErrs []string, earnFailed int, sortBy, sortOrder string) string {
	var sb strings.Builder
	sb.WriteString("=== Delta-Neutral Funding Carry Scan: trailing 3M / 6M ===\n")
	sb.WriteString(fmt.Sprintf("Exchanges scanned: %s\n", strings.Join(scannedProviders, ", ")))

	display := opportunities
	if len(display) > limitResults {
		display = display[:limitResults]
	}
	sb.WriteString(longSortLine(display, sortBy, sortOrder, earnErrs))

	if includeEarn {
		sb.WriteString(fmt.Sprintf("%-5s %-8s %-8s %-15s %-8s %10s %10s %10s %10s %10s %10s %10s %s\n",
			"Rank", "Exch", "Asset", "Futures", "Spot", "APR%", "3M APR%", "6M APR%", "3M Earn%", "6M Earn%", "3M Comb%", "6M Comb%", "Label"))
		sb.WriteString(strings.Repeat("-", 130) + "\n")
	} else {
		sb.WriteString(fmt.Sprintf("%-5s %-8s %-8s %-15s %-8s %10s %10s %10s %s\n",
			"Rank", "Exch", "Asset", "Futures", "Spot", "APR%", "3M APR%", "6M APR%", "Label"))
		sb.WriteString(strings.Repeat("-", 88) + "\n")
	}
	for i, row := range display {
		if includeEarn {
			sb.WriteString(fmt.Sprintf("%-5d %-8s %-8s %-15s %-8s %10.2f %10s %10s %10s %10s %10s %10s %s\n",
				i+1, row.exchange, row.asset, row.symbol, spotCell(row.spotStatus), row.apr,
				pctCell(row.lw[0].apr), pctCell(row.lw[1].apr),
				pctCell(row.lw[0].earn), pctCell(row.lw[1].earn),
				pctCell(row.lw[0].combined), pctCell(row.lw[1].combined), row.label))
		} else {
			sb.WriteString(fmt.Sprintf("%-5d %-8s %-8s %-15s %-8s %10.2f %10s %10s %s\n",
				i+1, row.exchange, row.asset, row.symbol, spotCell(row.spotStatus), row.apr,
				pctCell(row.lw[0].apr), pctCell(row.lw[1].apr), row.label))
		}
	}

	writeScanCautions(&sb, display, providerErrs, earnErrs)
	sb.WriteString("3M = last 90 days, 6M = last 180 days: mean funding rate x periods/day x 365 x 100 over real exchange history, never extrapolated. APR% is the current rate. '-' = the exchange history does not reach back that far (or the fetch failed); a shorter window is never shown in its place.\n")
	for _, n := range longWindowNotes(display) {
		sb.WriteString("⚠️  " + n + "\n")
	}
	if earnFailed > 0 {
		sb.WriteString(fmt.Sprintf("⚠️  Earn history could not be fetched for %d asset(s) — their Earn/Comb columns are '-'.\n", earnFailed))
	}
	if includeEarn {
		sb.WriteString("Earn/Comb: flexible-savings rate history over the same window (Comb = funding + earn, only where both exist; staking-defi products have no history, so '-'). Earn APY is variable and not guaranteed.\n")
		if combinedSort {
			sb.WriteString(fmt.Sprintf("Combined sorts fetch earn history for the %d candidates with the largest funding magnitude in the window that have an earn product, then fill in the displayed rows; a row outside both shows '-' in Comb.\n", longEarnShortlist))
		}
	}
	sb.WriteString("Note: Funding-only screen — drill into top picks with get_orderbook/futures_risk_summary before building a plan.\n")
	sb.WriteString("Legend: 'attractive' = positive carry now + spot available | 'watch' = negative/near-zero carry or no spot (label reflects the CURRENT rate, not the 3M/6M average)\n")
	return sb.String()
}

// longWindowNotes explains each '-' in the displayed rows' funding windows: the exchange
// keeps too little history, or the symbol has been listed for too short a time.
func longWindowNotes(display []opportunityRow) []string {
	capped := map[string]bool{}   // exchanges whose history cap is why a window is '-'
	listed := map[int][]string{}  // window index -> "exchange ASSET(Nd)"
	limited := map[int][]string{} // window index -> the same, for fetches the row limit ended
	var noHist []string
	for _, r := range display {
		if r.lw[0].apr != nil && r.lw[1].apr != nil {
			continue
		}
		if !r.histFetched || r.histDays == 0 {
			noHist = append(noHist, r.exchange+" "+r.asset)
			continue
		}
		for k := range longWindows {
			if r.lw[k].apr != nil {
				continue
			}
			if d := deltaneutral.KnownFundingHistoryDays[r.exchange]; d > 0 && r.histDays >= d-5 {
				capped[r.exchange] = true
				continue
			}
			if r.histLimited {
				limited[k] = append(limited[k], fmt.Sprintf("%s %s(%dd)", r.exchange, r.asset, r.histDays))
				continue
			}
			listed[k] = append(listed[k], fmt.Sprintf("%s %s(%dd)", r.exchange, r.asset, r.histDays))
		}
	}
	var out []string
	exs := make([]string, 0, len(capped))
	for ex := range capped {
		exs = append(exs, ex)
	}
	sort.Strings(exs)
	for _, ex := range exs {
		out = append(out, deltaneutral.FundingHistoryCapNote(ex))
	}
	for k, w := range longWindows {
		if l := listed[k]; len(l) > 0 {
			out = append(out, fmt.Sprintf("%s n/a, listed less than %d days (days of history in brackets): %s.", w.label, w.days, strings.Join(l, ", ")))
		}
	}
	for k, w := range longWindows {
		if l := limited[k]; len(l) > 0 {
			out = append(out, fmt.Sprintf("%s n/a, the fetch hit its row limit before the window's start, so the listing age is unknown (days fetched in brackets): %s.", w.label, strings.Join(l, ", ")))
		}
	}
	if len(noHist) > 0 {
		out = append(out, fmt.Sprintf("No funding history fetched for: %s.", strings.Join(noHist, ", ")))
	}
	return out
}
