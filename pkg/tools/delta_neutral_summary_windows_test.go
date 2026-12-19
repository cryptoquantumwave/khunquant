package tools

import (
	"context"
	"errors"
	"strings"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

func projectionFor(t *testing.T, exchange string, historyRows int) string {
	t.Helper()
	oldFut, oldEarn := futuresProviderFn, earnProviderFn
	t.Cleanup(func() { futuresProviderFn, earnProviderFn = oldFut, oldEarn })
	interval := "8h"
	mock := &mockFuturesProvider{
		fundingRateFn: func(ctx context.Context, symbol string) (ccxt.FundingRate, error) {
			r := 0.0003
			return ccxt.FundingRate{FundingRate: &r, Interval: &interval}, nil
		},
		fetchPublicFundingRateHistoryFn: func(ctx context.Context, symbol string, since *int64, limit int) ([]ccxt.FundingRateHistory, error) {
			rows := lwHistory(historyRows, 8, 4, func(int) float64 { return 0.0001 })
			if len(rows) > limit {
				rows = rows[:limit]
			}
			return rows, nil
		},
	}
	futuresProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.FuturesProvider, error) {
		return mock, nil
	}
	earnProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.EarnProvider, error) {
		return nil, errors.New("no earn")
	}
	plan := deltaneutral.Plan{
		SpotProvider: exchange, SpotSymbol: "BTC/USDT", FuturesProvider: exchange, FuturesSymbol: "BTC/USDT:USDT", CapitalUSDT: 1000,
	}
	return FormatLiveProjection(FetchLiveProjection(context.Background(), &config.Config{}, plan))
}

// OKX serves ~94 days: 3M is shown, 6M and 12M are n/a with the OKX note, and the 3M value is
// never printed under a 6M or 12M label.
func TestSummaryProjection_OKXShowsOnlyTheWindowsItCovers(t *testing.T) {
	out := projectionFor(t, "okx", 282)
	if !strings.Contains(out, "Funding APY (3M avg):  +10.9500%") {
		t.Fatalf("3M missing:\n%s", out)
	}
	for _, bad := range []string{"(6M avg)", "(12M avg)"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%s must not be printed for 94 days of history:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "Funding APY (6M/12M avg):  n/a") || !strings.Contains(out, "okx serves only ~94 days of funding history") {
		t.Fatalf("missing the n/a line or the OKX note:\n%s", out)
	}
}

// Binance keeps over a year: every window is printed and nothing is n/a.
func TestSummaryProjection_BinanceShowsEveryWindow(t *testing.T) {
	out := projectionFor(t, "binance", 1200)
	for _, want := range []string{"Funding APY (3M avg)", "Funding APY (6M avg)", "Funding APY (12M avg)", "Combined APY (12M avg)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%s missing:\n%s", want, out)
		}
	}
	if strings.Contains(out, "n/a —") {
		t.Fatalf("nothing should be n/a:\n%s", out)
	}
}

// A symbol listed for 40 days has no window at all.
func TestSummaryProjection_NewListingHasNoWindow(t *testing.T) {
	out := projectionFor(t, "binance", 120)
	if strings.Contains(out, "(3M avg)") || !strings.Contains(out, "Funding APY (3M/6M/12M avg):  n/a") || !strings.Contains(out, "covers only 39 days") && !strings.Contains(out, "covers only 40 days") {
		t.Fatalf("new listing:\n%s", out)
	}
}

func TestWindowPct(t *testing.T) {
	v := 12.5
	if windowPct(nil) != "n/a" || windowPct(&v) != "+12.5000%" {
		t.Fatalf("%q %q", windowPct(nil), windowPct(&v))
	}
}
