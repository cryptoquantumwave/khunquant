package snapshot

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
)

func TestClassifyError(t *testing.T) {
	const (
		key   = perception.FailKeyRejected
		auth  = perception.FailNeedsReauth
		perm  = perception.FailNotPermitted
		rate  = perception.FailRateLimited
		net   = perception.FailUnreachable
		other = perception.FailUnknown
	)
	ccxt := func(kind, body string) string { return "[ccxtError]::[" + kind + "]::[" + body + "]" }
	for _, tc := range []struct {
		provider, msg string
		want          perception.FailureClass
	}{
		{"okx", ccxt("AuthenticationError", `okx {"msg":"API key doesn't exist","code":"50119"}`), key},
		{"okx", ccxt("AuthenticationError", `okx {"code":"50111"}`), key},
		{"okx", ccxt("PermissionDenied", `okx {"code":"50110","msg":"IP not in whitelist"}`), key},
		{"okx", ccxt("AuthenticationError", `okx {"code":"50112","msg":"Invalid OK-ACCESS-TIMESTAMP"}`), other},
		{"okx", ccxt("InvalidNonce", `okx {"code":"50102"}`), other},
		{"okx", "funding wallet: authentication error", key},
		{"okx", "funding wallet: request timeout", net},
		{"okx", "get wallet balances: balance 1.50119 is odd", other},
		{"okx", "api_key, secret, and passphrase are required for this operation", key},
		{"binance", ccxt("AuthenticationError", `binance {"code":-2015,"msg":"Invalid API-key, IP, or permissions for action."}`), key},
		{"binance", `binance {"code":-1021,"msg":"Timestamp outside of recvWindow"}`, other},
		{"binance", ccxt("RateLimitExceeded", `binance 429`), rate},
		{"binance", ccxt("DDoSProtection", `x`), rate},
		{"binance", ccxt("ExchangeNotAvailable", `x`), net},
		{"binance", ccxt("AccountSuspended", `x`), perm},
		{"binance", `Get "https://api.binance.com/x?apiKey=abc&signature=def": context deadline exceeded`, net},
		{"binance", `Get "https://api.binance.com/x?apiKey=abc": dial tcp: lookup api.binance.com: no such host`, net},
		{"bitkub", `get wallet balances: spot: HTTP 401: {"error":3}`, key},
		{"bitkub", `spot: HTTP 403: {"error":52}`, perm},
		{"bitkub", `spot: request failed: read tcp: connection reset by peer`, net},
		{"bitkub", `spot: bitkub error code "B1234": something`, other},
		{"bitkub", `spot: HTTP 401: {"error":8}`, other},
		{"settrade", `settrade: login: settrade: POST /api/oam/v1/x/login: OA-LOGIN-003 — user not allowed`, perm},
		{"settrade", `settrade: login: settrade: HTTP 401 unauthorized`, key},
		{"settrade", `settrade: HTTP 401 unauthorized`, other},
		{"settrade", `settrade: login: settrade: SET market is closed — Settrade auth service is only available during trading hours`, perception.FailMarketClosed},
		{"settrade", `settrade: GET /x: HTTP 503: down`, net},
		{"settrade", `settrade: app_code is required`, key},
		{"webull", `get wallet balances: webull: account list: exchange session needs re-authentication`, auth},
		{"webull", `webull: GET /x: [401] webull: Insufficient permission (X) (host=h region=th) — Webull app credentials are region-scoped`, perm},
		{"webull", `webull: GET /x: [401] webull: unauthorized (UNAUTHORIZED) (host=h region=th) — a key issued elsewhere`, key},
		{"webull", `webull: GET /x: [429] webull: too many`, rate},
		{"webull", `webull: GET /x: connection error`, net},
		{"okx", "something nobody has seen", other},
		{"", "", other},
	} {
		if got := ClassifyError(tc.provider, tc.msg); got != tc.want {
			t.Errorf("ClassifyError(%q, %q) = %q, want %q", tc.provider, tc.msg, got, tc.want)
		}
	}
}

func TestFailureClassesReadsBothMaps(t *testing.T) {
	r := &CollectResult{
		ErrorsByAccount:       map[string]string{"okx/a": "request timeout"},
		WalletErrorsByAccount: map[string]string{"bitkub/1": `spot: HTTP 401: {"error":3}`},
	}
	got := r.FailureClasses()
	if got["okx/a"] != perception.FailUnreachable || got["bitkub/1"] != perception.FailKeyRejected || len(got) != 2 {
		t.Fatalf("%v", got)
	}
}
