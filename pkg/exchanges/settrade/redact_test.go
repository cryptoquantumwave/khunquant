package settrade

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

const testAPIKey = "MadeUpKeyId12345"


func redactTestClient(t *testing.T, rt roundTripFunc) *SettradeClient {
	t.Helper()
	key, err := loadPrivateKey(sandbox.PlaceholderSettradeSecret)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.SettradeExchangeAccount{BrokerID: "023", AppCode: "ALGO_EQ", AccountNo: "1234567"}
	cfg.APIKey = *config.NewSecureString(testAPIKey)
	cfg.Secret = *config.NewSecureString(sandbox.PlaceholderSettradeSecret)
	cfg.PIN = *config.NewSecureString("918273")
	return &SettradeClient{cfg: cfg, privateKey: key, httpClient: &http.Client{Transport: rt}}
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func assertGone(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("want an error")
	}
	for _, s := range secrets {
		if s == "" {
			t.Fatal("test bug: empty secret")
		}
		if strings.Contains(err.Error(), s) {
			t.Errorf("error holds the credential %q: %v", s, err)
		}
	}
}

func assertKept(t *testing.T, err error, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error lost %q: %v", s, err)
		}
	}
}

func TestLoginRefusalKeepsAPIKeyOut(t *testing.T) {
	for _, echoed := range []string{testAPIKey, "SomeOtherKey9876"} {
		c := redactTestClient(t, func(*http.Request) (*http.Response, error) {
			msg := "Forbidden access for BrokerId[023] AppCode[ALGO_EQ] ApiKey[" + echoed +
				"] or Username[owner-login] Reason[User API Key has been expired]"
			b, _ := json.Marshal(map[string]string{"code": "OA-LOGIN-003", "message": msg})
			return reply(http.StatusForbidden, string(b)), nil
		})
		_, err := c.FetchPortfolio(context.Background())
		assertGone(t, err, echoed, "owner-login")
		assertKept(t, err, "OA-LOGIN-003", "BrokerId[023]", "AppCode[ALGO_EQ]", "Reason[User API Key has been expired]")
	}
}

func TestRawBodyErrorKeepsCredentialsOut(t *testing.T) {
	var signature string
	c := redactTestClient(t, func(r *http.Request) (*http.Response, error) {
		sent, _ := io.ReadAll(r.Body)
		var req loginRequest
		_ = json.Unmarshal(sent, &req)
		signature = req.Signature
		return reply(http.StatusBadGateway, "bad gateway: "+string(sent)+" "+
			sandbox.PlaceholderSettradeSecret+" ApiKey[SomeOtherKey9876] pin=918273"), nil
	})
	_, err := c.FetchPortfolio(context.Background())
	assertGone(t, err, testAPIKey, signature, sandbox.PlaceholderSettradeSecret, "SomeOtherKey9876", "918273")
	assertKept(t, err, "HTTP 502", "bad gateway")
}

func TestErrorKeepsTokensOut(t *testing.T) {
	c := redactTestClient(t, func(r *http.Request) (*http.Response, error) {
		return reply(http.StatusInternalServerError,
			"echo "+r.Header.Get("Authorization")+" made-up-refresh-token"), nil
	})
	c.refreshToken = "made-up-refresh-token"
	assertGone(t, c.refreshTokens(context.Background()), "made-up-refresh-token")

	c.accessToken = "made-up-access-token"
	err := c.doRequest(context.Background(), http.MethodGet, baseURL, "/x", nil, nil, nil, true)
	assertGone(t, err, "made-up-access-token", "made-up-refresh-token")
}

func TestTransportErrorKeepsCredentialsOutAndItsCause(t *testing.T) {
	c := redactTestClient(t, func(*http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})
	err := c.doRequest(context.Background(), http.MethodGet, baseURL, "/x",
		map[string][]string{"apiKey": {testAPIKey}}, nil, nil, false)
	assertGone(t, err, testAPIKey)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the cause is lost: %v", err)
	}
}
