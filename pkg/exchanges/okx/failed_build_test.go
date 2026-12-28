package okx

import (
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// marketsServer stands in for OKX, and refuses everything until down is set to false.
func marketsServer(t *testing.T) *atomic.Bool {
	t.Helper()
	down := &atomic.Bool{}
	down.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		data := `[]`
		if strings.HasSuffix(r.URL.Path, "/public/instruments") && r.URL.Query().Get("instType") == "SPOT" {
			data = `[{"instType":"SPOT","instId":"BTC-USDT","baseCcy":"BTC","quoteCcy":"USDT",` +
				`"tickSz":"0.1","lotSz":"0.00001","minSz":"0.00001","state":"live"}]`
		}
		_, _ = w.Write([]byte(`{"code":"0","msg":"","data":` + data + `}`))
	}))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })
	return down
}

func account(key string) config.OKXExchangeAccount {
	return config.OKXExchangeAccount{
		ExchangeAccount: config.ExchangeAccount{
			APIKey: *config.NewSecureString(key), Secret: *config.NewSecureString("secret"),
		},
		Passphrase: *config.NewSecureString("phrase"),
	}
}

// settled polls until at most want goroutines run, and returns the last count.
func settled(want int) int {
	http.DefaultClient.CloseIdleConnections()
	n := runtime.NumGoroutine()
	for deadline := time.Now().Add(10 * time.Second); n > want && time.Now().Before(deadline); n = runtime.NumGoroutine() {
		time.Sleep(20 * time.Millisecond)
	}
	return n
}

// Every failed build used to strand two ccxt clients, and their goroutines, for ever.
func TestFailedBuildsReuseTheirClients(t *testing.T) {
	down := marketsServer(t)

	fail := func() {
		if _, err := NewOKXExchange(account("good"), false); err == nil ||
			!strings.Contains(err.Error(), "okx: load markets") {
			t.Errorf("build during an outage: err = %v, want a market load error", err)
		}
	}
	fail()
	base := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); fail() }()
	}
	wg.Wait()
	// Idle HTTP connections and finished helpers go away; 8 more pairs (32 and up) would not.
	if n := settled(base + 10); n > base+10 {
		t.Errorf("goroutines went from %d to %d over 8 failed builds", base, n)
	}

	down.Store(false)
	ex, err := NewOKXExchange(account("good"), false)
	if err != nil {
		t.Fatalf("build after the outage: %v", err)
	}
	if markets, err := ex.client.LoadMarkets(); err != nil || len(markets) == 0 {
		t.Fatalf("the reused client has %d markets (err %v), want them loaded", len(markets), err)
	}
}

func TestFailedBuildDoesNotHoldBackCorrectedKeys(t *testing.T) {
	down := marketsServer(t)

	if _, err := NewOKXExchange(account("wrong"), false); err == nil {
		t.Fatal("a build during an outage must fail")
	}
	down.Store(false)
	ex, err := NewOKXExchange(account("good"), false)
	if err != nil {
		t.Fatalf("build with the corrected key: %v", err)
	}
	if ex.client.ApiKey != "good" {
		t.Error("the corrected key did not reach the client")
	}
}
