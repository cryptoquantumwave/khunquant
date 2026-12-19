package sandbox

import (
	"encoding/json"
	"net/url"
	"testing"
)

// A fixture with query_absent answers only a request that lacks those keys, so a batch
// route does not also answer a per-symbol request for a symbol that has no fixture.
func TestFindFixture_QueryAbsent(t *testing.T) {
	store := NewStore()
	store.SetFixtures("binance", []FixtureEntry{
		{Method: "GET", PathPrefix: "/fapi/v1/premiumIndex", QueryAbsent: []string{"symbol"}, Response: Response{Status: 200, Body: json.RawMessage(`"batch"`)}},
		{Method: "GET", PathPrefix: "/fapi/v1/premiumIndex", Query: map[string]string{"symbol": "BTCUSDT"}, Response: Response{Status: 200, Body: json.RawMessage(`"btc"`)}},
	})
	body := func(q string) string {
		v, _ := url.ParseQuery(q)
		fx := store.FindFixture("binance", "GET", "/fapi/v1/premiumIndex", v)
		if fx == nil {
			return "none"
		}
		return string(fx.Response.Body)
	}
	for _, c := range []struct{ query, want string }{
		{"", `"batch"`},
		{"recvWindow=5000", `"batch"`},
		{"symbol=BTCUSDT", `"btc"`},
		{"symbol=XRPUSDT", "none"}, // an unknown symbol is never answered by the batch fixture
		{"symbol=", "none"},        // present but empty is still present
	} {
		if got := body(c.query); got != c.want {
			t.Errorf("query %q answered %s, want %s", c.query, got, c.want)
		}
	}
	// A missing-path request still reports a path match, so the router words its 404 as a query miss.
	if !store.HasPathMatch("binance", "GET", "/fapi/v1/premiumIndex") {
		t.Error("HasPathMatch lost the path")
	}
}

// query_absent survives the fixture file format.
func TestFixtureEntry_QueryAbsentJSON(t *testing.T) {
	var fe FixtureEntry
	if err := json.Unmarshal([]byte(`{"method":"GET","path_prefix":"/x","query_absent":["symbol"],"response":{"status":200}}`), &fe); err != nil {
		t.Fatal(err)
	}
	if len(fe.QueryAbsent) != 1 || fe.QueryAbsent[0] != "symbol" {
		t.Fatalf("QueryAbsent = %v", fe.QueryAbsent)
	}
	out, _ := json.Marshal(fe)
	if !json.Valid(out) || string(out) == "" {
		t.Fatal("round trip failed")
	}
}
