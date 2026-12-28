package okx

import (
	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
)

// signFix repairs a CCXT Go bug, present from v4.5.85 to at least v4.5.98:
// Okx.Sign puts the request timestamp into the header map as a *string, and the
// HTTP layer writes header values with fmt.Sprintf("%v"), so OKX receives a
// memory address and refuses every signed call (50112 Invalid
// OK-ACCESS-TIMESTAMP). The signature itself is computed from the real value.
//
// Remove this once sign_test.go passes without it.
type signFix struct {
	*ccxt.Okx
	markets *exchanges.MarketsWatch
}

// Sign signs as CCXT does, then replaces string pointers in the headers with
// the strings they point to.
func (s signFix) Sign(path string, optionalArgs ...any) map[string]any {
	request := s.Okx.Sign(path, optionalArgs...)
	if headers, ok := request["headers"].(map[string]any); ok {
		for name, value := range headers {
			if p, ok := value.(*string); ok && p != nil {
				headers[name] = *p
			}
		}
	}
	return request
}

// FetchMarketsAsync notes how each market load ended; CCXT calls it through
// DerivedExchange too.
func (s signFix) FetchMarketsAsync(args ...any) <-chan ccxt.AsyncResult[[]ccxt.MarketInterface] {
	return s.markets.Watch(s.Okx.FetchMarketsAsync(args...))
}

// newClient is ccxt.NewOkx with signFix installed. CCXT calls Sign through
// DerivedExchange.
func newClient(userConfig map[string]any) *ccxt.Okx {
	ex := ccxt.NewOkx(userConfig)
	ex.DerivedExchange = signFix{ex, &exchanges.MarketsWatch{}}
	return ex
}
