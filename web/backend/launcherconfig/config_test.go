package launcherconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadReturnsFallbackWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launcher-config.json")
	fallback := Config{Port: 19999, Public: true}

	got, err := Load(path, fallback)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Port != fallback.Port || got.Public != fallback.Public {
		t.Fatalf("Load() = %+v, want %+v", got, fallback)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "launcher-config.json")
	want := Config{
		Port:                 18080,
		Public:               true,
		AllowedCIDRs:         []string{"192.168.1.0/24", "10.0.0.0/8"},
		AllowLocalhostBypass: false,
		TrustedProxyCIDRs:    []string{"172.16.0.0/12"},
	}

	if err := Save(path, want); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, err := Load(path, Default())
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Port != want.Port || got.Public != want.Public {
		t.Fatalf("Load() = %+v, want %+v", got, want)
	}
	if got.AllowLocalhostBypass != want.AllowLocalhostBypass {
		t.Fatalf("allow_localhost_bypass = %t, want %t", got.AllowLocalhostBypass, want.AllowLocalhostBypass)
	}
	if len(got.AllowedCIDRs) != len(want.AllowedCIDRs) {
		t.Fatalf("allowed_cidrs len = %d, want %d", len(got.AllowedCIDRs), len(want.AllowedCIDRs))
	}
	for i := range want.AllowedCIDRs {
		if got.AllowedCIDRs[i] != want.AllowedCIDRs[i] {
			t.Fatalf("allowed_cidrs[%d] = %q, want %q", i, got.AllowedCIDRs[i], want.AllowedCIDRs[i])
		}
	}
	if len(got.TrustedProxyCIDRs) != len(want.TrustedProxyCIDRs) {
		t.Fatalf("trusted_proxy_cidrs len = %d, want %d", len(got.TrustedProxyCIDRs), len(want.TrustedProxyCIDRs))
	}
	for i := range want.TrustedProxyCIDRs {
		if got.TrustedProxyCIDRs[i] != want.TrustedProxyCIDRs[i] {
			t.Fatalf("trusted_proxy_cidrs[%d] = %q, want %q", i, got.TrustedProxyCIDRs[i], want.TrustedProxyCIDRs[i])
		}
	}

	stat, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if perm := stat.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file perm = %o, want 600", perm)
	}
}

func TestValidateRejectsInvalidPort(t *testing.T) {
	if err := Validate(Config{Port: 0, Public: false}); err == nil {
		t.Fatal("Validate() expected error for port 0")
	}
	if err := Validate(Config{Port: 65536, Public: false}); err == nil {
		t.Fatal("Validate() expected error for port 65536")
	}
}

func TestValidateRejectsInvalidCIDR(t *testing.T) {
	err := Validate(Config{
		Port:         18800,
		AllowedCIDRs: []string{"192.168.1.0/24", "not-a-cidr"},
	})
	if err == nil {
		t.Fatal("Validate() expected error for invalid CIDR")
	}
}

func TestValidateRejectsInvalidTrustedProxyCIDR(t *testing.T) {
	err := Validate(Config{
		Port:              18800,
		TrustedProxyCIDRs: []string{"10.0.0.0/8", "invalid-cidr"},
	})
	if err == nil {
		t.Fatal("Validate() expected error for invalid trusted proxy CIDR")
	}
}

func TestNormalizeCIDRs(t *testing.T) {
	got := NormalizeCIDRs([]string{" 192.168.1.0/24 ", "", "10.0.0.0/8", "192.168.1.0/24"})
	want := []string{"192.168.1.0/24", "10.0.0.0/8"}
	if len(got) != len(want) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// M-15: /0 trusts X-Forwarded-For from every peer.
func TestValidateRejectsCatchAllTrustedProxy(t *testing.T) {
	base := Default()
	for _, cidr := range []string{"0.0.0.0/0", "::/0"} {
		cfg := base
		cfg.TrustedProxyCIDRs = []string{cidr}
		if err := Validate(cfg); err == nil {
			t.Errorf("trusted proxy %q accepted", cidr)
		}
	}
	// Control: a real proxy range is fine.
	cfg := base
	cfg.TrustedProxyCIDRs = []string{"10.0.0.0/8", "fd00::/8"}
	if err := Validate(cfg); err != nil {
		t.Fatalf("a normal trusted proxy range was rejected: %v", err)
	}
}

func TestGatewayLogSettings(t *testing.T) {
	load := func(body string) Config {
		t.Helper()
		path := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path, Default())
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cases := []struct {
		body    string
		enabled bool
		size    int64
		files   int
	}{
		{`{}`, true, 5 << 20, 4},
		{`{"gateway_log":{}}`, true, 5 << 20, 4},
		{`{"gateway_log":{"enabled":false}}`, false, 5 << 20, 4},
		{`{"gateway_log":{"max_size_mb":1,"max_files":2}}`, true, 1 << 20, 2},
		{`{"gateway_log":{"max_size_mb":-1,"max_files":999}}`, true, 5 << 20, 20},
		{`{"gateway_log":{"max_size_mb":100000}}`, true, 100 << 20, 4},
	}
	for _, c := range cases {
		enabled, size, files := load(c.body).GatewayLogSettings()
		if enabled != c.enabled || size != c.size || files != c.files {
			t.Errorf("%s: %v %d %d", c.body, enabled, size, files)
		}
	}
}
