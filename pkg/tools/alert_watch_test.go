package tools

import (
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

// cfgWithBinance has one binance account, "Spot", with the given permissions.
func cfgWithBinance(perms ...config.PermissionScope) *config.Config {
	cfg := config.DefaultConfig()
	cfg.Exchanges.Binance.Enabled = true
	cfg.Exchanges.Binance.Accounts = []config.ExchangeAccount{{Name: "Spot", Permissions: perms}}
	return cfg
}

func binanceArgs() map[string]any {
	return priceArgs(map[string]any{"provider": "binance"})
}

// An alert on an account that may not read market data is created (the registry holds it)
// but the owner is told, in the result, that nothing will read its price. Before this
// the result said only that it was created.
func TestSetPriceAlertTool_SaysWhenNoAccountMayReadMarketData(t *testing.T) {
	reg := &fakeAlertTriggers{live: true}
	tool := NewSetPriceAlertTool(cfgWithBinance(config.ScopeTrade), newTestCronServiceForAlerts(t)).WithTriggers(resolver(reg))

	res := tool.Execute(groupCtx, binanceArgs())
	if res.IsError || len(reg.specs) != 1 {
		t.Fatalf("error=%v specs=%d: %s", res.IsError, len(reg.specs), res.ForLLM)
	}
	for _, want := range []string{"NOT being watched", "will not fire", "market_data"} {
		if !strings.Contains(res.ForLLM, want) || !strings.Contains(res.ForUser, want) {
			t.Fatalf("result must say %q:\nLLM: %s\nUser: %s", want, res.ForLLM, res.ForUser)
		}
	}

	// The listing says it too, with the alert's ID.
	list := tool.Execute(groupCtx, map[string]any{"action": "list"})
	if !strings.Contains(list.ForUser, "NOT being watched") || !strings.Contains(list.ForUser, "spec-1: ") {
		t.Fatalf("list does not say the alert is not watched:\n%s", list.ForUser)
	}
}

// An account that may read market data (an empty permission list allows everything, and so
// does an explicit market_data) gets the old text, byte for byte, and no warning.
func TestSetPriceAlertTool_NoWarningWhenTheAccountMayRead(t *testing.T) {
	for name, cfg := range map[string]*config.Config{
		"explicit":      cfgWithBinance(config.ScopeMarketData, config.ScopeTrade),
		"no list":       cfgWithBinance(),
		"unconfigured":  config.DefaultConfig(),
		"unknown venue": cfgWithBinance(config.ScopeTrade),
	} {
		args := binanceArgs()
		if name == "unknown venue" {
			args["provider"] = "okx" // another venue: its own accounts decide
		}
		reg := &fakeAlertTriggers{live: true}
		tool := NewSetPriceAlertTool(cfg, newTestCronServiceForAlerts(t)).WithTriggers(resolver(reg))
		res := tool.Execute(groupCtx, args)
		if res.IsError || strings.Contains(res.ForUser, "NOT being watched") {
			t.Fatalf("%s: error=%v\n%s", name, res.IsError, res.ForUser)
		}
		list := tool.Execute(groupCtx, map[string]any{"action": "list"})
		if strings.Contains(list.ForUser, "NOT being watched") {
			t.Fatalf("%s: list warns:\n%s", name, list.ForUser)
		}
	}
}
