package snapshot

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// rateProvider is a crypto account that lists USDT/THB at 40, or refuses.
type rateProvider struct {
	broker.MarketDataProvider
	down bool
}

func (p *rateProvider) ID() string                     { return "bitkub" }
func (p *rateProvider) Category() broker.AssetCategory { return broker.CategoryCrypto }
func (p *rateProvider) FetchTicker(_ context.Context, symbol string) (ccxt.Ticker, error) {
	if p.down || symbol != "USDT/THB" {
		return ccxt.Ticker{}, errors.New("no such market")
	}
	last := 40.0
	return ccxt.Ticker{Last: &last}, nil
}

// cashBroker is a USD stock broker with cash in USD and THB and one holding. It sells a
// stock with the ticker THB, as a broker that takes any asset for a ticker would.
type cashBroker struct{ collectorWalletExchange }

func (*cashBroker) SupportedQuotes() []string { return []string{"USD"} }

func newCashBroker(thb float64, prices map[string]float64) *cashBroker {
	row := func(asset, wallet string, qty float64, mv string) exchanges.WalletBalance {
		return exchanges.WalletBalance{Balance: exchanges.Balance{Asset: asset, Free: qty}, WalletType: wallet,
			Extra: map[string]string{"market_value": mv}}
	}
	prices["USD"], prices["AAPL"] = 0, 130
	return &cashBroker{collectorWalletExchange{
		walletTypes: []string{"all"},
		allBalances: []exchanges.WalletBalance{row("USD", "cash", 1000, "130"), row("THB", "cash", thb, "130"), row("AAPL", "stock", 1, "130")},
		prices:      prices,
	}}
}

// collectCash collects a Webull account next to a crypto account that is in the config only
// for its rate.
func collectCash(t *testing.T, account string, ex exchanges.Exchange, rate *rateProvider) (*CollectResult, string) {
	t.Helper()
	exchanges.RegisterAccountFactory("webull", func(*config.Config, string) (exchanges.Exchange, error) { return ex, nil })
	cfg := webullCfgForAccounts(account)
	if rate != nil {
		broker.RegisterAccountFactory("bitkub", func(*config.Config, string) (broker.Provider, error) { return rate, nil })
		cfg.Exchanges.Bitkub = config.BitkubExchangeConfig{Enabled: true, Accounts: []config.ExchangeAccount{{Name: account}}}
	}
	broker.ResetUSDRateCache()
	t.Cleanup(broker.ResetUSDRateCache)
	res, err := CollectFromExchanges(context.Background(), cfg, CollectOptions{Source: "webull"})
	if err != nil {
		t.Fatal(err)
	}
	return res, "webull/" + account
}

func positionOf(t *testing.T, res *CollectResult, asset string) Position {
	t.Helper()
	for _, p := range res.Snapshot.Positions {
		if p.Asset == asset {
			return p
		}
	}
	t.Fatalf("no %s position in %+v", asset, res.Snapshot.Positions)
	return Position{}
}

// Cash in another currency is worth its amount at the USD rate, whatever the broker reports
// beside it and whatever it answers for a ticker of that name.
func TestCollect_ForeignBrokerCashAtTheRate(t *testing.T) {
	for name, prices := range map[string]map[string]float64{"no such ticker": {}, "a stock of that name": {"THB": 77}} {
		t.Run(name, func(t *testing.T) {
			res, acct := collectCash(t, "cash-rate-"+name[:1], newCashBroker(400, prices), &rateProvider{})
			if p := positionOf(t, res, "THB"); math.Abs(p.Value-10) > 1e-9 || math.Abs(p.Price-0.025) > 1e-12 || p.Meta[MetaPriceSource] != "" {
				t.Errorf("400 THB at 40 = %+v, want 10 USD", p)
			}
			if got := res.AccountTotals[acct]; math.Abs(got-1140) > 1e-9 {
				t.Errorf("account total = %v, want 1140", got)
			}
			if len(res.Errors) != 0 {
				t.Errorf("errors: %v", res.Errors)
			}
		})
	}
}

// With no rate the cash is unpriced by the rule of every other asset: named, in no total,
// and its account has no total to compare.
func TestCollect_ForeignBrokerCashWithoutARateIsUnpriced(t *testing.T) {
	for name, rate := range map[string]*rateProvider{"no other account": nil, "rate down": {down: true}} {
		t.Run(name, func(t *testing.T) {
			res, acct := collectCash(t, "cash-norate-"+name[:1], newCashBroker(400, map[string]float64{"THB": 77}), rate)
			if p := positionOf(t, res, "THB"); p.Value != 0 || p.Quantity != 400 {
				t.Errorf("THB = %+v, want 400 with no value", p)
			}
			if got := res.UnpricedByAccount[acct]; !slices.Equal(got, []string{"THB"}) || !res.OnlyUnpricedErrors() {
				t.Errorf("unpriced = %v, errors = %v", res.UnpricedByAccount, res.Errors)
			}
			if got, ok := res.AccountTotals[acct]; ok {
				t.Errorf("an account with unpriced cash has the total %v", got)
			}
			if got := res.Snapshot.TotalValue; got != 1130 {
				t.Errorf("total = %v, want 1130: the priced part", got)
			}
		})
	}
}

// revaluedBroker is cashBroker after a change in how it is valued.
type revaluedBroker struct{ *cashBroker }

func (revaluedBroker) ValuationRevision() string { return "r2" }

// The revision is part of what makes two totals comparable, and does not depend on what
// the account holds: cash that is exchanged away must not make the next total incomparable.
func TestCollect_ValuationRevisionInTheWalletList(t *testing.T) {
	for _, thb := range []float64{400, 0} {
		res, acct := collectCash(t, "cash-revision", revaluedBroker{newCashBroker(thb, map[string]float64{})}, &rateProvider{})
		if got := res.AccountWallets[acct]; !slices.Equal(got, []string{"all", "valued:r2"}) {
			t.Errorf("%v THB: wallets = %v", thb, got)
		}
	}
}
