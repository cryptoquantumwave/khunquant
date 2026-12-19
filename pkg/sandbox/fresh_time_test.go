package sandbox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFreshTickerTime_StampsOnlyTheTickerRoutes(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	ms := strconv.FormatInt(now.UnixMilli(), 10)

	bin := []byte(`{"symbol":"BTCUSDT","lastPrice":"98000.00","openTime": 1794916800000,"closeTime": 1795003200000,"count":5}`)
	got := string(freshTickerTime("binance", "/api/v3/ticker/24hr", bin, now))
	want := `{"symbol":"BTCUSDT","lastPrice":"98000.00","openTime": ` + strconv.FormatInt(now.Add(-24*time.Hour).UnixMilli(), 10) + `,"closeTime": ` + ms + `,"count":5}`
	if got != want {
		t.Fatalf("binance ticker:\n got %s\nwant %s", got, want)
	}
	if got := string(freshTickerTime("binance", "/fapi/v1/ticker/24hr", bin, now)); !strings.Contains(got, ms) {
		t.Fatalf("binance futures ticker not stamped: %s", got)
	}

	okx := []byte(`{"code":"0","data":[{"instId":"BTC-USDT","last":"98000","ts": "1795003200000"}]}`)
	got = string(freshTickerTime("okx", "/api/v5/market/ticker", okx, now))
	if want := `{"code":"0","data":[{"instId":"BTC-USDT","last":"98000","ts": "` + ms + `"}]}`; got != want {
		t.Fatalf("okx ticker:\n got %s\nwant %s", got, want)
	}

	// Anything else is returned as it was recorded: a trade's own time is not a ticker's.
	for _, c := range []struct{ venue, path string }{
		{"binance", "/api/v3/klines"}, {"binance", "/api/v3/exchangeInfo"}, {"okx", "/api/v5/account/balance"},
		{"okx", "/api/v5/market/candles"}, {"bitkub", "/api/v3/market/ticker"},
	} {
		if got := freshTickerTime(c.venue, c.path, bin, now); string(got) != string(bin) {
			t.Errorf("%s %s was changed: %s", c.venue, c.path, got)
		}
	}
}

func tickerFixtureStore(venue, path string, body string) *Store {
	store := NewStore()
	store.SetFixtures(venue, []FixtureEntry{{
		Method: "GET", PathPrefix: path, Response: Response{Status: 200, Body: json.RawMessage(body)},
	}})
	return store
}

var closeTimeValueRE = regexp.MustCompile(`"closeTime":(\d+)`)

// The developer sandbox plays a recorded ticker back with the current time on it (the
// recording's own time would be refused by the market source as too old); the locked
// lab's chain, whose last stage is the same store, plays it back byte for byte.
func TestRouterPlaysTickerFixturesBackWithTheCurrentTime(t *testing.T) {
	body := `{"symbol":"BTCUSDT","lastPrice":"98000.00","closeTime":1795003200000}`
	store := tickerFixtureStore("binance", "/api/v3/ticker/24hr", body)

	srv := httptest.NewServer(BuildRouter(store))
	defer srv.Close()
	before := time.Now()
	resp, err := http.Get(srv.URL + "/__sbx__/binance/api.binance.com/api/v3/ticker/24hr?symbol=BTCUSDT")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	m := closeTimeValueRE.FindSubmatch(raw)
	if m == nil {
		t.Fatalf("no closeTime in %s", raw)
	}
	got, _ := strconv.ParseInt(string(m[1]), 10, 64)
	if got < before.UnixMilli() || got > time.Now().UnixMilli() {
		t.Fatalf("closeTime = %d, want the time of the request (%d..%d): %s", got, before.UnixMilli(), time.Now().UnixMilli(), raw)
	}
	if !strings.Contains(string(raw), `"lastPrice":"98000.00"`) {
		t.Fatalf("the price changed: %s", raw)
	}
	// The store itself still holds the recording.
	if fx := store.GetFixtures("binance"); !strings.Contains(string(fx[0].Response.Body), "1795003200000") {
		t.Fatalf("the fixture in the store was rewritten: %s", fx[0].Response.Body)
	}

	// The lab's chain: the fixture stage answers with the recording, untouched.
	chain := NewChain(store)
	req := httptest.NewRequest("GET", "/x/api/v3/ticker/24hr?symbol=BTCUSDT", nil)
	resp2, ok := chain.Respond("binance", "GET", "/api/v3/ticker/24hr", req)
	if !ok || string(resp2.Body) != body {
		t.Fatalf("the chain's fixture stage = %v %v, want the recording byte for byte", ok, resp2)
	}
}
