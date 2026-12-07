package deltaneutral

import (
	"fmt"
	"math"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// A trailing funding window is only a window if the exchange's history reaches back over
// it. A mean over the rows that exist is a shorter window under a longer label (OKX serves
// about 94 days, so its "6M" would be its 3M; a new listing's would be its few weeks). This
// file is the one coverage rule the scan, the summary tool and the monitor share.

// KnownFundingHistoryDays is how far back an exchange serves funding history, for the
// exchanges that cap it. It is used to skip fetches that cannot cover a window and to word
// the note; whether a window is shown is always decided from the rows actually returned.
var KnownFundingHistoryDays = map[string]int{"okx": 94}

// FundingCoverageSlack is how much younger than the window the oldest returned row may be
// and still count as covering it (one daily earn point plus one funding interval).
const FundingCoverageSlack = 32 * time.Hour

// YearHistoryRows is the row limit that reaches a year back (the 12M window plus its
// coverage slack) at the funding cadence the exchange reported for the symbol, never below
// 1100 (a year of 8h rows, the figure the callers used before the cadence was read) and
// never above 10000. An 8h symbol needs 1100 rows, a 4h one 2200, a 1h one 8,800.
func YearHistoryRows(interval *string) int {
	ppd := FundingPeriodsPerDay(interval)
	n := int(math.Ceil(366*ppd)) + int(3*ppd)
	return min(max(n, 1100), 10000)
}

// OldestFundingRow returns the timestamp (ms) of the oldest usable row, 0 when none.
func OldestFundingRow(history []ccxt.FundingRateHistory) int64 {
	var oldest int64
	for _, r := range history {
		if r.Timestamp == nil || r.FundingRate == nil {
			continue
		}
		if oldest == 0 || *r.Timestamp < oldest {
			oldest = *r.Timestamp
		}
	}
	return oldest
}

// HistoryCovers reports whether data starting at oldestMs reaches back over the window.
func HistoryCovers(oldestMs int64, window time.Duration, now time.Time) bool {
	if oldestMs == 0 {
		return false
	}
	return oldestMs <= now.Add(-window).Add(FundingCoverageSlack).UnixMilli()
}

// FundingWindowMeanCovered is FundingWindowMeanRate for a window the history covers:
// ok is false (and the mean 0) when the history does not reach back over the window or
// holds no row in it. Annualize the mean with AnnualizeFundingRatePct.
func FundingWindowMeanCovered(history []ccxt.FundingRateHistory, window time.Duration, now time.Time) (mean float64, n int, ok bool) {
	if !HistoryCovers(OldestFundingRow(history), window, now) {
		return 0, 0, false
	}
	mean, n = FundingWindowMeanRate(history, window, now)
	return mean, n, n > 0
}

// FundingHistoryCapNote is the one-line note for an exchange whose history is capped, or
// "" for an exchange that is not.
func FundingHistoryCapNote(exchange string) string {
	d := KnownFundingHistoryDays[exchange]
	if d == 0 {
		return ""
	}
	return fmt.Sprintf("%s serves only ~%d days of funding history, so its longer windows are '-' (not the shorter window relabelled).", exchange, d)
}
