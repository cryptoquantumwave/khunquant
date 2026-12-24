package telegram

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
)

var reRetryIn = regexp.MustCompile(`retry_in=(?:\x1b\[[0-9;]*m)?([0-9.]+[a-zµ]+)`)

// retryDelays are the waits the polling loop has logged, in order.
func retryDelays(logs string) []string {
	var out []string
	for _, m := range reRetryIn.FindAllStringSubmatch(logs, -1) {
		out = append(out, m[1])
	}
	return out
}

// refusingPoll is a Bot API whose getUpdates answers with the given statuses in
// turn (0 is an empty success), then hangs.
func refusingPoll(t *testing.T, retryAfter int, codes ...int) (*httptest.Server, func() []time.Time) {
	t.Helper()
	var mu sync.Mutex
	var at []time.Time
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]; method != "getUpdates" {
			result, _ := quietAnswer(method, 0, nil)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
			return
		}
		mu.Lock()
		at = append(at, time.Now())
		n := len(at)
		mu.Unlock()
		if n > len(codes) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		if codes[n-1] == 0 {
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		w.WriteHeader(codes[n-1])
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": false, "error_code": codes[n-1], "description": "refused",
			"parameters": map[string]any{"retry_after": retryAfter},
		})
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), at...)
	}
}

func waitForDelays(t *testing.T, logs *syncBuffer, n int) []string {
	t.Helper()
	require.Eventually(t, func() bool { return len(retryDelays(logs.String())) >= n },
		10*time.Second, 20*time.Millisecond)
	return retryDelays(logs.String())[:n]
}

func TestPollDelayGrowsToTheCap(t *testing.T) {
	logs := captureLogs(t)
	srv, _ := refusingPoll(t, 0, 500, 502, 500, 502, 500)
	startFastChannel(t, srv.URL, bus.NewMessageBus(), func(c *TelegramChannel) {
		assert.Equal(t, 2*time.Minute, c.pollMaxDelay)
		c.pollMaxDelay = 80 * time.Millisecond
	})
	assert.Equal(t, []string{"20ms", "40ms", "80ms", "80ms", "80ms"}, waitForDelays(t, logs, 5))
}

// A bad token or a second poller is not helped by an earlier success.
func TestPollDelayKeepsGrowingWhenRefused(t *testing.T) {
	for _, code := range []int{401, 404, 409} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			logs := captureLogs(t)
			srv, _ := refusingPoll(t, 0, code, 0, code, 0, code)
			startFastChannel(t, srv.URL, bus.NewMessageBus(), nil)

			assert.Equal(t, []string{"20ms", "40ms", "80ms"}, waitForDelays(t, logs, 3))
			assert.Contains(t, logs.String(), "reason=")
			assert.Contains(t, logs.String(), strconv.Itoa(code))
			assert.NotContains(t, logs.String(), strings.SplitN(testToken, ":", 2)[1])
		})
	}
}

func TestPollWaitsForRetryAfter(t *testing.T) {
	logs := captureLogs(t)
	srv, calls := refusingPoll(t, 1, 429)
	startFastChannel(t, srv.URL, bus.NewMessageBus(), nil)

	assert.Equal(t, []string{"1s"}, waitForDelays(t, logs, 1))
	require.Eventually(t, func() bool { return len(calls()) >= 2 }, 5*time.Second, 10*time.Millisecond)
	at := calls()
	assert.GreaterOrEqual(t, at[1].Sub(at[0]), time.Second)
}

// A quiet bot: each drop follows a getUpdates that answered with nothing.
func TestPollDelayResetsAfterEmptyAnswer(t *testing.T) {
	logs := captureLogs(t)
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		if method != "getUpdates" {
			return quietAnswer(method, n, body)
		}
		if n%2 == 1 && n < 8 {
			return []any{}, true
		}
		return nil, false
	})
	startFastChannel(t, f.URL, bus.NewMessageBus(), nil)

	require.Eventually(t, func() bool { return len(retryDelays(logs.String())) >= 3 },
		10*time.Second, 20*time.Millisecond)
	require.Equal(t, []string{"20ms", "20ms", "20ms"}, retryDelays(logs.String())[:3])
}
