package tools

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

func duplicateTestConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Exchanges.OKX.Enabled = true
	cfg.Exchanges.OKX.Accounts = []config.OKXExchangeAccount{
		{ExchangeAccount: config.ExchangeAccount{Name: "main"}},
		{ExchangeAccount: config.ExchangeAccount{Name: "second"}},
	}
	return cfg
}

func rsiArgs(extra map[string]any) map[string]any {
	a := map[string]any{
		"action": "create", "provider": "okx", "symbol": "BTC/USDT",
		"indicator": "RSI", "condition": "above", "threshold": 70.0,
	}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

type alertStore struct {
	name        string
	price, rsi  Tool
	count       func() int
	firstID     func() string
	fireOneShot func()
}

// alertStores are the two places an alert can live.
func alertStores(t *testing.T) []alertStore {
	t.Helper()
	cfg := duplicateTestConfig()

	cronSvc := newTestCronServiceForAlerts(t)
	cronStore := alertStore{
		name:  "cron",
		price: NewSetPriceAlertTool(cfg, cronSvc),
		rsi:   NewSetIndicatorAlertTool(cfg, cronSvc),
		count: func() int { return len(cronSvc.ListJobs(false)) },
		firstID: func() string {
			return cronSvc.ListJobs(false)[0].ID
		},
		// A one-shot that fired is removed by the handler.
		fireOneShot: func() { cronSvc.RemoveJob(cronSvc.ListJobs(false)[0].ID) },
	}

	reg := &fakeAlertTriggers{live: true}
	regCron := newTestCronServiceForAlerts(t)
	regStore := alertStore{
		name:    "triggers",
		price:   NewSetPriceAlertTool(cfg, regCron).WithTriggers(resolver(reg)),
		rsi:     NewSetIndicatorAlertTool(cfg, regCron).WithTriggers(resolver(reg)),
		count:   func() int { return len(reg.specs) },
		firstID: func() string { return reg.specs[0].ID },
		// A one-shot that fired is switched off.
		fireOneShot: func() { reg.specs[0].Mode = "off" },
	}
	return []alertStore{cronStore, regStore}
}

func mustRun(t *testing.T, tool Tool, args map[string]any) *ToolResult {
	t.Helper()
	res := tool.Execute(groupCtx, args)
	if res.IsError {
		t.Fatalf("%v: %s", args, res.ForLLM)
	}
	return res
}

func TestAlertCreate_SameAlertIsNotMadeTwice(t *testing.T) {
	cases := []struct {
		name          string
		indicator     bool
		first, second map[string]any
	}{
		{name: "price as is"},
		{name: "price default account spelled", second: map[string]any{"account": "main"}},
		{name: "price symbol case", second: map[string]any{"symbol": "btc/usdt"}},
		{name: "indicator as is", indicator: true},
		{name: "period default", indicator: true, second: map[string]any{"period": 14.0}},
		{name: "period in the name", indicator: true, first: map[string]any{"indicator": "RSI14"}, second: map[string]any{"period": 14.0}},
		{name: "default timeframe and account", indicator: true, second: map[string]any{"timeframe": "1h", "account": "MAIN"}},
		{name: "macd ignores period", indicator: true, first: map[string]any{"indicator": "MACD"}, second: map[string]any{"indicator": "MACD", "period": 9.0}},
	}
	for _, tc := range cases {
		for _, store := range alertStores(t) {
			t.Run(store.name+"/"+tc.name, func(t *testing.T) {
				tool, args := store.price, priceArgs
				if tc.indicator {
					tool, args = store.rsi, rsiArgs
				}
				mustRun(t, tool, args(tc.first))
				second := tc.second
				if tc.first != nil && second["indicator"] == nil {
					second = map[string]any{"indicator": "RSI", "period": 14.0}
				}
				res := mustRun(t, tool, args(second))
				if store.count() != 1 {
					t.Fatalf("%d alerts, want 1: %s", store.count(), res.ForLLM)
				}
				for _, want := range []string{"already active", store.firstID()} {
					if !strings.Contains(res.ForLLM, want) {
						t.Fatalf("result lacks %q: %s", want, res.ForLLM)
					}
				}
				if strings.Contains(res.ForLLM, "NOT applied") {
					t.Fatalf("nothing differs: %s", res.ForLLM)
				}
			})
		}
	}
}

func TestAlertCreate_DifferentAlertsAreBothMade(t *testing.T) {
	cases := []struct {
		name      string
		indicator bool
		second    map[string]any
	}{
		{name: "account", second: map[string]any{"account": "second"}},
		{name: "symbol", second: map[string]any{"symbol": "ETH/USDT"}},
		{name: "condition", second: map[string]any{"condition": "above"}},
		{name: "threshold", second: map[string]any{"threshold": 59999.0}},
		{name: "recurring", second: map[string]any{"recurring": true}},
		{name: "timeframe", indicator: true, second: map[string]any{"timeframe": "4h"}},
		{name: "period", indicator: true, second: map[string]any{"period": 21.0}},
		{name: "indicator", indicator: true, second: map[string]any{"indicator": "SMA", "period": 14.0}},
	}
	for _, tc := range cases {
		for _, store := range alertStores(t) {
			t.Run(store.name+"/"+tc.name, func(t *testing.T) {
				tool, args := store.price, priceArgs
				if tc.indicator {
					tool, args = store.rsi, rsiArgs
				}
				mustRun(t, tool, args(nil))
				mustRun(t, tool, args(tc.second))
				if store.count() != 2 {
					t.Fatalf("%d alerts, want 2", store.count())
				}
			})
		}
	}
}

func TestAlertCreate_NewNoteOrCooldownIsNotSilentlyDropped(t *testing.T) {
	for _, store := range alertStores(t) {
		t.Run(store.name, func(t *testing.T) {
			mustRun(t, store.price, priceArgs(map[string]any{"recurring": true, "message": "first"}))
			for _, extra := range []map[string]any{
				{"recurring": true, "message": "second"},
				{"recurring": true, "message": "first", "cooldown_minutes": 5.0},
			} {
				res := mustRun(t, store.price, priceArgs(extra))
				for _, want := range []string{"NOT applied", "cancel", "60 minutes", store.firstID()} {
					if !strings.Contains(res.ForLLM, want) {
						t.Fatalf("result lacks %q: %s", want, res.ForLLM)
					}
				}
			}
			// The default cooldown spelled out is no change.
			res := mustRun(t, store.price, priceArgs(map[string]any{"recurring": true, "message": "first", "cooldown_minutes": 60.0}))
			if strings.Contains(res.ForLLM, "NOT applied") || store.count() != 1 {
				t.Fatalf("count %d: %s", store.count(), res.ForLLM)
			}
		})
	}
}

func TestAlertCreate_FiredOneShotCanBeSetAgain(t *testing.T) {
	for _, store := range alertStores(t) {
		t.Run(store.name, func(t *testing.T) {
			mustRun(t, store.rsi, rsiArgs(nil))
			store.fireOneShot()
			res := mustRun(t, store.rsi, rsiArgs(nil))
			if strings.Contains(res.ForLLM, "already active") {
				t.Fatalf("a fired alert counted: %s", res.ForLLM)
			}
		})
	}
}

// A spec in shadow tells the owner nothing, so it is not the alert asked for.
func TestAlertCreate_ShadowSpecDoesNotCount(t *testing.T) {
	reg := &fakeAlertTriggers{live: true}
	tool := NewSetPriceAlertTool(duplicateTestConfig(), newTestCronServiceForAlerts(t)).WithTriggers(resolver(reg))
	mustRun(t, tool, priceArgs(nil))
	reg.specs[0].Mode = "shadow"
	mustRun(t, tool, priceArgs(nil))
	if len(reg.specs) != 2 {
		t.Fatalf("%d specs, want 2", len(reg.specs))
	}
}

func TestAlertCreate_CronCreatesAtOnceLeaveOneAlert(t *testing.T) {
	cronSvc := newTestCronServiceForAlerts(t)
	tool := NewSetPriceAlertTool(duplicateTestConfig(), cronSvc)
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res := tool.Execute(groupCtx, priceArgs(nil)); res.IsError {
				t.Error(res.ForLLM)
			}
		}()
	}
	wg.Wait()
	if n := len(cronSvc.ListJobs(false)); n != 1 {
		t.Fatalf("%d jobs, want 1", n)
	}
}

// On the cron path the alert speaks to the chat it was made in, so another chat's
// alert is another alert.
func TestAlertCreate_CronAlertOfAnotherChatIsAnotherAlert(t *testing.T) {
	cronSvc := newTestCronServiceForAlerts(t)
	tool := NewSetPriceAlertTool(duplicateTestConfig(), cronSvc)
	mustRun(t, tool, priceArgs(nil))
	res := tool.Execute(WithToolContext(context.Background(), "telegram", "-200other"), priceArgs(nil))
	if res.IsError || len(cronSvc.ListJobs(false)) != 2 {
		t.Fatalf("%d jobs: %s", len(cronSvc.ListJobs(false)), res.ForLLM)
	}
}
