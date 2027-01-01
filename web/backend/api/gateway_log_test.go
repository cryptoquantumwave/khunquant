package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/auth"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/web/backend/gatewaylog"
	"github.com/cryptoquantumwave/khunquant/web/backend/launcherconfig"
)

// A real child process: both streams, colour, an over-long line, a last line with
// no newline and a crash exit.
func TestGatewayOutputReachesTheLogFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	home := t.TempDir()
	t.Setenv("KHUNQUANT_HOME", home)
	configPath := filepath.Join(home, "config.json")
	cfg := config.DefaultConfig()
	cfg.Gateway.Port = 1 // nothing answers the health probe
	cfg.Gateway.ManagementToken = "mgmt-token-in-config-7731"
	if err := config.SaveConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}
	if err := auth.SetCredential("openai", &auth.AuthCredential{AccessToken: "opaque-oauth-access-5512"}); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, "fake-gateway")
	body := `#!/bin/sh
printf '\033[90m10:00:00\033[0m INF \033[36mresult_b64=\033[0mQUJDREVG \033[36mtool=\033[0mx\n'
echo 'echoed mgmt-token-in-config-7731 and opaque-oauth-access-5512'
head -c 1200000 /dev/zero | tr '\0' 'q'; echo
echo 'after the long line'
echo 'panic: on stderr' >&2
printf 'no newline at the end'
exit 3
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KHUNQUANT_BINARY", script)

	h := NewHandler(configPath)
	h.SetGatewayLog(gatewaylog.Open(gatewaylog.Options{
		Dir: filepath.Join(home, "logs"), MaxBytes: 1 << 20, MaxFiles: 2,
	}))
	t.Cleanup(func() { h.gatewayLog.Close() })

	events := gateway.events.Subscribe()
	defer gateway.events.Unsubscribe(events)

	run := func() {
		t.Helper()
		gateway.mu.Lock()
		_, err := h.startGatewayLocked("starting")
		gateway.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		// "stopped" comes after the output is copied and the file flushed.
		for e := range events {
			if strings.Contains(e, `"stopped"`) {
				return
			}
		}
	}
	run()
	run()

	data, err := os.ReadFile(filepath.Join(home, "logs", gatewaylog.FileName))
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for want, n := range map[string]int{
		"starting gateway": 2, "exited: exit status 3": 2, "10:00:00 INF tool=x": 2,
		"after the long line": 2, "panic: on stderr": 2, "no newline at the end": 2,
		"echoed ***REDACTED*** and ***REDACTED***": 2,
	} {
		if got := strings.Count(out, want); got != n {
			t.Errorf("%q appears %d times, want %d", want, got, n)
		}
	}
	for _, not := range []string{"QUJDREVG", "mgmt-token", "opaque-oauth", "\x1b"} {
		if strings.Contains(out, not) {
			t.Errorf("file contains %q", not)
		}
	}

	// The page's view still gets the lines as they came, and Clear leaves the file.
	lines, _, _ := gateway.logs.LinesSince(0)
	if view := strings.Join(lines, "\n"); !strings.Contains(view, "result_b64=\x1b[0mQUJDREVG") ||
		!strings.Contains(view, "no newline at the end") {
		t.Errorf("console view changed: %d lines", len(lines))
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/gateway/logs/clear", nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	h.handleGatewayClearLogs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body)
	}
	if after, _ := os.ReadFile(filepath.Join(home, "logs", gatewaylog.FileName)); len(after) != len(data) {
		t.Errorf("clearing the view changed the file: %d -> %d bytes", len(data), len(after))
	}
}

func TestLauncherConfigUpdateKeepsGatewayLogSetting(t *testing.T) {
	home := t.TempDir()
	h := NewHandler(filepath.Join(home, "config.json"))
	off := false
	saved := launcherconfig.Default()
	saved.GatewayLog = &launcherconfig.GatewayLog{Enabled: &off, MaxSizeMB: 2}
	if err := launcherconfig.Save(h.launcherConfigPath(), saved); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/system/launcher-config",
		strings.NewReader(`{"port":18800,"public":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	h.handleUpdateLauncherConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got, err := h.loadLauncherConfig()
	if err != nil {
		t.Fatal(err)
	}
	if enabled, size, _ := got.GatewayLogSettings(); enabled || size != 2<<20 {
		t.Fatalf("setting lost: %+v", got.GatewayLog)
	}
}
