package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/channels"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// fakeAPI is a Bot API server. answer returns the "result" of a method, or false
// to hang until the client gives up.
type fakeAPI struct {
	*httptest.Server
	mu     sync.Mutex
	counts map[string]int
	hung   atomic.Int32 // requests whose client is still waiting
}

type fakeAnswer func(method string, n int, body []byte) (result any, answered bool)

func newFakeAPI(t *testing.T, answer fakeAnswer) *fakeAPI {
	t.Helper()
	f := &fakeAPI{counts: map[string]int{}}
	release := make(chan struct{})
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		f.mu.Lock()
		f.counts[method]++
		n := f.counts[method]
		f.mu.Unlock()
		result, answered := answer(method, n, body)
		if !answered {
			f.hung.Add(1)
			defer f.hung.Add(-1)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}))
	t.Cleanup(func() {
		close(release)
		f.Close()
	})
	return f
}

func (f *fakeAPI) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[method]
}

var fakeMe = map[string]any{"id": 1234567890, "is_bot": true, "first_name": "b", "username": "testbot"}

// quietAnswer answers the calls a started channel makes; getUpdates hangs.
func quietAnswer(method string, _ int, _ []byte) (any, bool) {
	switch method {
	case "getMe":
		return fakeMe, true
	case "getMyCommands":
		return []any{}, true
	case "getUpdates":
		return nil, false
	default:
		return true, true
	}
}

func groupUpdate(id int, text string, entities ...telego.MessageEntity) telego.Update {
	return telego.Update{UpdateID: id, Message: &telego.Message{
		MessageID: id,
		From:      &telego.User{ID: 7, FirstName: "u"},
		Chat:      telego.Chat{ID: -100, Type: "group"},
		Text:      text,
		Entities:  entities,
	}}
}

func startFastChannel(
	t *testing.T, baseURL string, messageBus *bus.MessageBus, set func(*TelegramChannel),
) *TelegramChannel {
	t.Helper()
	clearProxyEnv(t)
	cfg := telegramConfig(baseURL, "")
	cfg.Channels.Telegram.GroupTrigger.MentionOnly = true
	cfg.Channels.Telegram.AllowFrom = []string{"7"}
	ch, err := NewTelegramChannel(cfg, messageBus)
	require.NoError(t, err)
	ch.longPollSeconds = 0
	ch.pollDelay = 20 * time.Millisecond
	ch.identityBackoff = []time.Duration{20 * time.Millisecond}
	ch.identityWait = 200 * time.Millisecond
	ch.stopGrace = 100 * time.Millisecond
	ch.caller.callTimeout = 500 * time.Millisecond
	ch.caller.pollMargin = 500 * time.Millisecond
	if set != nil {
		set(ch)
	}
	require.NoError(t, ch.Start(context.Background()))
	t.Cleanup(func() { _ = ch.Stop(context.Background()) })
	return ch
}

func inbound(t *testing.T, messageBus *bus.MessageBus) bus.InboundMessage {
	t.Helper()
	select {
	case m := <-messageBus.InboundChan():
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("no inbound message")
		return bus.InboundMessage{}
	}
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	logs := &syncBuffer{}
	level := logger.GetLevel()
	logger.SetAdditionalWriter(logs)
	logger.SetLevel(logger.DEBUG)
	t.Cleanup(func() {
		logger.SetAdditionalWriter(nil)
		logger.SetLevel(level)
	})
	return logs
}

const connectedLine = "Telegram bot connected"

func TestNotConnectedWhileTelegramIsSilent(t *testing.T) {
	logs := captureLogs(t)
	startFastChannel(t, "http://"+silentServer(t), bus.NewMessageBus(), nil)
	time.Sleep(time.Second) // several getMe attempts
	assert.Contains(t, logs.String(), "not reachable yet")
	assert.NotContains(t, logs.String(), connectedLine)
}

func TestIdentityRetriedThenGroupMentionRecognized(t *testing.T) {
	logs := captureLogs(t)
	var known atomic.Bool
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		switch method {
		case "getMe":
			if n == 1 {
				return nil, false
			}
			known.Store(true)
			return fakeMe, true
		case "getUpdates":
			if !known.Load() {
				time.Sleep(10 * time.Millisecond)
				return []any{}, true
			}
			var p struct{ Offset int }
			_ = json.Unmarshal(body, &p)
			if p.Offset > 1 {
				return nil, false
			}
			return []any{groupUpdate(1, "@testbot hello",
				telego.MessageEntity{Type: telego.EntityTypeMention, Offset: 0, Length: 8})}, true
		default:
			return quietAnswer(method, n, body)
		}
	})
	messageBus := bus.NewMessageBus()
	ch := startFastChannel(t, f.URL, messageBus, nil)

	got := inbound(t, messageBus)
	assert.Equal(t, "hello", got.Content)
	require.NotNil(t, ch.me.Load())
	assert.Equal(t, "testbot", ch.me.Load().username)
	require.NoError(t, ch.fetchIdentity(context.Background()))
	assert.Equal(t, 1, strings.Count(logs.String(), connectedLine))
}

// While getMe never answers, a group mention is not taken as addressed to the
// bot and a private message still goes through.
func TestUnknownIdentity(t *testing.T) {
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		switch method {
		case "getMe":
			return nil, false
		case "getUpdates":
			// One message a poll: the channel's handlers are not safe to run
			// side by side here.
			if n == 1 {
				return []any{groupUpdate(1, "@testbot hello",
					telego.MessageEntity{Type: telego.EntityTypeMention, Offset: 0, Length: 8})}, true
			}
			if n > 2 {
				return nil, false
			}
			time.Sleep(100 * time.Millisecond)
			private := groupUpdate(2, "private")
			private.Message.Chat = telego.Chat{ID: 7, Type: "private"}
			private.Message.ReplyToMessage = &telego.Message{
				MessageID: 9, Text: "earlier",
				From: &telego.User{ID: 1234567890, IsBot: true, FirstName: "b"},
			}
			return []any{private}, true
		default:
			return quietAnswer(method, n, body)
		}
	})
	messageBus := bus.NewMessageBus()
	startFastChannel(t, f.URL, messageBus, nil)

	got := inbound(t, messageBus)
	assert.Equal(t, "7", got.ChatID)
	assert.Contains(t, got.Content, "[quoted assistant message")
	select {
	case m := <-messageBus.InboundChan():
		t.Fatalf("group mention forwarded without an identity: %q", m.Content)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestGetUpdatesHangsOnceThenDelivers(t *testing.T) {
	var offsetMu sync.Mutex
	var offsets []int
	// Closed once the first message is through: handleMessage writes c.chatIDs
	// without a lock.
	gotFirst := make(chan struct{})
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		if method != "getUpdates" {
			return quietAnswer(method, n, body)
		}
		var p struct{ Offset int }
		_ = json.Unmarshal(body, &p)
		offsetMu.Lock()
		offsets = append(offsets, p.Offset)
		offsetMu.Unlock()
		msg := func(id int, text string) []any {
			u := groupUpdate(id, text)
			u.Message.Chat = telego.Chat{ID: 7, Type: "private"}
			return []any{u}
		}
		switch n {
		case 1:
			return msg(5, "before"), true
		case 2:
			return nil, false
		case 3:
			<-gotFirst
			return msg(6, "after"), true
		default:
			return nil, false
		}
	})
	messageBus := bus.NewMessageBus()
	startFastChannel(t, f.URL, messageBus, nil)

	assert.Equal(t, "before", inbound(t, messageBus).Content)
	close(gotFirst)
	assert.Equal(t, "after", inbound(t, messageBus).Content)
	offsetMu.Lock()
	defer offsetMu.Unlock()
	require.GreaterOrEqual(t, len(offsets), 3)
	assert.Equal(t, 6, offsets[2], "the restarted poll asks past what was forwarded")
}

// A handler stuck in a Bot API call must not hold Stop.
func TestStopWithHandlerStuckInCall(t *testing.T) {
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		switch method {
		case "getUpdates":
			if n > 1 {
				return nil, false
			}
			u := groupUpdate(1, "/pair")
			u.Message.Chat = telego.Chat{ID: 7, Type: "private"}
			return []any{u}, true
		case "sendMessage":
			return nil, false
		default:
			return quietAnswer(method, n, body)
		}
	})
	ch := startFastChannel(t, f.URL, bus.NewMessageBus(), func(c *TelegramChannel) {
		c.caller.callTimeout = time.Minute
	})
	require.Eventually(t, func() bool { return f.count("sendMessage") > 0 }, 5*time.Second, 10*time.Millisecond)

	within(t, 3*time.Second, "Stop", func() {
		require.NoError(t, ch.Stop(context.Background()))
	})
	// The call limit is a minute: Stop, not the limit, ended these.
	require.Eventually(t, func() bool { return f.hung.Load() == 0 }, 2*time.Second, 10*time.Millisecond,
		"calls still waiting after Stop")
}

func TestSendThatTimesOutIsNotRepeated(t *testing.T) {
	f := newFakeAPI(t, func(method string, n int, body []byte) (any, bool) {
		if method == "sendMessage" {
			return nil, false
		}
		return quietAnswer(method, n, body)
	})
	ch := startFastChannel(t, f.URL, bus.NewMessageBus(), nil)

	within(t, 3*time.Second, "Send", func() {
		err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "7", Content: "hi"})
		assert.ErrorIs(t, err, channels.ErrTemporary)
	})
	assert.Equal(t, 1, f.count("sendMessage"))
}

func TestSendWithSilentTLSIsNotRepeated(t *testing.T) {
	logs := captureLogs(t)
	ch := startFastChannel(t, "https://"+silentServer(t), bus.NewMessageBus(), func(c *TelegramChannel) {
		client := c.caller.next.(ta.HTTPCaller).Client
		client.Transport.(*http.Transport).TLSHandshakeTimeout = 100 * time.Millisecond
		c.caller.callTimeout = 5 * time.Second
	})

	err := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "7", Content: "hi"})
	assert.ErrorIs(t, err, channels.ErrTemporary)
	assert.Contains(t, logs.String(), "Send got no answer")
	assert.NotContains(t, logs.String(), "falling back to plain text")
}

// Without a proxy the Bot API is dialed over IPv4 only.
func TestDirectDialIsIPv4(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback")
	}
	defer l.Close()
	client := newBoundedCaller(testToken, nil).next.(ta.HTTPCaller).Client
	conn, err := client.Transport.(*http.Transport).DialContext(context.Background(), "tcp", l.Addr().String())
	if err == nil {
		_ = conn.Close()
	}
	assert.Error(t, err)
}

type deadlineCaller struct{ got time.Time }

func (d *deadlineCaller) Call(ctx context.Context, _ string, _ *ta.RequestData) (*ta.Response, error) {
	d.got, _ = ctx.Deadline()
	return &ta.Response{Ok: true}, nil
}

func TestCallLimits(t *testing.T) {
	next := &deadlineCaller{}
	b := newBoundedCaller(testToken, nil)
	b.next = next

	limitFor := func(ctx context.Context, url string, data *ta.RequestData) time.Duration {
		start := time.Now()
		_, err := b.Call(ctx, url, data)
		require.NoError(t, err)
		return next.got.Sub(start).Round(time.Second)
	}
	bg := context.Background()
	assert.Equal(t, defaultCallTimeout, limitFor(bg, "x/sendMessage", &ta.RequestData{BodyRaw: []byte("{}")}))
	assert.Equal(t, 40*time.Second,
		limitFor(bg, "x/getUpdates", &ta.RequestData{BodyRaw: []byte(`{"timeout":30}`)}))
	assert.Equal(t, defaultUploadTimeout,
		limitFor(bg, "x/sendDocument", &ta.RequestData{BodyStream: strings.NewReader("f")}))

	short, cancel := context.WithTimeout(bg, 2*time.Second)
	defer cancel()
	assert.Equal(t, 2*time.Second, limitFor(short, "x/sendMessage", &ta.RequestData{BodyRaw: []byte("{}")}))
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTokenNeverInLogsOrErrors(t *testing.T) {
	logs := captureLogs(t)
	silent := silentServer(t)
	refused := refusedAddr(t)
	secret := strings.SplitN(testToken, ":", 2)[1]

	for name, c := range map[string]struct{ base, proxy string }{
		"silent":        {"http://" + silent, ""},
		"silent tls":    {"https://" + silent, ""},
		"silent proxy":  {"http://bot.invalid", "http://" + silent},
		"refused":       {"http://" + refused, ""},
		"refused proxy": {"http://bot.invalid", "http://" + refused},
		"tls proxy":     {"https://bot.invalid", "http://" + silent},
	} {
		t.Run(name, func(t *testing.T) {
			clearProxyEnv(t)
			ch, err := NewTelegramChannel(telegramConfig(c.base, c.proxy), bus.NewMessageBus())
			require.NoError(t, err)
			ch.caller.callTimeout = 200 * time.Millisecond
			ch.caller.pollMargin = 200 * time.Millisecond
			ch.longPollSeconds = 0
			require.NoError(t, ch.Start(context.Background()))
			defer func() { _ = ch.Stop(context.Background()) }()

			_, getErr := ch.bot.GetMe(context.Background())
			require.Error(t, getErr)
			sendErr := ch.Send(context.Background(), bus.OutboundMessage{ChatID: "7", Content: "hi"})
			require.Error(t, sendErr)
			time.Sleep(300 * time.Millisecond) // the poll fails and is logged
			for _, e := range []error{getErr, sendErr} {
				assert.NotContains(t, e.Error(), secret)
				var urlErr interface{ Timeout() bool }
				if errors.As(e, &urlErr) {
					assert.NotContains(t, urlErr.(error).Error(), secret)
				}
			}
		})
	}
	out := logs.String()
	require.Contains(t, out, "getUpdates", "the capture saw nothing of the poll")
	assert.NotContains(t, out, secret)
}

// The manager holds its lock while it starts channels, and waits for its
// workers when it stops them.
func TestManagerWithSilentTelegram(t *testing.T) {
	clearProxyEnv(t)
	cfg := telegramConfig("https://"+silentServer(t), "")
	messageBus := bus.NewMessageBus()
	m, err := channels.NewManager(cfg, messageBus, nil)
	require.NoError(t, err)
	_, ok := m.GetChannel("telegram")
	require.True(t, ok)
	other := &otherChannel{BaseChannel: channels.NewBaseChannel("other", nil, messageBus, []string{"*"})}
	m.RegisterChannel("other", other)

	within(t, 3*time.Second, "StartAll", func() {
		require.NoError(t, m.StartAll(context.Background()))
	})
	assert.True(t, other.started.Load())

	require.NoError(t, messageBus.PublishOutbound(context.Background(),
		bus.OutboundMessage{Channel: "telegram", ChatID: "7", Content: "hi"}))
	time.Sleep(300 * time.Millisecond) // the worker is now stuck sending

	within(t, 5*time.Second, "StopAll", func() {
		require.NoError(t, m.StopAll(context.Background()))
	})
}

type otherChannel struct {
	*channels.BaseChannel
	started atomic.Bool
}

func (o *otherChannel) Start(context.Context) error {
	o.started.Store(true)
	return nil
}
func (o *otherChannel) Stop(context.Context) error                      { return nil }
func (o *otherChannel) Send(context.Context, bus.OutboundMessage) error { return nil }
