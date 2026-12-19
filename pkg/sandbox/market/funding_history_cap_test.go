package market

import (
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// The lab's history answers like the real endpoints do when a reader asks for more than a page:
// Binance at most 500 rows with no startTime (1000 with one), OKX at most 100 a page, newest
// first, with the `after` cursor reaching the older rows. A reader that takes a short page for
// the end of the history reads 500 / 100 rows and never more.
func TestFundingRateHistory_PageCaps(t *testing.T) {
	r := newFeedRig(t)
	if err := r.book.Set("", btc, 70000); err != nil {
		t.Fatal(err)
	}
	t0 := r.clk.Now()
	r.clk.Add(250 * 24 * time.Hour) // 750 settlements
	sym := "BTC/USDT:USDT"
	bn := r.binance(t, map[string]any{"defaultType": "future"})

	latest, err := bn.FetchFundingRateHistory(ccxt.WithFetchFundingRateHistorySymbol(sym), ccxt.WithFetchFundingRateHistoryLimit(1000))
	if err != nil || len(latest) != 500 {
		t.Fatalf("binance limit 1000, no startTime: %d rows, %v, want 500", len(latest), err)
	}
	oldest := *latest[0].Timestamp
	older, err := bn.FetchFundingRateHistory(ccxt.WithFetchFundingRateHistorySymbol(sym), ccxt.WithFetchFundingRateHistoryLimit(1000),
		ccxt.WithFetchFundingRateHistoryParams(map[string]any{"until": oldest - 1}))
	if err != nil || len(older) == 0 || len(older) > 500 || *older[len(older)-1].Timestamp >= oldest {
		t.Fatalf("binance page before the first: %d rows, %v, want 1..500 rows, all older", len(older), err)
	}
	all, err := bn.FetchFundingRateHistory(ccxt.WithFetchFundingRateHistorySymbol(sym), ccxt.WithFetchFundingRateHistoryLimit(1000), ccxt.WithFetchFundingRateHistorySince(t0.UnixMilli()))
	if err != nil || len(all) != 750 && len(all) != 751 {
		t.Fatalf("binance with a startTime: %d rows, %v, want all 750", len(all), err)
	}

	ok := r.okx(t, nil)
	page, err := ok.FetchFundingRateHistory(ccxt.WithFetchFundingRateHistorySymbol(sym), ccxt.WithFetchFundingRateHistoryLimit(1000))
	if err != nil || len(page) != 100 {
		t.Fatalf("okx limit 1000: %d rows, %v, want 100", len(page), err)
	}
	oldestOKX := *page[0].Timestamp
	for _, p := range page {
		if *p.Timestamp < oldestOKX {
			oldestOKX = *p.Timestamp
		}
	}
	next, err := ok.FetchFundingRateHistory(ccxt.WithFetchFundingRateHistorySymbol(sym), ccxt.WithFetchFundingRateHistoryParams(map[string]any{"after": oldestOKX}))
	if err != nil || len(next) != 100 {
		t.Fatalf("okx page after the first: %d rows, %v, want 100", len(next), err)
	}
	for _, p := range next {
		if *p.Timestamp >= oldestOKX {
			t.Fatalf("okx page after %d holds %d: not older", oldestOKX, *p.Timestamp)
		}
	}
}
