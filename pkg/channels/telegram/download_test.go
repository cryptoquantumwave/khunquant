package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
)

func TestDownloadLogsDoNotHaveTheToken(t *testing.T) {
	secret := strings.SplitN(testToken, ":", 2)[1]
	for name, serve := range map[string]func(http.ResponseWriter){
		"downloaded": func(w http.ResponseWriter) { _, _ = w.Write([]byte("data")) },
		"refused":    func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) },
		"cut off": func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			clearProxyEnv(t)
			logs := captureLogs(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/file/") {
					serve(w)
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"file_id":"f","file_unique_id":"u","file_path":"documents/a.txt"}}`))
			}))
			defer srv.Close()
			ch, err := NewTelegramChannel(telegramConfig(srv.URL, ""), bus.NewMessageBus())
			require.NoError(t, err)

			path := ch.downloadFile(context.Background(), "f", "")
			assert.Equal(t, name == "downloaded", path != "")
			assert.Contains(t, logs.String(), "a.txt", "the capture saw nothing of the download")
			assert.NotContains(t, logs.String(), secret)
		})
	}
}
