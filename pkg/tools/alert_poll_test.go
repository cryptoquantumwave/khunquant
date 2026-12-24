package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
)

func TestSetPriceAlert_SaysHowOftenASlowPollChecks(t *testing.T) {
	const want = "Price alerts are checked every 2 hours (proactive.perception.market_poll_seconds): " +
		"one can arrive that late, and a move that reverses between two checks is missed."
	for seconds, note := range map[int]bool{7200: true, 300: false, 60: false, 0: false} {
		cfg := config.DefaultConfig()
		cfg.Proactive.Perception.MarketPollSeconds = seconds
		reg := &fakeAlertTriggers{live: true}
		price := NewSetPriceAlertTool(cfg, newTestCronServiceForAlerts(t)).WithTriggers(resolver(reg))
		ind := NewSetIndicatorAlertTool(cfg, newTestCronServiceForAlerts(t)).WithTriggers(resolver(reg))

		made := ind.Execute(context.Background(), map[string]any{
			"action": "create", "provider": "binance", "symbol": "BTC/USDT", "timeframe": "15m",
			"indicator": "rsi", "period": float64(14), "condition": "above", "threshold": float64(70),
		})
		if made.IsError || strings.Contains(made.ForLLM, "are checked every") {
			t.Fatalf("%d s, indicator create: %s", seconds, made.ForLLM)
		}
		// no price alert yet: the list says nothing about prices.
		if list := ind.Execute(context.Background(), map[string]any{"action": "list"}); strings.Contains(list.ForLLM, "are checked every") {
			t.Fatalf("%d s, list with an indicator alert only: %s", seconds, list.ForLLM)
		}

		made = price.Execute(context.Background(), map[string]any{
			"action": "create", "provider": "binance", "symbol": "BTC/USDT", "condition": "above", "threshold": float64(1),
		})
		list := price.Execute(context.Background(), map[string]any{"action": "list"})
		for name, res := range map[string]*ToolResult{"create": made, "list": list} {
			if res.IsError || strings.Contains(res.ForLLM, "are checked every") != note {
				t.Errorf("%d s, %s: note wanted=%v: %s", seconds, name, note, res.ForLLM)
			}
			if seconds == 7200 && !strings.Contains(res.ForLLM, want) {
				t.Errorf("%s: %s", name, res.ForLLM)
			}
		}
	}
}
