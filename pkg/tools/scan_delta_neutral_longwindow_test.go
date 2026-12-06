package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// ---- long-window scan tests ---------------------------------------------------

// lwEarn is an earn provider whose rate history is scripted per asset.
type lwEarn struct {
	*mockEarnProviderForScan
	history func(asset string) []broker.EarnRatePoint
	calls   atomic.Int64
}

func (e *lwEarn) FetchFlexibleEarnRateHistory(_ context.Context, _, asset string, _ *int64, _ int) ([]broker.EarnRatePoint, error) {
	e.calls.Add(1)
	return e.history(asset), nil
}

// lwExchange scripts one exchange: the current funding of each symbol and a funding
// history per symbol. maxDays caps the history like OKX does (0 = no cap).
type lwExchange struct {
	rates   map[string]float64                   // "AAA/USDT:USDT" -> current rate
	history map[string][]ccxt.FundingRateHistory // per symbol, newest first
	maxDays int
	calls   atomic.Int64
	limits  []int
	mu      sync.Mutex
}

func (x *lwExchange) provider() *mockFuturesProvider {
	interval := "8h"
	return &mockFuturesProvider{
		loadMarketsFn: func(ctx context.Context) (map[string]ccxt.MarketInterface, error) { return nil, nil },
		fundingRatesFn: func(ctx context.Context, symbols []string) (map[string]ccxt.FundingRate, error) {
			out := map[string]ccxt.FundingRate{}
			for s, r := range x.rates {
				v := r
				out[s] = ccxt.FundingRate{FundingRate: &v, Interval: &interval}
			}
			return out, nil
		},
		fetchPublicFundingRateHistoryFn: func(ctx context.Context, symbol string, since *int64, limit int) ([]ccxt.FundingRateHistory, error) {
			x.calls.Add(1)
			x.mu.Lock()
			x.limits = append(x.limits, limit)
			x.mu.Unlock()
			h := x.history[symbol]
			if x.maxDays > 0 {
				cut := time.Now().Add(-time.Duration(x.maxDays) * 24 * time.Hour).UnixMilli()
				var kept []ccxt.FundingRateHistory
				for _, r := range h {
					if *r.Timestamp >= cut {
						kept = append(kept, r)
					}
				}
				h = kept
			}
			if len(h) > limit {
				h = h[:limit]
			}
			return h, nil
		},
	}
}

// lwTwoLevel scripts a history where the newest 90 days pay recent and the older rows pay old.
func lwTwoLevel(n int, recent, old float64) []ccxt.FundingRateHistory {
	return lwHistory(n, 8, 4, func(i int) float64 {
		if float64(4+8*i) < 90*24 {
			return recent
		}
		return old
	})
}

func lwRun(t *testing.T, tool *ScanDeltaNeutralOpportunitiesTool, symbols []string, fut map[string]*mockFuturesProvider, earn map[string]broker.EarnProvider, args map[string]any) *ToolResult {
	t.Helper()
	oldCMC, oldFut, oldEarn := cmcListingFn, futuresProviderFn, earnProviderFn
	t.Cleanup(func() { cmcListingFn, futuresProviderFn, earnProviderFn = oldCMC, oldFut, oldEarn })
	cmcListingFn = func(ctx context.Context, cfg *config.Config, baseURL string, topN int) ([]string, error) {
		return symbols, nil
	}
	futuresProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.FuturesProvider, error) {
		return fut[providerID], nil
	}
	earnProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.EarnProvider, error) {
		if e, ok := earn[providerID]; ok {
			return e, nil
		}
		return nil, errors.New("no earn provider")
	}
	if args == nil {
		args = map[string]any{}
	}
	return tool.Execute(context.Background(), args)
}

// lwRow returns the whitespace fields of the table row for asset on exchange.
func lwRow(out, exch, asset string) []string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && f[1] == exch && f[2] == asset {
			return f
		}
	}
	return nil
}

func lwAssetOrder(out string, assets ...string) []string {
	set := map[string]bool{}
	for _, a := range assets {
		set[a] = true
	}
	var order []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && set[f[2]] {
			order = append(order, f[2])
		}
	}
	return order
}

func lwNum(t *testing.T, s string, want float64) {
	t.Helper()
	got, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("cell %q is not a number (want %.2f)", s, want)
	}
	if math.Abs(got-want) > 0.02 {
		t.Fatalf("cell = %v, want %.2f", got, want)
	}
}

func newLWTool() *ScanDeltaNeutralOpportunitiesTool {
	return NewScanDeltaNeutralOpportunitiesTool(&config.Config{})
}

// Binance serves over a year: both windows are computed, from the same history, and differ
// when the rate moved. 3M = last 90d at 0.0001/8h = 10.95%; 6M = half 0.0001, half 0.0003 = 21.90%.
func TestLongWindow_BinanceBothWindows(t *testing.T) {
	x := &lwExchange{
		rates:   map[string]float64{"AAA/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{"AAA/USDT:USDT": lwTwoLevel(620, 0.0001, 0.0003)},
	}
	res := lwRun(t, newLWTool(), []string{"AAA"},
		map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_6m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	f := lwRow(res.ForUser, "binance", "AAA")
	if f == nil {
		t.Fatalf("no AAA row:\n%s", res.ForUser)
	}
	// Rank Exch Asset Futures Spot APR% 3M 6M Label
	lwNum(t, f[6], 10.95)
	lwNum(t, f[7], 21.90)
	if strings.Contains(res.ForUser, "serves only") || strings.Contains(res.ForUser, "listed less") {
		t.Fatalf("no n/a note expected when both windows are covered:\n%s", res.ForUser)
	}
	if x.calls.Load() != 1 {
		t.Fatalf("history fetches = %d, want 1 (one deep fetch serves both windows)", x.calls.Load())
	}
}

// OKX keeps ~94 days: 3M is a number, 6M is '-' (never the 3M value relabelled), with a note.
func TestLongWindow_OKXSixMonthUnavailable(t *testing.T) {
	x := &lwExchange{
		rates:   map[string]float64{"AAA/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{"AAA/USDT:USDT": lwTwoLevel(700, 0.0001, 0.0003)},
		maxDays: 94,
	}
	res := lwRun(t, newLWTool(), []string{"AAA"},
		map[string]*mockFuturesProvider{"okx": x.provider()}, nil,
		map[string]any{"provider": "okx", "sort_by": "apr_6m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	f := lwRow(res.ForUser, "okx", "AAA")
	if f == nil {
		t.Fatalf("no AAA row:\n%s", res.ForUser)
	}
	lwNum(t, f[6], 10.95)
	if f[7] != "-" {
		t.Fatalf("OKX 6M = %q, want '-' (history is capped at ~94 days)", f[7])
	}
	if !strings.Contains(res.ForUser, "okx serves only ~94 days of funding history") {
		t.Fatalf("missing the OKX cap note:\n%s", res.ForUser)
	}
}

// A symbol listed for less than the window shows '-' and names its days of history.
func TestLongWindow_NewListing(t *testing.T) {
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "NEW/USDT:USDT": 0.0004},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": lwTwoLevel(620, 0.0001, 0.0001),
			"NEW/USDT:USDT": lwTwoLevel(120, 0.0004, 0.0004), // 40 days
		},
	}
	fut := map[string]*mockFuturesProvider{"binance": x.provider()}
	res := lwRun(t, newLWTool(), []string{"AAA", "NEW"}, fut, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_3m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	f := lwRow(res.ForUser, "binance", "NEW")
	if f == nil || f[6] != "-" || f[7] != "-" {
		t.Fatalf("NEW row = %v, want both windows '-'", f)
	}
	if !strings.Contains(res.ForUser, "binance NEW(39d)") && !strings.Contains(res.ForUser, "binance NEW(40d)") {
		t.Fatalf("missing the listed-days note for NEW:\n%s", res.ForUser)
	}
	// A row with data outranks the new listing in both directions.
	if got := lwAssetOrder(res.ForUser, "AAA", "NEW"); got[0] != "AAA" {
		t.Fatalf("order = %v, want AAA first", got)
	}
	asc := lwRun(t, newLWTool(), []string{"AAA", "NEW"}, fut, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_3m", "sort_order": "asc", "include_earn": false})
	if got := lwAssetOrder(asc.ForUser, "AAA", "NEW"); got[0] != "AAA" {
		t.Fatalf("asc order = %v, want AAA first (rows without data sink in both directions)", got)
	}
}

// The new sort values order by the signed window figure.
func TestLongWindow_SortSigned(t *testing.T) {
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.0001, "CCC/USDT:USDT": 0.0001},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": lwTwoLevel(620, 0.0002, 0.0002),   // +21.9
			"BBB/USDT:USDT": lwTwoLevel(620, -0.0003, -0.0003), // -32.85
			"CCC/USDT:USDT": lwTwoLevel(620, 0.0005, 0.0005),   // +54.75
		},
	}
	run := func(order string) []string {
		res := lwRun(t, newLWTool(), []string{"AAA", "BBB", "CCC"},
			map[string]*mockFuturesProvider{"binance": x.provider()}, nil,
			map[string]any{"provider": "binance", "sort_by": "apr_6m", "sort_order": order, "include_earn": false})
		if res.IsError {
			t.Fatal(res.ForLLM)
		}
		return lwAssetOrder(res.ForUser, "AAA", "BBB", "CCC")
	}
	if got := run("desc"); strings.Join(got, ",") != "CCC,AAA,BBB" {
		t.Fatalf("desc = %v, want CCC,AAA,BBB", got)
	}
	if got := run("asc"); strings.Join(got, ",") != "BBB,AAA,CCC" {
		t.Fatalf("asc = %v, want BBB,AAA,CCC", got)
	}
}

// Earn history of 200 days: both windows get earn and combined; a staking-defi product and a
// product whose history is too short show '-' (no flat rate carried over, no shorter window).
func TestLongWindow_EarnAndCombined(t *testing.T) {
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.0002, "CCC/USDT:USDT": 0.0003},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": lwTwoLevel(620, 0.0001, 0.0001), // 10.95 / 10.95
			"BBB/USDT:USDT": lwTwoLevel(620, 0.0002, 0.0002), // 21.90 / 21.90
			"CCC/USDT:USDT": lwTwoLevel(620, 0.0003, 0.0003), // 32.85 / 32.85
		},
	}
	day := int64(24 * time.Hour / time.Millisecond)
	earnPts := func(days int, rate float64) []broker.EarnRatePoint {
		now := time.Now().UnixMilli()
		var pts []broker.EarnRatePoint
		for d := 0; d < days; d++ {
			pts = append(pts, broker.EarnRatePoint{Rate: rate, Timestamp: now - int64(d)*day - 3600_000})
		}
		return pts
	}
	earn := &lwEarn{
		mockEarnProviderForScan: &mockEarnProviderForScan{productsByAsset: map[string]broker.EarnProduct{
			"AAA": {Exchange: "binance", Asset: "AAA", ProductID: "AAA-F", APY: 0.05},
			"BBB": {Exchange: "binance", Asset: "BBB", ProductID: "BBB-F", APY: 0.05, Type: "staking-defi"},
			"CCC": {Exchange: "binance", Asset: "CCC", ProductID: "CCC-F", APY: 0.05},
		}},
		history: func(asset string) []broker.EarnRatePoint {
			if asset == "CCC" {
				return earnPts(60, 0.05) // only 60 days of earn history
			}
			return earnPts(200, 0.05)
		},
	}
	res := lwRun(t, newLWTool(), []string{"AAA", "BBB", "CCC"},
		map[string]*mockFuturesProvider{"binance": x.provider()}, map[string]broker.EarnProvider{"binance": earn},
		map[string]any{"provider": "binance", "sort_by": "combined_apy_6m"})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	// Rank Exch Asset Futures Spot APR% 3M 6M 3MEarn 6MEarn 3MComb 6MComb Label
	a := lwRow(res.ForUser, "binance", "AAA")
	if a == nil {
		t.Fatalf("no AAA row:\n%s", res.ForUser)
	}
	lwNum(t, a[6], 10.95)
	lwNum(t, a[8], 5.00)
	lwNum(t, a[9], 5.00)
	lwNum(t, a[10], 15.95)
	lwNum(t, a[11], 15.95)
	for _, asset := range []string{"BBB", "CCC"} {
		r := lwRow(res.ForUser, "binance", asset)
		if r == nil {
			t.Fatalf("no %s row:\n%s", asset, res.ForUser)
		}
		for _, i := range []int{8, 9, 10, 11} {
			if r[i] != "-" {
				t.Fatalf("%s column %d = %q, want '-' (staking-defi has no history; CCC's earn history is 60 days)", asset, i, r[i])
			}
		}
	}
	// AAA is the only row with a combined 6M figure, so it ranks first.
	if got := lwAssetOrder(res.ForUser, "AAA", "BBB", "CCC"); got[0] != "AAA" {
		t.Fatalf("order = %v, want AAA first", got)
	}
}

// A repeat call on the same tool does not refetch funding history; a long-window scan's
// history serves later scans, default included.
func TestLongWindow_CacheServesFollowUp(t *testing.T) {
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.0002},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": lwTwoLevel(620, 0.0001, 0.0001),
			"BBB/USDT:USDT": lwTwoLevel(620, 0.0002, 0.0002),
		},
	}
	tool := newLWTool()
	fut := map[string]*mockFuturesProvider{"binance": x.provider()}
	args := func(sortBy string) map[string]any {
		return map[string]any{"provider": "binance", "sort_by": sortBy, "include_earn": false}
	}
	if res := lwRun(t, tool, []string{"AAA", "BBB"}, fut, nil, args("apr_6m")); res.IsError {
		t.Fatal(res.ForLLM)
	}
	first := x.calls.Load()
	if first != 2 {
		t.Fatalf("first long scan fetched %d histories, want 2", first)
	}
	if res := lwRun(t, tool, []string{"AAA", "BBB"}, fut, nil, args("apr_3m")); res.IsError {
		t.Fatal(res.ForLLM)
	}
	if res := lwRun(t, tool, []string{"AAA", "BBB"}, fut, nil, args("")); res.IsError { // default scan
		t.Fatal(res.ForLLM)
	}
	if got := x.calls.Load(); got != first {
		t.Fatalf("follow-up scans fetched %d more histories, want 0 (cache)", got-first)
	}
	// A fresh tool has a fresh cache.
	if res := lwRun(t, newLWTool(), []string{"AAA", "BBB"}, fut, nil, args("apr_6m")); res.IsError {
		t.Fatal(res.ForLLM)
	}
	if got := x.calls.Load(); got != first+2 {
		t.Fatalf("fresh tool fetched %d, want 2", got-first)
	}
}

// The cache entry expires after its TTL and a larger request misses.
func TestFundingHistoryCache_TTLAndLimit(t *testing.T) {
	c := newFundingHistoryCache()
	now := time.Now()
	c.now = func() time.Time { return now }
	rows := lwHistory(3, 8, 1, func(i int) float64 { return 0.0001 })
	c.put("k", 800, rows)
	if _, ok := c.get("k", 800); !ok {
		t.Fatal("fresh entry should hit")
	}
	if _, ok := c.get("k", 1100); ok {
		t.Fatal("an entry fetched with a smaller limit must not serve a larger request")
	}
	now = now.Add(fundingHistoryTTL + time.Second)
	if _, ok := c.get("k", 800); ok {
		t.Fatal("expired entry should miss")
	}
}

// Typical 20-row scans: history calls per exchange (the numbers quoted in the PR).
func TestLongWindow_CallCounts(t *testing.T) {
	var symbols []string
	rates := map[string]float64{}
	hist := map[string][]ccxt.FundingRateHistory{}
	for i := 0; i < 20; i++ {
		a := fmt.Sprintf("A%02d", i)
		symbols = append(symbols, a)
		rates[a+"/USDT:USDT"] = 0.0001
		hist[a+"/USDT:USDT"] = lwTwoLevel(700, 0.0001, 0.0001)
	}
	bx := &lwExchange{rates: rates, history: hist}
	ox := &lwExchange{rates: rates, history: hist, maxDays: 94}
	res := lwRun(t, newLWTool(), symbols,
		map[string]*mockFuturesProvider{"binance": bx.provider(), "okx": ox.provider()}, nil,
		map[string]any{"provider": "all", "sort_by": "apr_6m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	// Binance: one history request per symbol. OKX cannot reach 6M, so no up-front fetch: only
	// rows that end up displayed are fetched after the sort (none here: 20 Binance rows fill it).
	if bx.calls.Load() != 20 {
		t.Fatalf("binance history fetches = %d, want 20", bx.calls.Load())
	}
	if ox.calls.Load() != 0 {
		t.Fatalf("okx history fetches = %d, want 0 (6M sort, rows not displayed)", ox.calls.Load())
	}
	// Sorted by 3M the OKX rows are fetched too (they can reach 3M).
	res = lwRun(t, newLWTool(), symbols,
		map[string]*mockFuturesProvider{"binance": bx.provider(), "okx": ox.provider()}, nil,
		map[string]any{"provider": "all", "sort_by": "apr_3m", "include_earn": false})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	if ox.calls.Load() != 20 {
		t.Fatalf("okx history fetches for a 3M sort = %d, want 20", ox.calls.Load())
	}
}

// The long-window table is narrower than the default table (and than default + long columns).
func TestLongWindow_NarrowerThanDefault(t *testing.T) {
	def := scanGoldenRun(t)
	x := &lwExchange{
		rates: map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.0002, "CCC/USDT:USDT": -0.00005},
		history: map[string][]ccxt.FundingRateHistory{
			"AAA/USDT:USDT": lwTwoLevel(620, 0.0001, 0.0001),
			"BBB/USDT:USDT": lwTwoLevel(620, 0.0002, 0.0002),
			"CCC/USDT:USDT": lwTwoLevel(620, -0.00005, -0.00005),
		},
	}
	earn := &lwEarn{
		mockEarnProviderForScan: &mockEarnProviderForScan{productsByAsset: map[string]broker.EarnProduct{
			"AAA": {Exchange: "binance", Asset: "AAA", ProductID: "AAA-F", APY: 0.04},
			"BBB": {Exchange: "binance", Asset: "BBB", ProductID: "BBB-F", APY: 0.02},
		}},
		history: func(string) []broker.EarnRatePoint { return nil },
	}
	res := lwRun(t, newLWTool(), []string{"AAA", "BBB", "CCC"},
		map[string]*mockFuturesProvider{"binance": x.provider()}, map[string]broker.EarnProvider{"binance": earn},
		map[string]any{"provider": "binance", "sort_by": "apr_6m"})
	if res.IsError {
		t.Fatal(res.ForLLM)
	}
	width := func(s string) int {
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(l, "Rank") {
				return len(l)
			}
		}
		return 0
	}
	dw, lw := width(def), width(res.ForUser)
	// default + six more long columns (3M/6M APR, Earn, Comb) of 11 characters each
	if lw >= dw || lw >= dw+6*11 {
		t.Fatalf("long header width %d not narrower than default %d (default+long %d)", lw, dw, dw+6*11)
	}
	t.Logf("default table bytes=%d header=%d; long table bytes=%d header=%d", len(def), dw, len(res.ForUser), lw)
}

// An invalid sort_by lists the new values.
func TestLongWindow_InvalidSortListsNewValues(t *testing.T) {
	res := lwRun(t, newLWTool(), []string{"AAA"}, nil, nil,
		map[string]any{"provider": "binance", "sort_by": "apr_9m"})
	if !res.IsError || !strings.Contains(res.ForLLM, "apr_3m, apr_6m, combined_apy_3m, combined_apy_6m") {
		t.Fatalf("want an error listing the long-window values, got: %s", res.ForLLM)
	}
}
