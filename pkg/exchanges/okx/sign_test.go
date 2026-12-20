package okx

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// The fake sandbox exchange does not check signatures, so only a test that reads
// the headers off the wire notices a request OKX would refuse.
func TestSignedRequestHeadersAreReadable(t *testing.T) {
	const secret = "test-secret"

	var mu sync.Mutex
	var signed []*http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("OK-ACCESS-KEY") != "" {
			mu.Lock()
			signed = append(signed, r.Clone(context.Background()))
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		// LoadMarkets refuses an empty market list.
		if strings.HasSuffix(r.URL.Path, "/public/instruments") && r.URL.Query().Get("instType") == "SPOT" {
			_, _ = w.Write([]byte(`{"code":"0","msg":"","data":[{"instId":"BTC-USDT","instType":"SPOT",` +
				`"baseCcy":"BTC","quoteCcy":"USDT","state":"live","lotSz":"0.00000001","tickSz":"0.1","minSz":"0.00001"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"0","msg":"","data":[]}`))
	}))
	t.Cleanup(srv.Close)

	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })

	creds := config.OKXExchangeAccount{}
	creds.APIKey = *config.NewSecureString("test-key")
	creds.Secret = *config.NewSecureString(secret)
	creds.Passphrase = *config.NewSecureString("test-passphrase")
	ex, err := NewOKXExchange(creds, false)
	if err != nil {
		t.Fatalf("NewOKXExchange: %v", err)
	}

	if _, err := ex.GetWalletBalances(context.Background(), "funding"); err != nil {
		t.Fatalf("GetWalletBalances: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(signed) == 0 {
		t.Fatal("no signed request reached the server")
	}
	for _, r := range signed {
		for name, values := range r.Header {
			if strings.HasPrefix(values[0], "0x") {
				t.Errorf("%s: header %s = %q, a memory address", r.URL.Path, name, values[0])
			}
		}

		ts := r.Header.Get("OK-ACCESS-TIMESTAMP")
		sent, err := time.Parse("2006-01-02T15:04:05.000Z", ts)
		if err != nil {
			t.Errorf("%s: OK-ACCESS-TIMESTAMP = %q, want ISO 8601 with milliseconds", r.URL.Path, ts)
			continue
		}
		if skew := time.Since(sent).Abs(); skew > time.Minute {
			t.Errorf("%s: OK-ACCESS-TIMESTAMP is %s from now", r.URL.Path, skew)
		}

		// OKX checks the signature against the timestamp it receives, over the path
		// without the sandbox prefix.
		path := r.URL.RequestURI()
		if i := strings.Index(path, "/api/v5/"); i >= 0 {
			path = path[i:]
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + r.Method + path))
		want := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		if got := r.Header.Get("OK-ACCESS-SIGN"); got != want {
			t.Errorf("%s: OK-ACCESS-SIGN does not match the timestamp sent", r.URL.Path)
		}
	}
}
