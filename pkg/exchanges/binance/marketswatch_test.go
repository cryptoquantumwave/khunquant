package binance

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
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

// The clients load separately, and one that failed stays unusable whatever the others do.
func TestFailedMarketLoadIsNotHiddenByAnotherClient(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(`{"symbols":[{"symbol":"BTCUSDT","status":"TRADING","baseAsset":"BTC",` +
			`"quoteAsset":"USDT","baseAssetPrecision":8,"quoteAssetPrecision":8,"filters":[]}]}`))
	}))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })

	b, err := NewBinanceExchange(config.ExchangeAccount{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.usdm.LoadMarkets(); err == nil {
		t.Fatal("the load must fail while the venue is down")
	}
	down.Store(false)
	if _, err := b.spot.LoadMarkets(); err != nil {
		t.Fatalf("spot load after the outage: %v", err)
	}
	if !b.MarketsLoadFailed() {
		t.Error("a later load of another client hid the failed one")
	}
}
