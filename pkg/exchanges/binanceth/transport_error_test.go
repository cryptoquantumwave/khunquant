package binanceth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestSignedRequestTransportErrorKeepsSignatureOut(t *testing.T) {
	b := &BinanceTHExchange{client: &http.Client{Transport: failingTransport{}}, apiKey: "made-up-key", apiSecret: "made-up-secret"}
	for name, call := range map[string]func(context.Context, string) error{
		"get":    func(ctx context.Context, p string) error { return b.signedGet(ctx, p, nil, nil) },
		"post":   func(ctx context.Context, p string) error { return b.signedPost(ctx, p, nil, nil) },
		"delete": func(ctx context.Context, p string) error { return b.signedDelete(ctx, p, nil, nil) },
	} {
		err := call(context.Background(), "/x")
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: err = %v, want one that wraps the cause", name, err)
		}
		if strings.Contains(err.Error(), "signature=") || !strings.Contains(err.Error(), "/x") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
