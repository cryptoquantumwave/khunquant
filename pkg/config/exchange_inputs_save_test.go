package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/credential"
)

// The gateway compares what it loads from disk after a save. A save that rewrote a
// secret's stored form would rebuild, and strand, every client on every save.
func TestExchangeClientInputs_SurviveSaveAndLoad(t *testing.T) {
	for _, encrypted := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "encrypted"}[encrypted], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("KHUNQUANT_HOME", home)
			passphrase := ""
			if encrypted {
				t.Setenv("KHUNQUANT_SSH_KEY_PATH", filepath.Join(home, "test_key"))
				if err := credential.GenerateSSHKey(filepath.Join(home, "test_key")); err != nil {
					t.Fatal(err)
				}
				passphrase = "test-passphrase"
			}
			previous := credential.PassphraseProvider
			credential.PassphraseProvider = func() string { return passphrase }
			t.Cleanup(func() { credential.PassphraseProvider = previous })

			path := filepath.Join(home, "config.json")
			cfg := DefaultConfig()
			cfg.Exchanges.OKX.Accounts = []OKXExchangeAccount{{
				ExchangeAccount: ExchangeAccount{Name: "main", APIKey: *NewSecureString("k"), Secret: *NewSecureString("s")},
				Passphrase:      *NewSecureString("p"),
			}}
			saveAndLoad := func(c *Config) *Config {
				t.Helper()
				if err := SaveConfig(path, c); err != nil {
					t.Fatal(err)
				}
				loaded, err := LoadConfig(path)
				if err != nil {
					t.Fatal(err)
				}
				return loaded
			}
			first := saveAndLoad(cfg)
			before := first.ExchangeClientInputs("okx")
			stored, err := os.ReadFile(filepath.Join(home, SecurityConfigFile))
			if err != nil || strings.Contains(string(stored), credential.EncScheme) != encrypted {
				t.Fatalf("secrets stored encrypted: want %v (read error %v)", encrypted, err)
			}
			if got := first.Exchanges.OKX.Accounts[0].Secret.String(); got != "s" {
				t.Fatalf("the secret did not survive the round trip (%d bytes)", len(got))
			}
			first.Agents.Defaults.ModelName = "another"
			if saveAndLoad(first).ExchangeClientInputs("okx") != before {
				t.Error("an unrelated save changed the exchange's inputs")
			}
		})
	}
}
