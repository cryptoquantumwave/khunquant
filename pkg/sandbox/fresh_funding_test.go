package sandbox

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// binanceHistoryBody is n 8h settlements ending at newest (ms), oldest first like Binance.
func binanceHistoryBody(n int, newest int64) string {
	var rows []string
	for i := n - 1; i >= 0; i-- {
		rows = append(rows, fmt.Sprintf(`{"symbol":"BTCUSDT","fundingRate":"0.00010000","fundingTime":%d,"markPrice":"98000.00000000"}`, newest-int64(i)*8*3600*1000))
	}
	return "[" + strings.Join(rows, ",") + "]"
}

// okxHistoryBody is n 8h settlements ending at newest (ms), newest first like OKX.
func okxHistoryBody(n int, newest int64) string {
	var rows []string
	for i := 0; i < n; i++ {
		rows = append(rows, fmt.Sprintf(`{"fundingRate":"0.0001","fundingTime":"%d","instId":"BTC-USDT-SWAP"}`, newest-int64(i)*8*3600*1000))
	}
	return `{"code":"0","msg":"","data":[` + strings.Join(rows, ",") + `]}`
}

func TestFreshFundingHistory_BinanceShiftsToNow(t *testing.T) {
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	newest := int64(1794988800000) // recorded 2026-11-18
	body := []byte(binanceHistoryBody(600, newest))

	got := freshFundingHistory("binance", "/fapi/v1/fundingRate", url.Values{"startTime": {"1"}, "limit": {"1000"}}, body, now)
	var rows []struct {
		FundingTime int64  `json:"fundingTime"`
		FundingRate string `json:"fundingRate"`
	}
	if err := json.Unmarshal(got, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 600 {
		t.Fatalf("rows = %d, want 600 (a shift never adds or drops rows)", len(rows))
	}
	last := rows[len(rows)-1].FundingTime
	if last > now.UnixMilli() || now.UnixMilli()-last >= 8*3600*1000 {
		t.Fatalf("newest row %v is not the last settlement at or before now %v", time.UnixMilli(last), now)
	}
	if (last-newest)%(8*3600*1000) != 0 {
		t.Fatalf("shift %d is not a whole number of settlement periods", last-newest)
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].FundingTime-rows[i-1].FundingTime != 8*3600*1000 {
			t.Fatalf("spacing changed at row %d", i)
		}
	}
	if rows[0].FundingRate != "0.00010000" {
		t.Fatalf("rate changed: %s", rows[0].FundingRate)
	}
	// 600 rows reach 199 days back: 6 months are covered for as long as the newest row is current.
	if age := now.Sub(time.UnixMilli(rows[0].FundingTime)); age < 190*24*time.Hour {
		t.Fatalf("oldest row is only %v old", age)
	}
}

func TestFreshFundingHistory_OKXShiftsAndPages(t *testing.T) {
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	body := []byte(okxHistoryBody(282, 1794988800000))
	path := "/api/v5/public/funding-rate-history"

	type page struct {
		Data []struct {
			FundingTime string `json:"fundingTime"`
		} `json:"data"`
	}
	read := func(q url.Values) []int64 {
		t.Helper()
		var p page
		if err := json.Unmarshal(freshFundingHistory("okx", path, q, body, now), &p); err != nil {
			t.Fatal(err)
		}
		var ts []int64
		for _, r := range p.Data {
			var v int64
			fmt.Sscan(r.FundingTime, &v)
			ts = append(ts, v)
		}
		return ts
	}

	first := read(url.Values{"limit": {"100"}})
	if len(first) != 100 {
		t.Fatalf("first page = %d rows, want 100", len(first))
	}
	if first[0] > now.UnixMilli() || now.UnixMilli()-first[0] >= 8*3600*1000 {
		t.Fatalf("newest row %v is not the last settlement at or before now", time.UnixMilli(first[0]))
	}
	// walk the pages the way the adapter does: after = the oldest row of the page before
	all := append([]int64{}, first...)
	cursor := first[len(first)-1]
	for {
		next := read(url.Values{"limit": {"100"}, "after": {fmt.Sprint(cursor)}})
		if len(next) == 0 {
			break
		}
		if next[0] >= cursor {
			t.Fatalf("page after %d starts at %d: not older", cursor, next[0])
		}
		all = append(all, next...)
		if len(next) < 100 {
			break
		}
		cursor = next[len(next)-1]
	}
	if len(all) != 282 {
		t.Fatalf("paged rows = %d, want 282 (each row exactly once)", len(all))
	}
	seen := map[int64]bool{}
	for _, v := range all {
		if seen[v] {
			t.Fatalf("row %d returned twice", v)
		}
		seen[v] = true
	}
	// default limit is OKX's 100
	if got := read(nil); len(got) != 100 {
		t.Fatalf("no limit: %d rows, want 100", len(got))
	}
	if got := read(url.Values{"limit": {"7"}}); len(got) != 7 {
		t.Fatalf("limit 7: %d rows", len(got))
	}
}

func TestFreshFundingHistory_OtherRoutesAndBadBodiesAreUntouched(t *testing.T) {
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	body := []byte(binanceHistoryBody(3, 1794988800000))
	for _, c := range []struct{ venue, path string }{
		{"binance", "/fapi/v1/premiumIndex"}, {"binance", "/api/v3/klines"}, {"okx", "/api/v5/public/funding-rate"}, {"bitkub", "/fapi/v1/fundingRate"},
	} {
		if got := freshFundingHistory(c.venue, c.path, nil, body, now); string(got) != string(body) {
			t.Errorf("%s %s was changed", c.venue, c.path)
		}
	}
	for _, bad := range []string{`not json`, `{"code":"0"}`, `[]`, `{"code":"0","data":[{"fundingTime":"abc"}]}`} {
		_ = freshFundingHistory("okx", "/api/v5/public/funding-rate-history", nil, []byte(bad), now)
		_ = freshFundingHistory("binance", "/fapi/v1/fundingRate", nil, []byte(bad), now)
	}
	// A recording newer than the clock is left alone.
	future := []byte(binanceHistoryBody(2, now.Add(24*time.Hour).UnixMilli()))
	if got := freshFundingHistory("binance", "/fapi/v1/fundingRate", nil, future, now); string(got) != string(future) {
		t.Error("a recording from the future was shifted")
	}
}

// The developer sandbox plays a funding-history fixture back ending at the wall clock; the
// stored recording is not modified.
func TestRouterPlaysFundingHistoryFixturesBackFresh(t *testing.T) {
	body := binanceHistoryBody(50, 1794988800000)
	store := tickerFixtureStore("binance", "/fapi/v1/fundingRate", body)
	srv := httptest.NewServer(BuildRouter(store))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/__sbx__/binance/fapi.binance.com/fapi/v1/fundingRate?symbol=BTCUSDT")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var rows []struct {
		FundingTime int64 `json:"fundingTime"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) != 50 {
		t.Fatalf("answer: %v rows=%d body=%.200s", err, len(rows), raw)
	}
	age := time.Since(time.UnixMilli(rows[len(rows)-1].FundingTime))
	if age < 0 || age >= 8*time.Hour+time.Minute {
		t.Fatalf("newest settlement is %v old, want under one funding period", age)
	}
	if fx := store.GetFixtures("binance"); string(fx[0].Response.Body) != body {
		t.Fatal("the stored recording was modified")
	}
	// The lab's chain answers the recording byte for byte.
	chain := NewChain(store)
	req := httptest.NewRequest("GET", "/x/fapi/v1/fundingRate?symbol=BTCUSDT", nil)
	if resp2, ok := chain.Respond("binance", "GET", "/fapi/v1/fundingRate", req); !ok || string(resp2.Body) != body {
		t.Fatalf("the chain's fixture stage = %v %v, want the recording byte for byte", ok, resp2)
	}
}
