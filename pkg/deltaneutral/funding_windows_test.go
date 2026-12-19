package deltaneutral

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// covHist is n funding rows at 8h spacing, newest 4h ago, all paying rate.
func covHist(n int, rate float64) []ccxt.FundingRateHistory {
	now := time.Now()
	out := make([]ccxt.FundingRateHistory, 0, n)
	for i := 0; i < n; i++ {
		ts, r := now.Add(-time.Duration(4+8*i)*time.Hour).UnixMilli(), rate
		out = append(out, ccxt.FundingRateHistory{Timestamp: &ts, FundingRate: &r})
	}
	return out
}

func TestFundingWindowMeanCovered_RefusesAWindowTheHistoryDoesNotReach(t *testing.T) {
	now := time.Now()
	okx := covHist(282, 0.0001) // 94 days, like OKX
	if _, n, ok := FundingWindowMeanCovered(okx, 90*24*time.Hour, now); !ok || n == 0 {
		t.Fatal("94 days of history must cover 3M")
	}
	for _, days := range []int{180, 365} {
		if mean, n, ok := FundingWindowMeanCovered(okx, time.Duration(days)*24*time.Hour, now); ok || n != 0 || mean != 0 {
			t.Fatalf("%dd window over 94 days of history: ok=%v n=%d mean=%v, want not covered", days, ok, n, mean)
		}
	}
	if _, _, ok := FundingWindowMeanCovered(covHist(600, 0.0001), 180*24*time.Hour, now); !ok {
		t.Fatal("200 days of history must cover 6M")
	}
	if _, _, ok := FundingWindowMeanCovered(covHist(120, 0.0001), 90*24*time.Hour, now); ok {
		t.Fatal("a 40-day listing must not cover 3M")
	}
	if _, _, ok := FundingWindowMeanCovered(nil, 90*24*time.Hour, now); ok {
		t.Fatal("no history covers nothing")
	}
	if !strings.Contains(FundingHistoryCapNote("okx"), "okx serves only ~94 days") || FundingHistoryCapNote("binance") != "" {
		t.Fatalf("cap note: %q / %q", FundingHistoryCapNote("okx"), FundingHistoryCapNote("binance"))
	}
}

// The monitor stores a funding/combined window only when the history covers it: OKX-depth
// history gives 3M, and 6M and 12M are nil (not the 3M value, not the current rate, not 0).
func TestMonitorCheck_FundingWindowsNeedCoverage(t *testing.T) {
	run := func(h []ccxt.FundingRateHistory) MonitorSnapshot {
		fut := &fakeFutures{positions: []ccxt.Position{shortPos("CHZ/USDT:USDT", "short", 135, 10)}, mark: 0.033, rate: 0.0003, history: h}
		m := &Monitor{Providers: resolver(&fakeSpot{0.033, 1350}, fut)}
		res, err := m.Check(context.Background(), monitorPlan())
		if err != nil {
			t.Fatal(err)
		}
		return res.Snapshot
	}

	s := run(covHist(282, 0.0001))
	if s.Funding90dAPYPct == nil || s.Combined90dAPYPct == nil {
		t.Fatal("3M must be known with 94 days of history")
	}
	if want := 0.0001 * 3 * 365 * 100; *s.Funding90dAPYPct < want-0.01 || *s.Funding90dAPYPct > want+0.01 {
		t.Fatalf("3M = %v, want %v (the history's rate, not the current 0.0003)", *s.Funding90dAPYPct, want)
	}
	if s.Funding180dAPYPct != nil || s.Funding365dAPYPct != nil || s.Combined180dAPYPct != nil || s.Combined365dAPYPct != nil {
		t.Fatalf("6M/12M must be nil with 94 days of history: %v %v %v %v", s.Funding180dAPYPct, s.Funding365dAPYPct, s.Combined180dAPYPct, s.Combined365dAPYPct)
	}

	s = run(covHist(1200, 0.0001)) // 400 days
	if s.Funding90dAPYPct == nil || s.Funding180dAPYPct == nil || s.Funding365dAPYPct == nil || s.Combined365dAPYPct == nil {
		t.Fatalf("400 days of history must cover every window: %+v", s)
	}

	s = run(nil)
	if s.Funding90dAPYPct != nil || s.Combined90dAPYPct != nil {
		t.Fatal("no history: no window")
	}
}

// A snapshot with an uncovered window is stored and read back with that window nil, serialises it as
// JSON null, and a row from before the column reads every window as known.
func TestSnapshotStore_UncoveredFundingWindowsRoundTripAsNil(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := context.Background()
	plan := createTestPlan(t, "windows")
	planID, err := store.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	v90, c90 := 10.95, 12.0
	snap := MonitorSnapshot{PlanID: planID, CheckedAt: time.Now(), CreatedAt: time.Now(), DataStatus: DataStatusOK,
		Funding90dAPYPct: &v90, Combined90dAPYPct: &c90}
	if _, err := store.SaveSnapshot(ctx, &snap); err != nil {
		t.Fatal(err)
	}
	got, err := store.LatestSnapshot(ctx, planID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.Funding90dAPYPct == nil || *got.Funding90dAPYPct != 10.95 || got.Combined90dAPYPct == nil || *got.Combined90dAPYPct != 12 {
		t.Fatalf("3M lost: %v %v", got.Funding90dAPYPct, got.Combined90dAPYPct)
	}
	if got.Funding180dAPYPct != nil || got.Funding365dAPYPct != nil || got.Combined180dAPYPct != nil || got.Combined365dAPYPct != nil {
		t.Fatal("uncovered windows must read back nil, not 0")
	}
	raw, _ := json.Marshal(got)
	for _, f := range []string{`"funding_apy_180d_pct":null`, `"funding_apy_365d_pct":null`, `"combined_apy_180d_pct":null`} {
		if !strings.Contains(string(raw), f) {
			t.Fatalf("json lacks %s: %s", f, raw)
		}
	}

	// a row written before funding_windows_known existed (default 7) reads as known
	if _, err := store.db.ExecContext(ctx, `UPDATE delta_neutral_monitor_snapshots SET funding_windows_known = 7, funding_apy_180d_pct = 5 WHERE plan_id = ?`, planID); err != nil {
		t.Fatal(err)
	}
	got, _ = store.LatestSnapshot(ctx, planID)
	if got.Funding180dAPYPct == nil || *got.Funding180dAPYPct != 5 {
		t.Fatalf("legacy row: 6M = %v, want 5", got.Funding180dAPYPct)
	}
}
