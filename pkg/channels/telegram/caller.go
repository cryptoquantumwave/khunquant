package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	ta "github.com/mymmrac/telego/telegoapi"

	"github.com/cryptoquantumwave/khunquant/pkg/utils"
)

const (
	// defaultCallTimeout limits a Bot API call that uploads nothing.
	defaultCallTimeout = 30 * time.Second
	// defaultUploadTimeout limits a call that uploads a file: the Bot API takes
	// up to 50 MB, which needs this long at about 0.7 Mbit/s.
	defaultUploadTimeout = 10 * time.Minute
	// defaultPollMargin is what getUpdates gets on top of its long-poll timeout.
	defaultPollMargin = 10 * time.Second

	dialTimeout         = 10 * time.Second
	tlsHandshakeTimeout = 10 * time.Second
)

// boundedCaller gives every Bot API call a time limit and keeps the bot token,
// which is part of the request URL, out of the errors it returns. A caller's
// earlier deadline still applies.
type boundedCaller struct {
	next  ta.Caller
	token string

	callTimeout   time.Duration
	uploadTimeout time.Duration
	pollMargin    time.Duration

	// How getUpdates was answered since the polling loop last asked. telego
	// only closes the update channel, so this is where the answer can be seen.
	pollMu      sync.Mutex
	pollOK      bool
	pollRefusal *ta.Error
}

// newBoundedCaller talks to the Bot API over net/http. telego's default fasthttp
// caller is not used: it ignores cancellation, and its deadline does not cover a
// TLS handshake that the server never answers.
func newBoundedCaller(token string, proxy func(*http.Request) (*url.URL, error)) *boundedCaller {
	// No ForceAttemptHTTP2: over HTTP/1.1 a timed out request drops its
	// connection, so a dead one is never reused.
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:               proxy,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: tlsHandshakeTimeout,
		IdleConnTimeout:     90 * time.Second,
	}
	if proxy == nil {
		// IPv4 only, as telego's default caller does: on a network whose IPv6
		// connects and then goes silent, a dual-stack dial never falls back.
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network == "tcp" {
				network = "tcp4"
			}
			return dialer.DialContext(ctx, network, addr)
		}
	}
	utils.GuardTransport(transport)

	return &boundedCaller{
		next: ta.HTTPCaller{Client: &http.Client{
			Transport: transport,
			// The Bot API does not redirect; following one would pass the URL on.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}},
		token:         token,
		callTimeout:   defaultCallTimeout,
		uploadTimeout: defaultUploadTimeout,
		pollMargin:    defaultPollMargin,
	}
}

// Call implements telegoapi.Caller.
func (b *boundedCaller) Call(ctx context.Context, apiURL string, data *ta.RequestData) (*ta.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, b.limit(apiURL, data))
	defer cancel()

	resp, err := b.next.Call(ctx, apiURL, data)
	if err != nil {
		return nil, redactToken(err, b.token)
	}
	if strings.HasSuffix(apiURL, "/getUpdates") {
		b.recordPoll(resp)
	}
	return resp, nil
}

func (b *boundedCaller) recordPoll(resp *ta.Response) {
	b.pollMu.Lock()
	defer b.pollMu.Unlock()
	if resp.Ok {
		b.pollOK = true
	} else {
		b.pollRefusal = resp.Error
	}
}

// takePollResult says whether a getUpdates succeeded since the last call, and
// what Telegram answered if it refused one. A nil caller has seen neither.
func (b *boundedCaller) takePollResult() (succeeded bool, refusal *ta.Error) {
	if b == nil {
		return false, nil
	}
	b.pollMu.Lock()
	defer b.pollMu.Unlock()
	succeeded, refusal = b.pollOK, b.pollRefusal
	b.pollOK, b.pollRefusal = false, nil
	return succeeded, refusal
}

func (b *boundedCaller) limit(apiURL string, data *ta.RequestData) time.Duration {
	if data != nil && data.BodyStream != nil {
		return b.uploadTimeout
	}
	if !strings.HasSuffix(apiURL, "/getUpdates") {
		return b.callTimeout
	}
	var params struct {
		Timeout int `json:"timeout"`
	}
	if data != nil {
		// An unreadable body leaves the margin alone as the limit.
		_ = json.Unmarshal(data.BodyRaw, &params)
	}
	return time.Duration(params.Timeout)*time.Second + b.pollMargin
}

// redactedError is an error whose text had the bot token in it. It has no Unwrap,
// so the original, with the request URL, cannot be reached through it.
type redactedError struct {
	text  string
	cause error
}

func (e *redactedError) Error() string { return e.text }

func (e *redactedError) Is(target error) bool { return errors.Is(e.cause, target) }

// Timeout says whether the cause was a time limit, as a TLS handshake's is.
func (e *redactedError) Timeout() bool {
	var t interface{ Timeout() bool }
	return errors.As(e.cause, &t) && t.Timeout()
}

func redactToken(err error, token string) error {
	text := err.Error()
	if token == "" || !strings.Contains(text, token) {
		return err
	}
	return &redactedError{text: strings.ReplaceAll(text, token, "<token>"), cause: err}
}
