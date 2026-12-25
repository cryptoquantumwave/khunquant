package webull

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// newTestExchange builds a WebullExchange wrapping an adapter pointed at
// server, matching the newOptionTestAdapter / newTestClient patterns used
// elsewhere in this package's tests.
func newTestExchange(t *testing.T, server *httptest.Server) *WebullExchange {
	t.Helper()
	return &WebullExchange{adapter: newOptionTestAdapter(t, server)}
}

func TestWebullExchange_Name(t *testing.T) {
	ex := &WebullExchange{adapter: &webullAdapter{}}
	if ex.Name() != Name {
		t.Errorf("Name() = %q, want %q", ex.Name(), Name)
	}
}

func TestWebullExchange_SupportedWalletTypes(t *testing.T) {
	ex := &WebullExchange{adapter: &webullAdapter{}}
	types := ex.SupportedWalletTypes()
	if len(types) == 0 {
		t.Error("expected non-empty supported wallet types")
	}
}

func TestWebullExchange_SupportedQuotes(t *testing.T) {
	ex := &WebullExchange{adapter: &webullAdapter{}}
	quotes := ex.SupportedQuotes()
	if len(quotes) != 1 || quotes[0] != "USD" {
		t.Errorf("expected [\"USD\"], got %v", quotes)
	}
}

func TestWebullExchange_GetBalances_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		switch r.URL.Path {
		case endpointTokenCreate:
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		case endpointBalance:
			json.NewEncoder(w).Encode(BalanceResponse{
				AccountCurrencyAssets: []CurrencyAsset{
					{Currency: "USD", CashBalance: "1000.50"},
				},
			})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	balances, err := ex.GetBalances(context.Background())
	if err != nil {
		t.Fatalf("GetBalances failed: %v", err)
	}
	if len(balances) != 1 || balances[0].Asset != "USD" || balances[0].Free != 1000.50 {
		t.Errorf("unexpected balances: %+v", balances)
	}
}

func TestWebullExchange_GetBalances_Error(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case endpointTokenCreate:
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		case endpointBalance:
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"msg": "internal error"})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	fastRetries(t)
	if _, err := ex.GetBalances(context.Background()); err == nil {
		t.Fatal("expected error propagated from adapter.GetBalances")
	}
}

func TestWebullExchange_GetWalletBalances_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		switch r.URL.Path {
		case endpointTokenCreate:
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		case endpointBalance:
			json.NewEncoder(w).Encode(BalanceResponse{
				AccountCurrencyAssets: []CurrencyAsset{
					{Currency: "USD", CashBalance: "500.00", BuyingPower: "1000.00"},
				},
			})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	balances, err := ex.GetWalletBalances(context.Background(), "cash")
	if err != nil {
		t.Fatalf("GetWalletBalances failed: %v", err)
	}
	if len(balances) != 1 || balances[0].WalletType != "cash" || balances[0].Extra["buying_power"] != "1000.00" {
		t.Errorf("unexpected wallet balances: %+v", balances)
	}
}

// The figures Webull gives beside a currency's cash count the holdings: they do not travel
// with the cash, where they were taken for its value.
func TestWebullExchange_CashCarriesNoHoldingsValue(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case endpointTokenCreate:
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		case endpointBalance:
			json.NewEncoder(w).Encode(BalanceResponse{AccountCurrencyAssets: []CurrencyAsset{
				{Currency: "USD", CashBalance: "1000", MarketValue: "130", NetLiquidationValue: "1130", BuyingPower: "900"},
				{Currency: "THB", CashBalance: "5", MarketValue: "130", NetLiquidationValue: "135", BuyingPower: "5"},
			}})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	balances, err := ex.GetWalletBalances(context.Background(), "cash")
	if err != nil || len(balances) != 2 {
		t.Fatalf("balances = %+v, %v", balances, err)
	}
	for _, b := range balances {
		if len(b.Extra) != 1 || b.Extra["buying_power"] == "" {
			t.Errorf("%s cash carries %v, want its buying power only", b.Asset, b.Extra)
		}
	}
	if ex.ValuationRevision() == "" {
		t.Error("the change of valuation is not marked: a stored total would be compared with a new one")
	}
}

func TestWebullExchange_GetWalletBalances_Error(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case endpointTokenCreate:
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		case endpointBalance:
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"msg": "internal error"})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	fastRetries(t)
	if _, err := ex.GetWalletBalances(context.Background(), "cash"); err == nil {
		t.Fatal("expected error propagated from adapter.GetWalletBalances")
	}
}

func TestWebullExchange_FetchPrice(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == endpointTokenCreate {
			json.NewEncoder(w).Encode(TokenResponse{Token: "test-token", Expires: 9999999999999, Status: "NORMAL"})
		}
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	// Unsupported quote currency is rejected without any further HTTP calls,
	// exercising the delegation + error-propagation path end-to-end.
	if _, err := ex.FetchPrice(context.Background(), "AAPL", "EUR"); err == nil {
		t.Fatal("expected error for unsupported quote currency")
	}
}

func TestWebullExchange_SessionInfo_Delegates(t *testing.T) {
	ex := &WebullExchange{adapter: &webullAdapter{client: &Client{}}}
	ex.adapter.client.token = "cached-token"
	ex.adapter.client.tokenStatus = TokenStatusNormal
	ex.adapter.client.tokenExpiry = time.Now().Add(time.Hour)

	status, expiresAt := ex.SessionInfo()
	if status != TokenStatusNormal {
		t.Errorf("status = %q, want %q", status, TokenStatusNormal)
	}
	if !expiresAt.Equal(ex.adapter.client.tokenExpiry) {
		t.Errorf("expiresAt = %v, want %v", expiresAt, ex.adapter.client.tokenExpiry)
	}
}

// TestWebullExchange_Reconnect_ShortCircuitsWhenAlreadyNormal verifies that
// Reconnect does not hit the network (and so cannot downgrade a live
// session back to PENDING) when the cached session is already NORMAL and
// not close to expiring.
func TestWebullExchange_Reconnect_ShortCircuitsWhenAlreadyNormal(t *testing.T) {
	var createCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == endpointTokenCreate {
			createCalls++
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(TokenResponse{Token: "fresh-token", Expires: 9999999999999, Status: "NORMAL"})
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	ex.adapter.client.token = "already-normal-token"
	ex.adapter.client.tokenStatus = TokenStatusNormal
	ex.adapter.client.tokenExpiry = time.Now().Add(24 * time.Hour)

	status, err := ex.Reconnect(context.Background())
	if err != nil {
		t.Fatalf("Reconnect failed: %v", err)
	}
	if status != TokenStatusNormal {
		t.Errorf("status = %q, want %q", status, TokenStatusNormal)
	}
	if createCalls != 0 {
		t.Errorf("expected Reconnect to short-circuit without calling token/create, got %d calls", createCalls)
	}
}

// TestWebullExchange_Reconnect_CallsThroughWhenNotNormal verifies Reconnect
// still performs a real token/create when there is no live NORMAL session
// (the common case: first connect, or after PENDING/INVALID/EXPIRED).
func TestWebullExchange_Reconnect_CallsThroughWhenNotNormal(t *testing.T) {
	var createCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == endpointTokenCreate {
			createCalls++
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(TokenResponse{Token: "fresh-token", Expires: 9999999999999, Status: "PENDING"})
	}))
	defer server.Close()

	ex := newTestExchange(t, server)
	// No cached session at all — the zero-value client state.

	status, err := ex.Reconnect(context.Background())
	if err != nil {
		t.Fatalf("Reconnect failed: %v", err)
	}
	if status != "PENDING" {
		t.Errorf("status = %q, want PENDING", status)
	}
	if createCalls != 1 {
		t.Errorf("expected exactly one token/create call, got %d", createCalls)
	}
}
