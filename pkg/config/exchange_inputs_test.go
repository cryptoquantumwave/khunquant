package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestExchangeClientInputs(t *testing.T) {
	base := func() *Config {
		c := DefaultConfig()
		c.Exchanges.Binance.Accounts = []ExchangeAccount{{Name: "main", APIKey: *NewSecureString("k1"), Secret: *NewSecureString("s1")}}
		c.Exchanges.OKX.Accounts = []OKXExchangeAccount{{Passphrase: *NewSecureString("p1")}}
		return c
	}
	tests := []struct {
		name, venue string
		change      func(*Config)
		same        bool
	}{
		{"nothing", "binance", func(*Config) {}, true},
		{"model", "binance", func(c *Config) { c.Agents.Defaults.ModelName = "other" }, true},
		{"api key", "binance", func(c *Config) { c.Exchanges.Binance.Accounts[0].APIKey = *NewSecureString("k2") }, false},
		{"secret", "binance", func(c *Config) { c.Exchanges.Binance.Accounts[0].Secret = *NewSecureString("s2") }, false},
		{"passphrase", "okx", func(c *Config) { c.Exchanges.OKX.Accounts[0].Passphrase = *NewSecureString("p2") }, false},
		{"proxy", "binance", func(c *Config) { c.Exchanges.Binance.Accounts[0].Proxy = "http://127.0.0.1:1" }, false},
		{"testnet", "binance", func(c *Config) { c.Exchanges.Binance.Testnet = true }, false},
		{"permissions", "binance", func(c *Config) { c.Exchanges.Binance.Accounts[0].Permissions = []PermissionScope{ScopeTrade} }, false},
		{"region", "webull", func(c *Config) { c.Exchanges.Webull.Accounts = []WebullExchangeAccount{{Region: "hk"}} }, false},
		{"workspace of webull", "webull", func(c *Config) { c.Agents.Defaults.Workspace = "other" }, false},
		{"workspace, others", "binance", func(c *Config) { c.Agents.Defaults.Workspace = "other" }, true},
		{"another exchange", "bitkub", func(c *Config) { c.Exchanges.Binance.Testnet = true }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := base()
			tt.change(changed)
			before, after := base().ExchangeClientInputs(tt.venue), changed.ExchangeClientInputs(tt.venue)
			if before == "" || (before == after) != tt.same {
				t.Errorf("same = %v, want %v", before == after, tt.same)
			}
		})
	}
	if got := base().ExchangeClientInputs("unheard-of"); got != "" {
		t.Errorf("an unknown exchange must have no inputs, got %d bytes", len(got))
	}
}

// A new exchange section without a case would be rebuilt, and leaked, on every reload.
func TestExchangeClientInputs_CoversEverySection(t *testing.T) {
	c := DefaultConfig()
	sections := reflect.TypeOf(c.Exchanges)
	for i := range sections.NumField() {
		name, _, _ := strings.Cut(sections.Field(i).Tag.Get("json"), ",")
		if c.ExchangeClientInputs(name) == "" {
			t.Errorf("exchange %q has no case in ExchangeClientInputs", name)
		}
	}
}
