package bitkub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// placeAgainst sends one limit order through the broker's placer to a fake Bitkub
// that answers both place endpoints with status and body.
func placeAgainst(t *testing.T, side string, status int, body string) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })

	creds := config.ExchangeAccount{}
	creds.APIKey = *config.NewSecureString("test-key")
	creds.Secret = *config.NewSecureString("test-secret")
	ex, err := NewBitkubExchange(creds)
	if err != nil {
		t.Fatal(err)
	}
	price := 24.0
	_, err = broker.PlaceOrderIdempotent(context.Background(), &BitkubBrokerAdapter{BitkubExchange: ex}, broker.OrderRequest{
		Market: broker.OrderMarketSpot, Symbol: "SUI/THB", Type: "limit", Side: side, Amount: 12.5, Price: &price,
	}, "key", 1, time.Now())
	return err
}

// Only the codes Bitkub documents as a refusal of the order say that nothing was
// placed. Every other answer leaves the outcome unknown.
func TestPlaceOrderRefusals(t *testing.T) {
	refused := map[int]string{
		17: "InsufficientFunds", 18: "InsufficientFunds",
		12: "InvalidOrder", 13: "InvalidOrder", 14: "InvalidOrder", 15: "InvalidOrder", 22: "InvalidOrder",
		11: "BadSymbol", 1: "BadRequest",
		2: "AuthenticationError", 3: "AuthenticationError", 4: "AuthenticationError", 5: "AuthenticationError",
		6: "AuthenticationError", 7: "AuthenticationError", 8: "AuthenticationError",
		52: "PermissionDenied", 56: "AccountSuspended", 57: "AccountSuspended",
		25: "OperationRejected", 30: "OperationRejected", 55: "OperationRejected", 61: "OperationRejected",
	}
	for _, side := range []string{"buy", "sell"} {
		for code := 1; code <= 100; code++ {
			err := placeAgainst(t, side, http.StatusOK, fmt.Sprintf(`{"error":%d}`, code))
			if err == nil {
				t.Fatalf("%s %d: no error", side, code)
			}
			typ, typed := broker.CCXTErrorType(err)
			unknown := errors.Is(err, broker.ErrOutcomeUnknown)
			if want, ok := refused[code]; ok {
				if typ != want || unknown {
					t.Errorf("%s %d: type %q unknown %v, want a %s refusal: %v", side, code, typ, unknown, want, err)
				}
			} else if typed || !unknown {
				t.Errorf("%s %d: type %q unknown %v, want an unknown outcome: %v", side, code, typ, unknown, err)
			}
		}
	}
}

func TestPlaceOrderUnreadableAnswersStayUnknown(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"non-200 with a refusal code", http.StatusBadRequest, `{"error":18}`},
		{"server error", http.StatusInternalServerError, `oops`},
		{"not JSON", http.StatusOK, `<html>`},
		{"code is not a number", http.StatusOK, `{"error":"18"}`},
		{"cut short", http.StatusOK, `{"error":18,`},
	} {
		if err := placeAgainst(t, "sell", tc.status, tc.body); !errors.Is(err, broker.ErrOutcomeUnknown) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
