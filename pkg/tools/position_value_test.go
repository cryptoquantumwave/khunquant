package tools

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// noQuoteBroker is a USD stock broker whose account has no market-data permission: 1,000 USD
// in cash, NVII with only a last price, MVAL with a market value, and ZZZ with neither.
func noQuoteBroker() *totalValueStubExchange {
	refused := errors.New("webull: Insufficient permission, please subscribe to US_STOCK quotes.")
	row := func(asset, wallet string, qty float64, mv string, lastPriceValue float64) exchanges.WalletBalance {
		return exchanges.WalletBalance{
			Balance: exchanges.Balance{Asset: asset, Free: qty}, WalletType: wallet,
			Extra: map[string]string{"market_value": mv}, LastPriceValue: lastPriceValue,
		}
	}
	return &totalValueStubExchange{
		name:   "webull",
		quotes: []string{"USD"},
		prices: map[string]float64{"USD": 0},
		priceErrs: map[string]error{
			"BTC": refused, "NVII": refused, "MVAL": refused, "ZZZ": refused, "THB": refused,
		},
		balances: []exchanges.WalletBalance{
			row("USD", "cash", 1000, "130", 0),
			row("THB", "cash", 5, "130", 0), // what a broker may report beside cash is the holdings'
			row("NVII", "stock", 8, "0", 100),
			row("MVAL", "stock", 1, "30", 0),
			row("ZZZ", "stock", 5, "0", 0),
		},
	}
}

func webullStubConfig(t *testing.T, account string, ex exchanges.Exchange) *config.Config {
	t.Helper()
	exchanges.RegisterFactory("webull", func(*config.Config) (exchanges.Exchange, error) { return ex, nil })
	exchanges.RegisterAccountFactory("webull", func(*config.Config, string) (exchanges.Exchange, error) { return ex, nil })
	return &config.Config{Exchanges: config.ExchangesConfig{Webull: config.WebullExchangeConfig{
		Enabled:  true,
		Accounts: []config.WebullExchangeAccount{{ExchangeAccount: config.ExchangeAccount{Name: account}}},
	}}}
}

func wantText(t *testing.T, res *ToolResult, want ...string) {
	t.Helper()
	if res.IsError {
		t.Fatalf("error: %s", res.ForLLM)
	}
	for _, w := range want {
		if !strings.Contains(res.ForLLM, w) {
			t.Errorf("the result lacks %q:\n%s", w, res.ForLLM)
		}
	}
}

func TestTotalValue_HoldingValuedFromTheBrokersPosition(t *testing.T) {
	cfg := webullStubConfig(t, "tv-position", noQuoteBroker())
	const source = "valued from the broker's position data, not a live quote: MVAL, NVII"
	for name, args := range map[string]map[string]any{
		"one exchange": {"exchange": "webull", "quote": "USD"},
		"all accounts": {},
	} {
		t.Run(name, func(t *testing.T) {
			res := NewExchangeTotalValueTool(cfg).Execute(context.Background(), args)
			wantText(t, res, "1130.00", source, "could not price: ")
			if _, unpriced, _ := strings.Cut(res.ForLLM, "could not price: "); !strings.Contains(unpriced, "ZZZ") || !strings.Contains(unpriced, "THB") {
				t.Errorf("ZZZ and THB are unknown, not 0:\n%s", res.ForLLM)
			}
		})
	}
}

// THB cash at a USD broker counts at the rate another account gives, in both forms.
func TestTotalValue_ForeignCashAtTheRate(t *testing.T) {
	ex := noQuoteBroker()
	ex.prices["THB"] = 77 // a stock of that ticker: never asked for
	delete(ex.priceErrs, "THB")
	cfg := webullStubConfig(t, "tv-cash", ex)
	newPricedVenue(t, "bitkub").setTicker("USDT/THB", 0, 0, 40)
	cfg.Exchanges.Bitkub = config.BitkubExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{{Name: "tv-cash-rate"}}}
	ex.balances[1].Free = 400
	broker.ResetUSDRateCache()
	for name, args := range map[string]map[string]any{
		"one exchange": {"exchange": "webull", "quote": "USD"},
		"all accounts": {},
	} {
		t.Run(name, func(t *testing.T) {
			res := NewExchangeTotalValueTool(cfg).Execute(context.Background(), args)
			wantText(t, res, "1140.00") // 1,000 USD, 130 of holdings, 400 THB at 40
			if _, unpriced, _ := strings.Cut(res.ForLLM, "could not price: "); strings.Contains(unpriced, "THB") {
				t.Errorf("THB has a rate:\n%s", res.ForLLM)
			}
		})
	}
}

// cashOnlyBroker is a stock broker as get_portfolio_allocation reads it: its plain balances
// are cash, and it sells a stock with the ticker THB.
type cashOnlyBroker struct{ *pricedVenue }

func (cashOnlyBroker) FetchPrice(_ context.Context, asset, quote string) (float64, error) {
	if quote != "USD" {
		return 0, errors.New("only USD quotes are supported")
	}
	return map[string]float64{"THB": 77}[asset], nil
}

func TestPortfolioAllocation_BrokerCashAtTheRate(t *testing.T) {
	v := cashOnlyBroker{newPricedVenue(t, "webull")}
	v.category = broker.CategoryStock
	v.balances = []broker.Balance{{Asset: "USD", Free: 1000}, {Asset: "THB", Free: 400}}
	broker.RegisterFactory("webull", func(*config.Config) (broker.Provider, error) { return v, nil })
	rate := newPricedVenue(t, "bitkub")
	rate.setTicker("USDT/THB", 0, 0, 40)
	rate.balances = nil
	cfg := webullStubConfig(t, "alloc-cash", noQuoteBroker())
	cfg.Exchanges.Bitkub = config.BitkubExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{{Name: "alloc-cash-rate"}}}
	broker.ResetUSDRateCache()
	for _, quote := range []string{"USD", "USDT"} {
		res := NewPortfolioAllocationTool(cfg).Execute(context.Background(), map[string]any{"quote": quote})
		wantText(t, res, "total: 1010.00") // 1,000 USD and 400 THB at 40
	}
}

// The position's value is in the broker's currency: it is not a value in any other quote.
func TestTotalValue_PositionValueIsNotUsedInAnotherQuote(t *testing.T) {
	cfg := webullStubConfig(t, "tv-position-btc", noQuoteBroker())
	res := NewExchangeTotalValueTool(cfg).Execute(context.Background(), map[string]any{"exchange": "webull", "quote": "BTC"})
	if strings.Contains(res.ForLLM, "position data") || strings.Contains(res.ForLLM, "1130") {
		t.Errorf("USD figures were counted as BTC:\n%s", res.ForLLM)
	}
}

// One wallet row of an asset with no known value makes the asset unknown, not smaller.
func TestTotalValue_PartlyKnownAssetIsUnpriced(t *testing.T) {
	ex := noQuoteBroker()
	second := ex.balances[4]
	second.Asset = "NVII"
	ex.balances = []exchanges.WalletBalance{ex.balances[0], ex.balances[2], second}
	cfg := webullStubConfig(t, "tv-position-part", ex)
	res := NewExchangeTotalValueTool(cfg).Execute(context.Background(), map[string]any{"exchange": "webull", "quote": "USD"})
	wantText(t, res, "Total value: 1000.00 USD", "could not price: NVII")
}

func TestTakeSnapshot_SaysWhichPricesAreTheBrokers(t *testing.T) {
	ex := noQuoteBroker()
	ex.balances = slices.Delete(ex.balances, 1, 2) // without the THB cash
	cfg := webullStubConfig(t, "snap-position", ex)
	store := newTestSnapshotStore(t)
	res := NewTakeSnapshotTool(cfg, store).Execute(context.Background(), map[string]any{})
	const source = "Priced from the broker's position data, not a live quote: webull/snap-position:MVAL, webull/snap-position:NVII"
	wantText(t, res, source, "could not price: ")
	wantText(t, NewQuerySnapshotsTool(store).Execute(context.Background(), map[string]any{"include_positions": true}), source)
}

func TestAssetsList_NamesAValueFromTheLastPrice(t *testing.T) {
	cfg := webullStubConfig(t, "assets-position", noQuoteBroker())
	res := NewExchangeBalanceTool(cfg).Execute(context.Background(), map[string]any{"exchange": "webull"})
	wantText(t, res,
		"NVII: 100.00 USD at the last price in the broker's position data, not a live quote",
		"ZZZ: value unknown")
	for _, not := range []string{"USD: value", "THB: value", "MVAL: "} {
		if strings.Contains(res.ForLLM, not) {
			t.Errorf("%q should not be noted:\n%s", not, res.ForLLM)
		}
	}
}
