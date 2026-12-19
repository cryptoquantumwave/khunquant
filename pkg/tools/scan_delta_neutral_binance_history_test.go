package tools

import (
	"strings"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// flat is a history of n rows paying rate every stepH hours.
func flat(n int, stepH, rate float64) []ccxt.FundingRateHistory {
	return lwHistory(n, stepH, 4, func(int) float64 { return rate })
}

// Binance BTC with 333 days of history (999 rows at 8h) shows a 6M number: the row limit of
// the 6M fetch (549 rows) is enough, and the history is not mistaken for a short listing.
func TestLongWindow_Binance333DaysShowsSixMonth(t *testing.T) {
	x := &lwExchange{
		rates:   map[string]float64{"BTC/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{"BTC/USDT:USDT": flat(999, 8, 0.0001)},
	}
	res := lwRun(t, newLWTool(), []string{"BTC"}, map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_6m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	f := lwRow(res.ForUser, "binance", "BTC")
	if f == nil {
		t.Fatalf("no BTC row:\n%s", res.ForUser)
	}
	lwNum(t, f[6], 10.95)
	lwNum(t, f[7], 10.95)
	if strings.Contains(res.ForUser, "listed less") || strings.Contains(res.ForUser, "row limit") {
		t.Fatalf("no n/a note expected:\n%s", res.ForUser)
	}
}

// A listing of 166 days (498 rows, fewer than the 549 asked for) is a short listing: 6M is
// '-' with the listed note and its days.
func TestLongWindow_Binance166DayListingKeepsTheListedNote(t *testing.T) {
	x := &lwExchange{
		rates:   map[string]float64{"TRX/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{"TRX/USDT:USDT": flat(498, 8, 0.0001)},
	}
	res := lwRun(t, newLWTool(), []string{"TRX"}, map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_3m", "include_earn": false})
	f := lwRow(res.ForUser, "binance", "TRX")
	if f == nil || f[7] != "-" {
		t.Fatalf("TRX row = %v, want 6M '-'", f)
	}
	lwNum(t, f[6], 10.95)
	if !strings.Contains(res.ForUser, "6M n/a, listed less than 180 days (days of history in brackets): binance TRX(165d)") {
		t.Fatalf("missing the listed note:\n%s", res.ForUser)
	}
}

// A fetch that returned all the rows it asked for was ended by the row limit, not by the
// listing: it never says "listed less than", and says the limit ended it.
func TestLongWindow_LimitTruncatedFetchIsNotAShortListing(t *testing.T) {
	// 8h reported, but the rows are 4h apart (a cadence change): the 549-row limit reaches only 91 days.
	x := &lwExchange{
		rates:   map[string]float64{"AAA/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{"AAA/USDT:USDT": flat(2000, 4, 0.0001)},
	}
	res := lwRun(t, newLWTool(), []string{"AAA"}, map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_3m", "include_earn": false})
	f := lwRow(res.ForUser, "binance", "AAA")
	if f == nil || f[7] != "-" {
		t.Fatalf("AAA row = %v, want 6M '-'", f)
	}
	if strings.Contains(res.ForUser, "listed less than") {
		t.Fatalf("a limit-truncated fetch must not claim a short listing:\n%s", res.ForUser)
	}
	if !strings.Contains(res.ForUser, "6M n/a, the fetch hit its row limit before the window's start, so the listing age is unknown (days fetched in brackets): binance AAA(91d)") {
		t.Fatalf("missing the row-limit note:\n%s", res.ForUser)
	}
}

func rowsWith(n int, win int, combined bool) []opportunityRow {
	rows := make([]opportunityRow, 4)
	v := 1.0
	for i := 0; i < n; i++ {
		if combined {
			rows[i].lw[win].combined = &v
		} else {
			rows[i].lw[win].apr = &v
		}
	}
	return rows
}

func TestLongSortLine(t *testing.T) {
	all := rowsWith(4, 1, true)
	partial := rowsWith(2, 1, true)
	none := rowsWith(0, 1, true)
	for i := range none { // only 3M combined has data
		v := 2.0
		none[i].lw[0].combined = &v
	}
	noneAtAll := rowsWith(0, 1, true)
	fundingOnly := rowsWith(0, 1, true)
	for i := range fundingOnly {
		v := 3.0
		fundingOnly[i].lw[1].apr = &v
	}
	for _, c := range []struct {
		name string
		rows []opportunityRow
		sort string
		errs []string
		want string
	}{
		{"every row has the key", all, "combined_apy_6m", nil, "Sorted by: combined_apy_6m desc\n\n"},
		{"some rows have the key", partial, "combined_apy_6m", nil, "Sorted by: combined_apy_6m desc (2 of 4 rows have it; the rest follow, unranked)\n\n"},
		{"no row has the key, the other window does", none, "combined_apy_6m", nil,
			"NOT ranked by combined_apy_6m: no row has a 6M combined figure, so rows are in current-|APR| order. 3M combined has data: sort_by=combined_apy_3m.\n\n"},
		{"no row has any combined figure, funding exists", fundingOnly, "combined_apy_6m", nil,
			"NOT ranked by combined_apy_6m: no row has a 6M combined figure, so rows are in current-|APR| order. 6M APR has data: sort_by=apr_6m.\n\n"},
		{"nothing at all", noneAtAll, "apr_3m", nil,
			"NOT ranked by apr_3m: no row has a 3M APR figure, so rows are in current-|APR| order. No 3M or 6M figure has data.\n\n"},
		{"earn failed on binance", none, "combined_apy_6m", []string{"binance: 401 unauthorized", "okx products: boom"},
			"NOT ranked by combined_apy_6m: no row has a 6M combined figure, so rows are in current-|APR| order. 3M combined has data: sort_by=combined_apy_3m. Earn data failed for binance, okx: its rows have no Comb figure.\n\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := longSortLine(c.rows, c.sort, "desc", c.errs)
			if got != c.want {
				t.Fatalf("line =\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

// End to end: a combined sort on a table in which no row has a 6M combined figure (Binance
// earn failing) says so, keeps the rows in current-|APR| order and names the earn failure.
func TestLongWindow_CombinedSortWithoutEarnIsNotARanking(t *testing.T) {
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.0004},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": flat(620, 8, 0.0001),
			"BBB/USDT:USDT": flat(620, 8, 0.0004),
		},
	}
	res := lwRun(t, newLWTool(), []string{"AAA", "BBB"}, map[string]*mockFuturesProvider{"binance": x.provider()}, map[string]broker.EarnProvider{},
		map[string]any{"provider": "binance", "sort_by": "combined_apy_6m"})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	head := strings.SplitN(res.ForUser, "\n\n", 2)[0]
	for _, want := range []string{"NOT ranked by combined_apy_6m", "no row has a 6M combined figure", "6M APR has data: sort_by=apr_6m", "Earn data failed for binance"} {
		if !strings.Contains(head, want) {
			t.Errorf("header lacks %q:\n%s", want, head)
		}
	}
	if strings.Contains(head, "Sorted by: combined_apy_6m desc\n") {
		t.Errorf("header still claims a ranking:\n%s", head)
	}
	if got := lwAssetOrder(res.ForUser, "AAA", "BBB"); strings.Join(got, ",") != "BBB,AAA" {
		t.Errorf("order = %v, want current-|APR| order BBB,AAA", got)
	}
}

// binanceRequests is the number of /fapi/v1/fundingRate requests the Binance adapter makes
// for a fetch of limit rows: it gets 500 rows a page when there is no startTime.
func binanceRequests(limit int) int { return (limit + 499) / 500 }

// A default scan must not cost Binance more requests than it did: one funding-history
// request per 8h symbol (the stability stage reads 33 days, 99 rows), where the 6M stage's
// 549 rows are two. The budget is shared with fundingInfo (500 per 5 minutes per IP).
func TestScanRequestCounts_DefaultIsOnePerSymbolLongWindowIsTwo(t *testing.T) {
	syms := []string{"AAA", "BBB", "CCC", "DDD", "EEE"}
	newX := func() *lwExchange {
		x := &lwExchange{rates: map[string]float64{}, history: map[string][]ccxt.FundingRateHistory{}}
		for _, s := range syms {
			x.rates[s+"/USDT:USDT"] = 0.0001
			x.history[s+"/USDT:USDT"] = flat(1500, 8, 0.0001)
		}
		return x
	}
	total := func(x *lwExchange) (requests int) {
		for _, l := range x.limits {
			requests += binanceRequests(l)
		}
		return requests
	}

	x := newX()
	res := lwRun(t, newLWTool(), syms, map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	if got := total(x); len(x.limits) != len(syms) || got != len(syms) {
		t.Errorf("default scan of %d 8h symbols: %d fetches, %d requests (limits %v), want %d of each", len(syms), len(x.limits), got, x.limits, len(syms))
	}
	for _, l := range x.limits {
		if l != 99 {
			t.Errorf("default stage limit = %d, want 99 (33 days at 8h)", l)
		}
	}

	x = newX()
	res = lwRun(t, newLWTool(), syms, map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_6m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	if got := total(x); len(x.limits) != len(syms) || got != 2*len(syms) {
		t.Errorf("long-window scan of %d symbols: %d fetches, %d requests (limits %v), want %d requests", len(syms), len(x.limits), got, x.limits, 2*len(syms))
	}
	for _, l := range x.limits {
		if l != 549 {
			t.Errorf("long-window limit = %d, want 549 (180 days + 3 at 8h)", l)
		}
	}

	if got := stabilityHistoryLimit(&opportunityRow{fundingPeriodsPerDay: 6}); got != 198 {
		t.Errorf("4h stability limit = %d, want 198", got)
	}
	if got := stabilityHistoryLimit(&opportunityRow{fundingPeriodsPerDay: 24}); got != 792 {
		t.Errorf("1h stability limit = %d, want 792", got)
	}
}
