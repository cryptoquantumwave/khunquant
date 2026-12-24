package telegram

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

// silentServer accepts connections and never answers.
func silentServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	var held []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = l.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			_ = c.Close()
		}
	})
	return l.Addr().String()
}

// refusedAddr is an address nothing listens on.
func refusedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, l.Close())
	return l.Addr().String()
}

func clearProxyEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
}

func telegramConfig(baseURL, proxy string) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Channels.Telegram.Enabled = true
	cfg.Channels.Telegram.Token = *config.NewSecureString(testToken)
	cfg.Channels.Telegram.BaseURL = baseURL
	cfg.Channels.Telegram.Proxy = proxy
	return cfg
}

// within fails the test when f has not returned after d.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s", what, d)
	}
}

func TestStartAndStopWithSilentServer(t *testing.T) {
	clearProxyEnv(t)
	addr := silentServer(t)
	healthy := newFakeAPI(t, quietAnswer)
	for name, cfg := range map[string]*config.Config{
		"healthy": telegramConfig(healthy.URL, ""),
		"refused": telegramConfig("http://"+refusedAddr(t), ""),
		"http":    telegramConfig("http://"+addr, ""),
		"https": telegramConfig("https://"+addr, ""),
		"proxy": telegramConfig("http://bot.invalid", "http://"+addr),
	} {
		t.Run(name, func(t *testing.T) {
			ch, err := NewTelegramChannel(cfg, bus.NewMessageBus())
			require.NoError(t, err)
			within(t, 3*time.Second, "Start", func() {
				require.NoError(t, ch.Start(context.Background()))
			})
			within(t, 8*time.Second, "Stop", func() {
				require.NoError(t, ch.Stop(context.Background()))
			})
		})
	}
}
