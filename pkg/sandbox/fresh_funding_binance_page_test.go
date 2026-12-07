package sandbox

import (
	"encoding/json"
	"fmt"
	"net/url"
	"testing"
	"time"
)

// The Binance route is cut like the real endpoint: 100 rows by default, 1000 at most, and
// 500 at most when there is no startTime (measured against the public endpoint), so a reader
// that asks for 549 or 1100 rows with no startTime reads 500 and must page.
func TestFreshFundingHistory_BinanceModelsThePageCap(t *testing.T) {
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	body := []byte(binanceHistoryBody(1300, 1794988800000))
	read := func(q url.Values) []int64 {
		t.Helper()
		var rows []struct {
			FundingTime int64 `json:"fundingTime"`
		}
		if err := json.Unmarshal(freshFundingHistory("binance", "/fapi/v1/fundingRate", q, body, now), &rows); err != nil {
			t.Fatal(err)
		}
		var ts []int64
		for _, r := range rows {
			ts = append(ts, r.FundingTime)
		}
		return ts
	}
	period := int64(8 * 3600 * 1000)
	newest := read(url.Values{"limit": {"1"}})[0]

	if got := read(nil); len(got) != 100 {
		t.Errorf("no limit: %d rows, want 100", len(got))
	}
	got := read(url.Values{"limit": {"1000"}})
	if len(got) != 500 || got[len(got)-1] != newest {
		t.Fatalf("limit 1000, no startTime: %d rows, want the latest 500", len(got))
	}
	// endTime alone: the latest 500 up to it, still capped.
	older := read(url.Values{"limit": {"1000"}, "endTime": {fmt.Sprint(got[0] - 1)}})
	if len(older) != 500 || older[len(older)-1] != got[0]-period {
		t.Errorf("endTime only: %d rows, want 500 ending just before the first page", len(older))
	}
	// startTime lifts the cap to 1000 and answers the first rows from it.
	start := newest - 1199*period
	fromStart := read(url.Values{"limit": {"1000"}, "startTime": {fmt.Sprint(start)}})
	if len(fromStart) != 1000 || fromStart[0] != start {
		t.Errorf("startTime: %d rows, want 1000 from %d", len(fromStart), start)
	}
	if got := read(url.Values{"limit": {"5000"}, "startTime": {fmt.Sprint(start)}}); len(got) != 1000 {
		t.Errorf("limit 5000: %d rows, want the 1000 maximum", len(got))
	}
	if got := read(url.Values{"startTime": {fmt.Sprint(newest + 1)}}); len(got) != 0 {
		t.Errorf("startTime past the newest row: %d rows, want none", len(got))
	}
}
