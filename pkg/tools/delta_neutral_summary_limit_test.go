package tools

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// projectionAt is projectionFor for a symbol that reports funding interval `interval` and whose
// exchange holds `rows` settlements stepH hours apart (an adapter returns limit rows or all
// there are). It also returns the row limit the projection asked for.
func projectionAt(t *testing.T, interval string, stepH float64, rows int) (string, int) {
	t.Helper()
	oldFut, oldEarn := futuresProviderFn, earnProviderFn
	t.Cleanup(func() { futuresProviderFn, earnProviderFn = oldFut, oldEarn })
	var asked atomic.Int64
	mock := &mockFuturesProvider{
		fundingRateFn: func(ctx context.Context, symbol string) (ccxt.FundingRate, error) {
			r := 0.0003
			return ccxt.FundingRate{FundingRate: &r, Interval: &interval}, nil
		},
		fetchPublicFundingRateHistoryFn: func(ctx context.Context, symbol string, since *int64, limit int) ([]ccxt.FundingRateHistory, error) {
			asked.Store(int64(limit))
			h := lwHistory(rows, stepH, 4, func(int) float64 { return 0.0001 })
			if len(h) > limit {
				h = h[:limit]
			}
			return h, nil
		},
	}
	futuresProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.FuturesProvider, error) {
		return mock, nil
	}
	earnProviderFn = func(ctx context.Context, cfg *config.Config, providerID, account string) (broker.EarnProvider, error) {
		return nil, errors.New("no earn")
	}
	plan := deltaneutral.Plan{SpotProvider: "binance", SpotSymbol: "BTC/USDT", FuturesProvider: "binance", FuturesSymbol: "BTC/USDT:USDT", CapitalUSDT: 1000}
	return FormatLiveProjection(FetchLiveProjection(context.Background(), &config.Config{}, plan)), int(asked.Load())
}

// 3M, 6M and 12M are covered for a Binance symbol with 366+ days of history: 1100 rows at 8h.
func TestSummaryProjection_Binance8hYearCovered(t *testing.T) {
	out, asked := projectionAt(t, "8h", 8, 1300)
	if asked != 1107 {
		t.Errorf("row limit = %d, want 1107 for an 8h symbol", asked)
	}
	for _, want := range []string{"Funding APY (3M avg)", "Funding APY (6M avg)", "Funding APY (12M avg)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%s missing:\n%s", want, out)
		}
	}
	if strings.Contains(out, "n/a —") {
		t.Fatalf("nothing should be n/a:\n%s", out)
	}
}

// A 4h symbol needs twice the rows for a year: the limit follows the cadence, so its 12M is a
// number too instead of being cut at 183 days by a row limit sized for 8h.
func TestSummaryProjection_Binance4hYearCovered(t *testing.T) {
	out, asked := projectionAt(t, "4h", 4, 3000)
	if asked < 2196 {
		t.Errorf("row limit = %d, want a year of 4h rows (2196+)", asked)
	}
	if !strings.Contains(out, "Funding APY (12M avg)") || strings.Contains(out, "n/a —") {
		t.Fatalf("12M missing for a 4h symbol:\n%s", out)
	}
}

// When the fetch stops at its row limit the output says so; it does not claim the exchange's
// history is that short.
func TestSummaryProjection_LimitEndedFetchIsNotAShortHistory(t *testing.T) {
	// Reported 8h but rows 4h apart: 1100 rows reach 183 days, 12M is not covered.
	out, _ := projectionAt(t, "8h", 4, 3000)
	if !strings.Contains(out, "Funding APY (12M avg):  n/a — the fetch stopped at its row limit after 18") {
		t.Fatalf("missing the row-limit wording:\n%s", out)
	}
	if strings.Contains(out, "covers only") {
		t.Fatalf("a limit-ended fetch must not say the exchange covers only N days:\n%s", out)
	}
}

func TestYearHistoryRows(t *testing.T) {
	s := func(v string) *string { return &v }
	for _, c := range []struct {
		interval *string
		want     int
	}{{nil, 1107}, {s("8h"), 1107}, {s("4h"), 2214}, {s("1h"), 8856}} {
		if got := deltaneutral.YearHistoryRows(c.interval); got != c.want {
			t.Errorf("YearHistoryRows(%v) = %d, want %d", c.interval, got, c.want)
		}
	}
}
