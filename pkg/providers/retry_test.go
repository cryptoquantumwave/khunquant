package providers

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	anthropicprovider "github.com/cryptoquantumwave/khunquant/pkg/providers/anthropic"
)

// What the providers' errors look like, and what they are.
func TestClassifyError_Momentary(t *testing.T) {
	for _, tc := range []struct {
		msg       string
		reason    FailoverReason
		momentary bool
	}{
		{"antigravity API error (status: 503 UNAVAILABLE): No capacity available for model x on the server", FailoverOverloaded, true},
		{"antigravity API error (UNAVAILABLE): No capacity available for model x on the server", FailoverOverloaded, true},
		{"antigravity rate limit exceeded (status: 429): No capacity available for model x on the server", FailoverOverloaded, true},
		{"antigravity rate limit exceeded (status: 429): Resource has been exhausted (e.g. check quota).", FailoverRateLimit, false},
		{"antigravity rate limit exceeded (status: 429): You have exhausted your capacity on this model. (reset in 2.5s)", FailoverRateLimit, true},
		{"antigravity rate limit exceeded (status: 429): You have exhausted your capacity on this model. (reset in 94h48m42.15s)", FailoverRateLimit, false},
		{"codex API call: OpenAI API error: 429 Too Many Requests (usage_limit_reached : The usage limit has been reached)", FailoverRateLimit, false},
		{"codex API call: OpenAI API error: 429 Too Many Requests (usage_limit_reached : The usage limit has been reached) (retry after 5s)", FailoverRateLimit, false},
		{"codex API call: the response failed (server_error): An error occurred while processing your request.", FailoverOverloaded, true},
		{`codex API call: received error while streaming: {"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded."}`, FailoverOverloaded, true},
		{`claude API call: POST "https://api.anthropic.com/v1/messages": 529  {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, FailoverOverloaded, true},
		{`claude API call: POST "https://api.anthropic.com/v1/messages": 429 Too Many Requests {"type":"error","error":{"type":"rate_limit_error"}} (retry after 7s)`, FailoverRateLimit, true},
		{"service unavailable (503): upstream", FailoverOverloaded, true},
		{"API request failed:\n  Status: 503 (retry after 5s)\n  Body:   x", FailoverOverloaded, true},
		{"API request failed:\n  Status: 503 (retry after 120s)\n  Body:   x", FailoverOverloaded, false},
		{"API request failed:\n  Status: 429\n  Body:   insufficient_quota, try again in 3s", FailoverRateLimit, false},
		{"quota of 500 requests a day exceeded", FailoverRateLimit, false},
		{"usage limit reached, try again in 3 days", FailoverRateLimit, false},
		{"rate limit reached, try again in 3 days", FailoverRateLimit, false},
		{"service unavailable, try again in some time (retry after 120s)", FailoverOverloaded, false},
		{"read tcp 10.20.0.1:61279->172.65.90.20:443: read: connection reset by peer", FailoverNetwork, true},
		{"dial tcp 203.0.113.10:443: connect: connection refused", FailoverNetwork, false},
		{"lookup api.example.com: no such host", FailoverNetwork, false},
		{"lookup api.example.com on 192.168.1.1:53: server misbehaving", FailoverNetwork, true},
		{"lookup api.example.com: Temporary failure in name resolution", FailoverNetwork, true},
		{"dial tcp 203.0.113.10:443: connect: network is unreachable", FailoverNetwork, true},
		{"dial tcp 203.0.113.10:443: connect: no route to host", FailoverNetwork, true},
		{"connect: network is down", FailoverNetwork, true},
		{"x509: certificate has expired or is not yet valid", FailoverNetwork, false},
		{"bad request (400): invalid request format", FailoverFormat, false},
		{"authentication failed (401): check your API key", FailoverAuth, false},
	} {
		fe := ClassifyError(errors.New(tc.msg), "p", "m")
		if fe == nil || fe.Reason != tc.reason || fe.Momentary != tc.momentary {
			t.Errorf("%q\n  = %+v, want %s, momentary %v", tc.msg, fe, tc.reason, tc.momentary)
		}
	}
	dial := func(err error) error {
		return &url.Error{Op: "Post", URL: "https://x.example", Err: &net.OpError{Op: "dial", Net: "tcp", Err: err}}
	}
	for err, want := range map[error]bool{
		dial(&net.DNSError{Err: "server misbehaving", Name: "x.example", IsTemporary: true}):                    true,
		dial(&net.DNSError{Err: "i/o timeout", Name: "x.example", IsTimeout: true}):                             true,
		dial(&net.DNSError{Err: "dial udp 192.168.1.1:53: connect: network is unreachable", Name: "x.example"}): true,
		dial(&net.DNSError{Err: "no such host", Name: "x.example", IsNotFound: true, IsTemporary: true}):        true,
		dial(&net.DNSError{Err: "no such host", Name: "x.example", IsNotFound: true}):                           false,
		dial(syscall.ENETUNREACH):                                                   true,
		dial(syscall.EHOSTUNREACH):                                                  true,
		dial(syscall.ENETDOWN):                                                      true,
		dial(syscall.ECONNREFUSED):                                                  false,
		dial(x509.UnknownAuthorityError{}):                                          false,
		&url.Error{Op: "Post", URL: "https://x.example", Err: io.EOF}:               true,
		fmt.Errorf("failed to send request: %w", syscall.ECONNRESET):                true,
		&url.Error{Op: "Post", URL: "https://x.example", Err: syscall.ECONNREFUSED}: false,
		&url.Error{Op: "Post", URL: "https://x.example", Err: context.Canceled}:     false,
	} {
		if fe := ClassifyError(err, "p", "m"); fe == nil || fe.Reason != FailoverNetwork || fe.Momentary != want {
			t.Errorf("%v = %+v, want network, momentary %v", err, fe, want)
		}
	}
}

func TestNextTry_Waits(t *testing.T) {
	ctx := context.Background()
	between := func(err error, retries int, low, high time.Duration) {
		t.Helper()
		wait, _, ok := NextTry(ctx, err, retries)
		if !ok || wait < low || wait > high {
			t.Errorf("%v, retry %d: wait %s, %v; want %s to %s", err, retries, wait, ok, low, high)
		}
	}
	busy := errors.New("status: 503")
	between(busy, 0, 2*time.Second, 2500*time.Millisecond)
	between(busy, 1, 5*time.Second, 6250*time.Millisecond)
	between(errors.New("status: 503 (retry after 8s)"), 0, 8*time.Second, 10*time.Second)
	between(context.DeadlineExceeded, 0, 5*time.Second, 6250*time.Millisecond)
	if _, reason, ok := NextTry(ctx, busy, MaxRetries); ok || reason != FailoverOverloaded {
		t.Errorf("a try too many: %v, %q", ok, reason)
	}
}

func TestNextTry_Deadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for left, want := range map[time.Duration]bool{11 * time.Second: false, 13 * time.Second: true} {
			ctx, cancel := context.WithTimeout(t.Context(), left)
			if _, _, ok := NextTry(ctx, errors.New("status: 503"), 0); ok != want {
				t.Errorf("with %s left: %v, want %v", left, ok, want)
			}
			cancel()
		}
	})
}

func TestRetry(t *testing.T) {
	for name, tc := range map[string]struct {
		errs  []error
		calls int
		fails bool
	}{
		"busy once":        {[]error{errors.New("status: 503")}, 2, false},
		"busy three times": {[]error{errors.New("status: 503"), errors.New("status: 503"), errors.New("status: 503")}, 3, true},
		"timeout":          {[]error{context.DeadlineExceeded}, 1, true},
		"usage limit":      {[]error{errors.New("the usage limit has been reached")}, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				_, err := Retry(t.Context(), "test", func() (*LLMResponse, error) {
					calls++
					if calls <= len(tc.errs) {
						return nil, tc.errs[calls-1]
					}
					return &LLMResponse{}, nil
				})
				if calls != tc.calls || (err != nil) != tc.fails {
					t.Errorf("%d calls, err %v; want %d, failure %v", calls, err, tc.calls, tc.fails)
				}
			})
		})
	}
}

func TestRetry_EndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start := time.Now()
		_, err := Retry(ctx, "test", func() (*LLMResponse, error) { return nil, errors.New("status: 503") })
		if !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Errorf("err %v after %s, want the cancellation after 1s", err, time.Since(start))
		}
	})
}

// A provider makes one request for one call: what is tried again is decided above it. The
// error carries what that decision reads.
func TestProviders_OneRequestPerCall(t *testing.T) {
	const usageLimit = `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"plus"}}`
	const noCapacity = `{"error":{"code":503,"message":"No capacity available for model x on the server","status":"UNAVAILABLE",
		"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"3s"}]}}`
	const overloaded = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	const failedSSE = "event: response.failed\ndata: " +
		`{"type":"response.failed","sequence_number":1,"response":{"id":"r1","object":"response","status":"failed","error":{"code":"server_error","message":"An error occurred."},"output":[]}}` + "\n\n"
	const errorSSE = "event: error\ndata: " +
		`{"type":"error","sequence_number":1,"code":"server_is_overloaded","message":"Our servers are busy."}` + "\n\n"

	codex := func(base string) LLMProvider {
		p := NewCodexProvider("t", "acc")
		p.client = createOpenAITestClient(base, "t", "acc")
		return p
	}
	antigravity := func(base string) LLMProvider {
		p := NewAntigravityProvider()
		p.baseURL, p.tokenSource = base, func() (string, string, error) { return "t", "proj", nil }
		return p
	}
	claude := func(base string) LLMProvider {
		return &ClaudeProvider{delegate: anthropicprovider.NewProviderWithBaseURL("t", base)}
	}
	compat := func(base string) LLMProvider { return NewHTTPProvider("k", base, "") }

	for name, tc := range map[string]struct {
		provider  func(base string) LLMProvider
		status    int
		header    string
		body      string
		reason    FailoverReason
		momentary bool
		after     time.Duration
		says      string
	}{
		"codex usage limit":      {codex, 429, "", usageLimit, FailoverRateLimit, false, 0, "The usage limit has been reached"},
		"codex 503":              {codex, 503, "4", `{"error":{"message":"busy"}}`, FailoverOverloaded, true, 4 * time.Second, "503"},
		"codex failed response":  {codex, 200, "", failedSSE, FailoverOverloaded, true, 0, "server_error"},
		"codex error event":      {codex, 200, "", errorSSE, FailoverOverloaded, true, 0, "server_is_overloaded"},
		"antigravity capacity":   {antigravity, 503, "", noCapacity, FailoverOverloaded, true, 3 * time.Second, "status: 503 UNAVAILABLE"},
		"anthropic overloaded":   {claude, 529, "6", overloaded, FailoverOverloaded, true, 6 * time.Second, "529"},
		"openai-compatible 502":  {compat, 502, "", `{"error":"bad gateway"}`, FailoverOverloaded, true, 0, "502"},
		"openai-compatible 529+": {compat, 529, "90", overloaded, FailoverOverloaded, false, 90 * time.Second, "529"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				w.Header().Set("Content-Type", "application/json")
				if tc.status == http.StatusOK {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			_, err := tc.provider(srv.URL).Chat(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil, "gpt-5", map[string]any{"max_tokens": 10})
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("err = %v, want it to say %q", err, tc.says)
			}
			if requests != 1 {
				t.Errorf("%d requests for one call, want 1", requests)
			}
			fe := ClassifyError(err, "p", "m")
			if fe == nil || fe.Reason != tc.reason || fe.Momentary != tc.momentary || fe.RetryAfter != tc.after {
				t.Errorf("classified as %+v, want %s, momentary %v, retry after %s", fe, tc.reason, tc.momentary, tc.after)
			}
		})
	}
}

// A command-line agent works with its own tools, approvals off: a run that ended in "overloaded"
// may have changed something, so it is never started a second time.
func TestNextTry_NeverRepeatsAnAgentRun(t *testing.T) {
	for _, stderr := range []string{"connect: network is unreachable", "API Error: 529 overloaded_error", "read: connection reset by peer", "request timed out"} {
		claude := NewClaudeCliProvider(t.TempDir())
		claude.command = createMockCLI(t, "", stderr, 1)
		codex := NewCodexCliProvider(t.TempDir())
		codex.command = createMockCLI(t, "", stderr, 1)
		for name, p := range map[string]LLMProvider{"claude": claude, "codex": codex} {
			_, err := p.Chat(t.Context(), []Message{{Role: "user", Content: "hi"}}, nil, "", nil)
			if err == nil || !strings.Contains(err.Error(), stderr) {
				t.Fatalf("%s: err = %v, want %q in it", name, err, stderr)
			}
			for how, e := range map[string]error{
				"alone":      EnsureClassified(err, "p", "m"),
				"in a chain": &FallbackExhaustedError{Attempts: []FallbackAttempt{{Error: ClassifyError(err, "p", "m")}}},
			} {
				if _, _, ok := NextTry(t.Context(), e, 0); ok {
					t.Errorf("%s, %s: %v would be run again", name, how, err)
				}
			}
		}
	}
}
