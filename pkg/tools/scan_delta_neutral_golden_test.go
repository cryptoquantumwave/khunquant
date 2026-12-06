package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// lwHistory scripts n funding rows, newest first, one every stepH hours, the newest
// offsetH hours ago (an offset off the window boundaries keeps counts stable while
// the test runs). rate(i) is the rate of the i-th newest row.
func lwHistory(n int, stepH, offsetH float64, rate func(i int) float64) []ccxt.FundingRateHistory {
	now := time.Now()
	out := make([]ccxt.FundingRateHistory, 0, n)
	for i := 0; i < n; i++ {
		ts := now.Add(-time.Duration((offsetH + float64(i)*stepH) * float64(time.Hour))).UnixMilli()
		r := rate(i)
		out = append(out, ccxt.FundingRateHistory{Timestamp: &ts, FundingRate: &r})
	}
	return out
}

// scanGoldenRun runs the scan with a fixed three-asset fixture and default arguments
// (except the provider).
func scanGoldenRun(t *testing.T) string {
	t.Helper()
	interval := "8h"
	mockFut := &mockFuturesProvider{
		loadMarketsFn: func(ctx context.Context) (map[string]ccxt.MarketInterface, error) { return nil, nil },
		fundingRatesFn: func(ctx context.Context, symbols []string) (map[string]ccxt.FundingRate, error) {
			aaa, bbb, ccc := 0.0001, 0.0002, -0.00005
			return map[string]ccxt.FundingRate{
				"AAA/USDT:USDT": {FundingRate: &aaa, Interval: &interval},
				"BBB/USDT:USDT": {FundingRate: &bbb, Interval: &interval},
				"CCC/USDT:USDT": {FundingRate: &ccc, Interval: &interval},
			}, nil
		},
		fetchPublicFundingRateHistoryFn: func(ctx context.Context, symbol string, since *int64, limit int) ([]ccxt.FundingRateHistory, error) {
			base := map[string]float64{"AAA/USDT:USDT": 0.0001, "BBB/USDT:USDT": 0.00015, "CCC/USDT:USDT": -0.00002}[symbol]
			return lwHistory(800, 8, 4, func(i int) float64 { return base + float64(i%7)*0.000001 }), nil
		},
	}
	mockEarn := &mockEarnProviderForScan{productsByAsset: map[string]broker.EarnProduct{
		"AAA": {Exchange: "binance", Asset: "AAA", ProductID: "AAA-FLEX", APY: 0.04},
		"BBB": {Exchange: "binance", Asset: "BBB", ProductID: "BBB-FLEX", APY: 0.02},
	}}
	res := scanRunWithEarn(t, mockFut, mockEarn, map[string]any{})
	if res.IsError {
		t.Fatalf("scan failed: %s", res.ForLLM)
	}
	return res.ForUser
}

// TestScanDefaultOutputGolden pins the default scan output byte for byte: a change to
// the scan must not alter what a default call returns. The golden was recorded from the
// scan before the long-window sorts existed. Regenerate with UPDATE_SCAN_GOLDEN=1 only
// for a deliberate change.
func TestScanDefaultOutputGolden(t *testing.T) {
	got := scanGoldenRun(t)
	path := filepath.Join("testdata", "scan_default.golden")
	if os.Getenv("UPDATE_SCAN_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if len(want) == 0 {
		t.Fatal("golden is empty")
	}
	if got != string(want) {
		t.Fatalf("default scan output changed.\n--- want\n%s\n--- got\n%s", want, got)
	}
}
