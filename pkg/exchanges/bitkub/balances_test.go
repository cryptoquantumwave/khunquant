package bitkub

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// balancesFrom reads the spot wallet from a fake Bitkub that answers the v4
// balance endpoint with body, and 404 for anything else, as Bitkub now does for
// POST /api/v3/market/balances.
func balancesFrom(t *testing.T, body string) ([]exchanges.WalletBalance, error) {
	t.Helper()
	const secret = "test-secret"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/api/v4/wallet/balances") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error": "Not Found"}`))
			return
		}
		// Bitkub refuses an explicit segment parameter (code 6001).
		if r.URL.RawQuery != "" {
			t.Errorf("query = %q, want none", r.URL.RawQuery)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(r.Header.Get("X-BTK-TIMESTAMP") + "GET/api/v4/wallet/balances"))
		if r.Header.Get("X-BTK-SIGN") != hex.EncodeToString(mac.Sum(nil)) {
			t.Error("X-BTK-SIGN does not match the request")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })

	creds := config.ExchangeAccount{}
	creds.APIKey = *config.NewSecureString("test-key")
	creds.Secret = *config.NewSecureString(secret)
	ex, err := NewBitkubExchange(creds)
	if err != nil {
		t.Fatalf("NewBitkubExchange: %v", err)
	}
	return ex.GetWalletBalances(context.Background(), "spot")
}

func TestSpotBalancesReadFromV4(t *testing.T) {
	got, err := balancesFrom(t, `{"code":"0","message":"success","data":[
		{"currency":"THB","available":"100000.50","reserved":"50000","total":"150000.50"},
		{"currency":"ETH","available":"0","reserved":"0","total":"0"},
		{"currency":"BTC","available":"0","reserved":"0.00000001","total":"0.00000001"}]}`)
	if err != nil {
		t.Fatalf("GetWalletBalances: %v", err)
	}
	want := []exchanges.WalletBalance{
		{Balance: exchanges.Balance{Asset: "THB", Free: 100000.50, Locked: 50000}, WalletType: "spot"},
		{Balance: exchanges.Balance{Asset: "BTC", Free: 0, Locked: 0.00000001}, WalletType: "spot"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("balances = %+v, want %+v", got, want)
	}
}

// A balance that cannot be read must fail the call, never come back as zero or be
// left out: portfolio totals and risk checks would understate the account.
func TestSpotBalancesRefuseBadResponses(t *testing.T) {
	tests := []struct {
		name, body, wantErr string
	}{
		{"error code", `{"code":"A1003-MK","message":"Invalid API key"}`, "A1003-MK"},
		{"no code", `{}`, "bitkub error code"},
		{"no data", `{"code":"0","message":"success"}`, "no balance list"},
		{
			"unreadable amount",
			`{"code":"0","data":[{"currency":"BTC","available":"1,5","reserved":"0"}]}`,
			"BTC",
		},
		{
			"missing amount",
			`{"code":"0","data":[{"currency":"BTC","available":"1"}]}`,
			"BTC",
		},
		{
			"non-finite amount",
			`{"code":"0","data":[{"currency":"BTC","available":"NaN","reserved":"0"}]}`,
			"BTC",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := balancesFrom(t, tt.body)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("GetWalletBalances = (%+v, %v), want an error naming %q", got, err, tt.wantErr)
			}
		})
	}
}
