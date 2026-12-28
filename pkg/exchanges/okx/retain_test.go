package okx

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
)

// CCXT never loads again after a failed load, so a settings save must still replace such
// a client, as it did before clients were kept.
func TestRetainDropsAClientWhoseMarketsFailed(t *testing.T) {
	down := marketsServer(t)
	cfg := config.DefaultConfig()
	cfg.Exchanges.OKX.Accounts = []config.OKXExchangeAccount{{ExchangeAccount: config.ExchangeAccount{Name: "public"}}}
	exchanges.ResetInstanceCache()
	t.Cleanup(exchanges.ResetInstanceCache)

	get := func() *OKXExchange {
		t.Helper()
		ex, err := exchanges.CreateExchangeForAccount(Name, "public", cfg)
		if err != nil {
			t.Fatal(err)
		}
		return ex.(*OKXExchange)
	}
	first := get()
	if _, err := first.publicClient.LoadMarkets(); err == nil {
		t.Fatal("the load must fail while the venue is down")
	}
	down.Store(false)
	if markets, _ := first.publicClient.LoadMarkets(); len(markets) != 0 {
		t.Fatal("ccxt retried by itself: MarketsWatch is no longer needed")
	}

	exchanges.RetainUnchanged(cfg)
	second := get()
	if second == first {
		t.Fatal("a client that can never load its markets was kept")
	}
	if markets, err := second.publicClient.LoadMarkets(); err != nil || len(markets) == 0 {
		t.Fatalf("the new client has %d markets (err %v)", len(markets), err)
	}
	exchanges.RetainUnchanged(cfg)
	if get() != second {
		t.Error("a healthy, unchanged client was dropped")
	}
}
