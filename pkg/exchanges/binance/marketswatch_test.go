package binance

import (
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

// Each of the four clients must report a market load that failed, or a reload would
// keep a client that can never load again.
func TestFailedMarketLoadIsNoted(t *testing.T) {
	sandbox.SetGlobalState(true, "http://127.0.0.1:1")
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })

	for name, load := range map[string]func(*BinanceExchange) error{
		"spot":   func(b *BinanceExchange) error { _, err := b.spot.LoadMarkets(); return err },
		"public": func(b *BinanceExchange) error { _, err := b.publicSpot.LoadMarkets(); return err },
		"usdm":   func(b *BinanceExchange) error { _, err := b.usdm.LoadMarkets(); return err },
		"coinm":  func(b *BinanceExchange) error { _, err := b.coinm.LoadMarkets(); return err },
	} {
		t.Run(name, func(t *testing.T) {
			b, err := NewBinanceExchange(config.ExchangeAccount{}, false)
			if err != nil {
				t.Fatal(err)
			}
			if b.MarketsLoadFailed() {
				t.Fatal("a new client says it failed")
			}
			if err := load(b); err == nil {
				t.Fatal("the load must fail with nothing listening")
			}
			if !b.MarketsLoadFailed() {
				t.Error("the failed load was not noted")
			}
		})
	}
}
