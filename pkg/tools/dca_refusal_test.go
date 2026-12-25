package tools

import (
	"context"
	"errors"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
)

// A scheduled run leaves why it placed nothing, and nothing when it did.
func TestDCARefusal_ReasonOfARun(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(*testing.T, *oneShotFix)
		want string
	}{
		"placed":              {func(*testing.T, *oneShotFix) {}, ""},
		"condition not met":   {func(_ *testing.T, f *oneShotFix) { f.closedAt() }, dca.NotDue},
		"order limit":         {func(_ *testing.T, f *oneShotFix) { f.cfg.TradingRisk.MaxOrderValueUSD = 1 }, dca.OverLimit},
		"no price":            {func(_ *testing.T, f *oneShotFix) { f.mock.last = 0 }, dca.NoPrice},
		"refused by exchange": {func(_ *testing.T, f *oneShotFix) { f.mock.orderErr = &ccxt.Error{Type: "InvalidOrder"} }, "InvalidOrder"},
		"outcome unknown":     {func(_ *testing.T, f *oneShotFix) { f.mock.orderErr = errors.New("connection reset") }, ""},
		"no permission to trade": {func(_ *testing.T, f *oneShotFix) {
			f.cfg.Exchanges.BinanceTH.Accounts[0].Permissions = []config.PermissionScope{config.ScopeMarketData}
		}, dca.NoPermission},
		"kill switch": {func(t *testing.T, _ *oneShotFix) {
			SetKillFlag(func() bool { return true })
			t.Cleanup(func() { SetKillFlag(nil) })
		}, dca.Killed},
	} {
		t.Run(name, func(t *testing.T) {
			noSettleWait(t)
			f := newOneShotFix(t, "binanceth")
			f.cfg.Exchanges.BinanceTH = config.BinanceTHExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{{Name: "default"}}}
			f.closedAt(rsiOver...)
			id := f.confirmed(t, "binanceth", 1)
			tc.set(t, f)
			r := &DCARefusal{}
			ctx := WithAutomationScope(WithToolOrigin(context.Background(), OriginCron),
				AutomationScope{JobName: "dca:1:x", DCAPlanID: id, Refusal: r})
			res := NewExecuteDCAOrderTool(f.cfg, f.store).Execute(ctx, map[string]any{"plan_id": float64(id)})
			if r.Code() != tc.want {
				t.Errorf("reason = %q, want %q: %s", r.Code(), tc.want, res.ForLLM)
			}
		})
	}
}
