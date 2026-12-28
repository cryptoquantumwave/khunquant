package exchanges

import (
	"sync/atomic"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// MarketsWatch remembers that a ccxt client failed to load its markets. CCXT counts a
// failed load as loaded and never tries again, so such a client stays unusable and must
// not be kept across a settings reload.
type MarketsWatch struct{ failed atomic.Bool }

// Failed reports whether the last market load failed.
func (w *MarketsWatch) Failed() bool { return w.failed.Load() }

// Watch passes a FetchMarketsAsync result on and notes how it ended.
func (w *MarketsWatch) Watch(
	in <-chan ccxt.AsyncResult[[]ccxt.MarketInterface],
) <-chan ccxt.AsyncResult[[]ccxt.MarketInterface] {
	out := make(chan ccxt.AsyncResult[[]ccxt.MarketInterface], 1)
	go func() {
		defer close(out)
		if r, ok := <-in; ok {
			w.failed.Store(r.Err != nil)
			out <- r
		}
	}()
	return out
}
