package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// TestDefaultWorldDeltaNeutralScan runs scan_delta_neutral_opportunities against the shipped
// fixtures, default and long-window, on both exchanges, and fails on any "no fixture
// configured" answer. The scan was the one read path that could not run in the developer
// sandbox: its batch funding fetch (Binance premiumIndex with no symbol, OKX funding-rate
// with instId=ANY) had no fixture, and its history needs 6 months (Binance) / 3 months (OKX).
//
// The CMC listing is served by a loopback server, so nothing leaves the machine.
func TestDefaultWorldDeltaNeutralScan(t *testing.T) {
	requireProxyRecorder(t)
	store := sandbox.NewStore()
	dir := getFixturesDir(t)
	if err := store.Load(dir); err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	// A missing directory loads as "nothing to serve": say so here, not as a confusing miss later.
	if len(store.GetFixtures("binance")) == 0 || len(store.GetFixtures("okx")) == 0 {
		t.Fatalf("no binance/okx fixtures loaded from %s", dir)
	}
	server := sandbox.NewServer(store)
	state := sandbox.NewStateManager()
	sandbox.SeedDevDefaults(store, state)
	server.SetResponder(sandbox.NewStatefulSimulator(state))

	var mu sync.Mutex
	var misses []string
	var pagedFunding int // Binance funding-history requests that carry an endTime: the second page on
	server.SetHandlerWrap(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mw := &worldMissWriter{ResponseWriter: w, status: http.StatusOK}
			if strings.HasSuffix(r.URL.Path, "/fapi/v1/fundingRate") && r.URL.Query().Get("endTime") != "" {
				mu.Lock()
				pagedFunding++
				mu.Unlock()
			}
			next.ServeHTTP(mw, r)
			if mw.status == http.StatusNotFound {
				mu.Lock()
				misses = append(misses, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
				mu.Unlock()
			}
		})
	})
	if err := server.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	sandbox.SetGlobalState(true, server.BaseURL())
	// The broker registry caches adapters per (provider, account): one built against an earlier
	// test's server would be refused here.
	exchanges.ResetInstanceCache()
	broker.ResetInstanceCache()
	t.Cleanup(func() {
		sandbox.SetGlobalState(false, "")
		exchanges.ResetInstanceCache()
		broker.ResetInstanceCache()
		server.Stop()
	})
	cfg := placeholderConfig(t)

	cmc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"cryptoCurrencyList": []map[string]any{
			{"symbol": "BTC", "cmcRank": 1}, {"symbol": "ETH", "cmcRank": 2},
		}}})
	}))
	defer cmc.Close()

	run := func(args map[string]any) string {
		t.Helper()
		args["cmc_base_url"] = cmc.URL
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		res := tools.NewScanDeltaNeutralOpportunitiesTool(cfg).Execute(ctx, args)
		if res.IsError {
			t.Fatalf("scan %v failed: %s", args, res.ForLLM)
		}
		return res.ForUser
	}
	// row returns the fields of the table row of exchange/asset.
	row := func(out, exch, asset string) []string {
		t.Helper()
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) > 4 && f[1] == exch && f[2] == asset {
				return f
			}
		}
		t.Fatalf("no %s %s row in:\n%s", exch, asset, out)
		return nil
	}

	// Default scan, both exchanges: BTC 0.01%/8h = 10.95% APR, ETH 0.008%/8h = 8.76% (the world's funding).
	def := run(map[string]any{"provider": "all"})
	for _, c := range []struct{ exch, asset, apr string }{{"binance", "BTC", "10.95"}, {"binance", "ETH", "8.76"}, {"okx", "BTC", "10.95"}, {"okx", "ETH", "8.76"}} {
		if f := row(def, c.exch, c.asset); f[6] != c.apr {
			t.Errorf("default scan %s %s APR = %s, want %s", c.exch, c.asset, f[6], c.apr)
		}
	}

	// Long-window scan: Binance covers 3M and 6M; OKX keeps ~94 days, so 3M is a number and 6M is '-'.
	lng := run(map[string]any{"provider": "all", "sort_by": "apr_6m"})
	// Rank Exch Asset Futures Spot APR% 3M-APR% 6M-APR% 3M-Earn% 6M-Earn% 3M-Comb% 6M-Comb% Label
	for _, c := range []struct{ exch, asset, apr string }{{"binance", "BTC", "10.95"}, {"binance", "ETH", "8.76"}} {
		f := row(lng, c.exch, c.asset)
		if f[6] != "+"+c.apr || f[7] != "+"+c.apr {
			t.Errorf("long scan %s %s 3M/6M = %s/%s, want +%s/+%s", c.exch, c.asset, f[6], f[7], c.apr, c.apr)
		}
	}
	for _, c := range []struct{ asset, apr string }{{"BTC", "10.95"}, {"ETH", "8.76"}} {
		f := row(lng, "okx", c.asset)
		if f[6] != "+"+c.apr || f[7] != "-" {
			t.Errorf("long scan okx %s 3M/6M = %s/%s, want +%s/-", c.asset, f[6], f[7], c.apr)
		}
	}
	if !strings.Contains(lng, "okx serves only ~94 days of funding history") {
		t.Errorf("long scan lacks the OKX history-cap note:\n%s", lng)
	}

	// The sandbox serves 500 funding rows to a request with no startTime, as Binance does, so a 6M
	// figure takes a second page: it is what the long scan shows only if the adapter pages.
	mu.Lock()
	paged := pagedFunding
	mu.Unlock()
	if paged == 0 {
		t.Errorf("no Binance funding-history request carried an endTime: the 6M window was read from one page")
	}

	// Binance on its own, and the combined sort (earn history is partly missing in the world: '-', not an error).
	run(map[string]any{"provider": "binance", "sort_by": "apr_3m"})
	run(map[string]any{"provider": "okx", "sort_by": "combined_apy_6m"})

	// The batch premiumIndex fixture must not answer a per-symbol request for an unknown symbol
	// (that would be another symbol's data), nor the OKX batch one a swap with no fixture.
	if fx := store.FindFixture("binance", "GET", "/fapi/v1/premiumIndex", map[string][]string{"symbol": {"XRPUSDT"}}); fx != nil {
		t.Errorf("premiumIndex?symbol=XRPUSDT is answered by a fixture (%v)", fx.Query)
	}
	if fx := store.FindFixture("binance", "GET", "/fapi/v1/premiumIndex", nil); fx == nil || len(fx.QueryAbsent) == 0 {
		t.Errorf("the batch premiumIndex fixture should be the one answering a request with no symbol: %+v", fx)
	}
	if fx := store.FindFixture("okx", "GET", "/api/v5/public/funding-rate", map[string][]string{"instId": {"XRP-USDT-SWAP"}}); fx != nil {
		t.Errorf("funding-rate?instId=XRP-USDT-SWAP is answered by a fixture (%v)", fx.Query)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(misses) != 0 {
		t.Errorf("the scan hit routes the sandbox cannot answer: %s", strings.Join(misses, "\n"))
	}
}
