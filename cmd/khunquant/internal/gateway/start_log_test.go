package gateway

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// The tokens the child of TestStart_LogHoldsNoToken starts with. The dev MCP's is made at
// the start and handed to the test in a file.
const (
	startLogEnv          = "KQ_TEST_START_LOG"
	startLogSandboxToken = "5b0c91e7aa2f4d6390d1c2b3e4f5a69788776655deadbeef"
	startLogMgmtToken    = "c4e81f0b7d3692af18be50d47c9a63f2e0b5d81746af3c29"
)

// TestStartLogChild builds and reloads a gateway with the dev MCP server and the sandbox on.
// It runs in a process of its own, so that all it prints can be read.
func TestStartLogChild(t *testing.T) {
	if os.Getenv(startLogEnv) == "" {
		t.Skip("the child process of TestStart_LogHoldsNoToken")
	}
	t.Setenv("KQ_DEV_MCP_TOKEN", "")
	t.Setenv("KQ_SANDBOX_TOKEN", "")
	t.Setenv("KHUNQUANT_CONFIG", "") // the config is saved: in the fixture's home only
	on := func(c *config.Config) {
		c.Debug.DevMCP.Enabled, c.Debug.DevMCP.Token = true, ""
		c.Debug.Sandbox.Enabled = true
		c.Debug.Sandbox.Token = startLogSandboxToken
		c.Gateway.ManagementToken = startLogMgmtToken
	}
	f := newAssemblyFixtureNoBuild(t, on)
	if err := logger.EnableFileLogging(filepath.Join(os.Getenv(startLogEnv), "file.log")); err != nil {
		t.Fatal(err)
	}
	f.build(f.initial)
	token := f.initial.Debug.DevMCP.Token
	if len(token) < 32 {
		t.Fatalf("no dev MCP token was made: %q", token)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv(startLogEnv), "token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.reload(func(c *config.Config) { on(c); c.Debug.DevMCP.Token = token }); err != nil {
		t.Fatal(err)
	}
}

// Starting (and reloading) prints no token of ours, in whole or in part, to the terminal,
// which is the gateway's log, or to the log file. It says where the owner finds it.
func TestStart_LogHoldsNoToken(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartLogChild$", "-test.v")
	cmd.Env = append(os.Environ(), startLogEnv+"="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	file, err := os.ReadFile(filepath.Join(dir, "file.log"))
	if err != nil {
		t.Fatal(err)
	}
	made, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		t.Fatal(err)
	}
	log := string(out) + string(file)
	for _, want := range []string{"Dev MCP: http://", "in the config file, key debug.dev_mcp.token", "Sandbox: http", "in the config file, key debug.sandbox.token"} {
		if strings.Count(log, want) < 2 {
			t.Errorf("the start or the reload does not say %q", want)
		}
	}
	const part = 8
	for name, token := range map[string]string{"dev MCP": string(made), "sandbox": startLogSandboxToken, "management": startLogMgmtToken} {
		for i := 0; i+part <= len(token); i++ {
			if strings.Contains(log, token[i:i+part]) {
				t.Errorf("the log holds a part of the %s token", name)
				break
			}
		}
	}
}

// The message must not send the owner to the config for a token that is not in it: one that
// could not be saved, or one from the environment.
func TestTokenPlace(t *testing.T) {
	const env = "KQ_TEST_TOKEN_PLACE"
	if got := tokenPlace("debug.dev_mcp.token", env, false); !strings.Contains(got, "not saved") || !strings.Contains(got, "debug.dev_mcp.token") {
		t.Errorf("not saved: %q", got)
	}
	t.Setenv(env, startLogSandboxToken)
	if got := tokenPlace("debug.dev_mcp.token", env, true); got != "the one set in "+env {
		t.Errorf("from the environment: %q", got)
	}
}
