package binance

import (
	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
)

// CCXT calls FetchMarkets through DerivedExchange, so these see every market load.

type watchedSpot struct {
	*ccxt.Binance
	markets *exchanges.MarketsWatch
}

func (w watchedSpot) FetchMarketsAsync(args ...any) <-chan ccxt.AsyncResult[[]ccxt.MarketInterface] {
	return w.markets.Watch(w.Binance.FetchMarketsAsync(args...))
}

type watchedUSDM struct {
	*ccxt.Binanceusdm
	markets *exchanges.MarketsWatch
}

func (w watchedUSDM) FetchMarketsAsync(args ...any) <-chan ccxt.AsyncResult[[]ccxt.MarketInterface] {
	return w.markets.Watch(w.Binanceusdm.FetchMarketsAsync(args...))
}

type watchedCoinM struct {
	*ccxt.Binancecoinm
	markets *exchanges.MarketsWatch
}

func (w watchedCoinM) FetchMarketsAsync(args ...any) <-chan ccxt.AsyncResult[[]ccxt.MarketInterface] {
	return w.markets.Watch(w.Binancecoinm.FetchMarketsAsync(args...))
}

// MarketsLoadFailed reports that one of the clients could not load its markets and will
// not try again.
func (b *BinanceExchange) MarketsLoadFailed() bool {
	for i := range b.markets {
		if b.markets[i].Failed() {
			return true
		}
	}
	return false
}
