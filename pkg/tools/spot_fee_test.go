package tools

import (
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// A fee the exchange says it took in the quote currency is not a base quantity to
// multiply by the price.
func TestSpotFeeCostUSDT_FeeInQuoteCurrency(t *testing.T) {
	cost, sym := 2.0, "SUI/THB"
	of := func(cur string) ccxt.Order {
		return ccxt.Order{Symbol: &sym, Fee: ccxt.Fee{Cost: &cost, Currency: &cur}}
	}
	if got := spotFeeCostUSDT(of("THB"), "buy", 24); got != 0 {
		t.Errorf("a THB fee on a buy: %v USDT", got)
	}
	if got := spotFeeCostUSDT(of("SUI"), "buy", 24); got != 48 {
		t.Errorf("a base fee on a buy: %v", got)
	}
	usdt := "SUI/USDT"
	o := of("USDT")
	o.Symbol = &usdt
	if got := spotFeeCostUSDT(o, "buy", 24); got != 2 {
		t.Errorf("a USDT fee on a buy: %v", got)
	}
}
