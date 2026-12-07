package binance

// BinanceBrokerAdapter wraps BinanceExchange to implement the broker provider interfaces.
// It satisfies: broker.PortfolioProvider, broker.MarketDataProvider,
// broker.TradingProvider, broker.TransferProvider.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// catchPanic converts a CCXT panic into a Go error.
func catchPanic(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New(compactCCXTMessage(fmt.Sprint(r)))
		}
	}()
	if err := fn(); err != nil {
		return compactCCXTError(err)
	}
	return nil
}

// BinanceBrokerAdapter wraps BinanceExchange with the broker.Provider hierarchy.
type BinanceBrokerAdapter struct {
	*BinanceExchange
}

// newBrokerAdapter creates a BinanceBrokerAdapter from resolved credentials.
func newBrokerAdapter(creds config.ExchangeAccount, testnet bool) (*BinanceBrokerAdapter, error) {
	ex, err := NewBinanceExchange(creds, testnet)
	if err != nil {
		return nil, err
	}
	if creds.APIKey.String() != "" {
		logger.RegisterSecret(creds.APIKey.String())
	}
	if creds.Secret.String() != "" {
		logger.RegisterSecret(creds.Secret.String())
	}
	return &BinanceBrokerAdapter{BinanceExchange: ex}, nil
}

// --- broker.Provider ---

func (a *BinanceBrokerAdapter) ID() string { return Name }

func (a *BinanceBrokerAdapter) Category() broker.AssetCategory { return broker.CategoryCrypto }

func (a *BinanceBrokerAdapter) GetMarketStatus(_ context.Context, symbol string) (broker.MarketStatus, error) {
	ticker, err := a.publicSpot.FetchTicker(symbol)
	if err != nil {
		return broker.MarketUnknown, fmt.Errorf("binance: GetMarketStatus: %w", err)
	}
	if ticker.Last != nil {
		return broker.MarketOpen, nil
	}
	return broker.MarketUnknown, nil
}

// --- broker.PortfolioProvider ---

func (a *BinanceBrokerAdapter) GetBalances(ctx context.Context) ([]broker.Balance, error) {
	bals, err := a.BinanceExchange.GetBalances(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]broker.Balance, len(bals))
	for i, b := range bals {
		out[i] = broker.Balance{Asset: b.Asset, Free: b.Free, Locked: b.Locked}
	}
	return out, nil
}

func (a *BinanceBrokerAdapter) GetWalletBalances(ctx context.Context, walletType string) ([]broker.WalletBalance, error) {
	bals, err := a.BinanceExchange.GetWalletBalances(ctx, walletType)
	if err != nil {
		return nil, err
	}
	out := make([]broker.WalletBalance, len(bals))
	for i, b := range bals {
		out[i] = broker.WalletBalance{
			Balance:    broker.Balance{Asset: b.Asset, Free: b.Free, Locked: b.Locked},
			WalletType: b.WalletType,
			Extra:      b.Extra,
		}
	}
	return out, nil
}

func (a *BinanceBrokerAdapter) FetchPrice(ctx context.Context, asset, quote string) (float64, error) {
	return a.BinanceExchange.FetchPrice(ctx, asset, quote)
}

func (a *BinanceBrokerAdapter) SupportedWalletTypes() []string {
	return a.BinanceExchange.SupportedWalletTypes()
}

// --- broker.MarketDataProvider ---

func (a *BinanceBrokerAdapter) FetchTicker(_ context.Context, symbol string) (t ccxt.Ticker, err error) {
	err = catchPanic(func() error { t, err = a.publicSpot.FetchTicker(symbol); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchTickers(_ context.Context, symbols []string) (result map[string]ccxt.Ticker, err error) {
	var tickers ccxt.Tickers
	err = catchPanic(func() error {
		var e error
		if len(symbols) == 0 {
			tickers, e = a.publicSpot.FetchTickers()
		} else {
			tickers, e = a.publicSpot.FetchTickers(ccxt.WithFetchTickersSymbols(symbols))
		}
		return e
	})
	if err != nil {
		return nil, fmt.Errorf("binance: FetchTickers: %w", err)
	}
	return tickers.Tickers, nil
}

func (a *BinanceBrokerAdapter) FetchOHLCV(_ context.Context, symbol, timeframe string, since *int64, limit int) (out []ccxt.OHLCV, err error) {
	opts := []ccxt.FetchOHLCVOptions{ccxt.WithFetchOHLCVTimeframe(timeframe)}
	if since != nil {
		opts = append(opts, ccxt.WithFetchOHLCVSince(*since))
	}
	if limit > 0 {
		opts = append(opts, ccxt.WithFetchOHLCVLimit(int64(limit)))
	}
	err = catchPanic(func() error { out, err = a.publicSpot.FetchOHLCV(symbol, opts...); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchOrderBook(_ context.Context, symbol string, depth int) (ob ccxt.OrderBook, err error) {
	err = catchPanic(func() error {
		if depth > 0 {
			ob, err = a.publicSpot.FetchOrderBook(symbol, ccxt.WithFetchOrderBookLimit(int64(depth)))
		} else {
			ob, err = a.publicSpot.FetchOrderBook(symbol)
		}
		return err
	})
	return
}

func (a *BinanceBrokerAdapter) LoadMarkets(_ context.Context) (m map[string]ccxt.MarketInterface, err error) {
	err = catchPanic(func() error { m, err = a.publicSpot.LoadMarkets(); return err })
	return
}

// --- broker.TradingProvider ---

func (a *BinanceBrokerAdapter) CreateOrder(_ context.Context, symbol, orderType, side string, amount float64, price *float64, params map[string]interface{}) (o ccxt.Order, err error) {
	opts := []ccxt.CreateOrderOptions{}
	if price != nil {
		opts = append(opts, ccxt.WithCreateOrderPrice(*price))
	}
	if len(params) > 0 {
		opts = append(opts, ccxt.WithCreateOrderParams(params))
	}
	err = catchPanic(func() error { o, err = a.spot.CreateOrder(symbol, orderType, side, amount, opts...); return err })
	return
}

func (a *BinanceBrokerAdapter) CancelOrder(_ context.Context, id, symbol string) (o ccxt.Order, err error) {
	err = catchPanic(func() error { o, err = a.spot.CancelOrder(id, ccxt.WithCancelOrderSymbol(symbol)); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchOrder(_ context.Context, id, symbol string) (o ccxt.Order, err error) {
	err = catchPanic(func() error { o, err = a.spot.FetchOrder(id, ccxt.WithFetchOrderSymbol(symbol)); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchOpenOrders(_ context.Context, symbol string) (orders []ccxt.Order, err error) {
	err = catchPanic(func() error {
		if symbol != "" {
			orders, err = a.spot.FetchOpenOrders(ccxt.WithFetchOpenOrdersSymbol(symbol))
		} else {
			orders, err = a.spot.FetchOpenOrders()
		}
		return err
	})
	return
}

func (a *BinanceBrokerAdapter) FetchClosedOrders(_ context.Context, symbol string, since *int64, limit int) (orders []ccxt.Order, err error) {
	opts := []ccxt.FetchClosedOrdersOptions{}
	if symbol != "" {
		opts = append(opts, ccxt.WithFetchClosedOrdersSymbol(symbol))
	}
	if since != nil {
		opts = append(opts, ccxt.WithFetchClosedOrdersSince(*since))
	}
	if limit > 0 {
		opts = append(opts, ccxt.WithFetchClosedOrdersLimit(int64(limit)))
	}
	err = catchPanic(func() error { orders, err = a.spot.FetchClosedOrders(opts...); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchMyTrades(_ context.Context, symbol string, since *int64, limit int) (trades []ccxt.Trade, err error) {
	opts := []ccxt.FetchMyTradesOptions{}
	if symbol != "" {
		opts = append(opts, ccxt.WithFetchMyTradesSymbol(symbol))
	}
	if since != nil {
		opts = append(opts, ccxt.WithFetchMyTradesSince(*since))
	}
	if limit > 0 {
		opts = append(opts, ccxt.WithFetchMyTradesLimit(int64(limit)))
	}
	err = catchPanic(func() error { trades, err = a.spot.FetchMyTrades(opts...); return err })
	return
}

// --- broker.ClientIDCapable / broker.ClientIDLookup ---
//
// Established from the pinned ccxt source (see the doc of broker.ClientIDCapable):
// the unified params key "clientOrderId" is sent as "newClientOrderId" for spot and
// USDT-M orders, and fetchOrder takes it back as "origClientOrderId". Length and
// charset limits are not stated in the source, so the conservative 32 letters and
// digits are used.

// ClientOrderIDKey reports the params key and the longest client order ID for a
// plain (market or limit) order in either market.
func (a *BinanceBrokerAdapter) ClientOrderIDKey(market string) (string, int, bool) {
	switch market {
	case broker.OrderMarketSpot, broker.OrderMarketFutures:
		return "clientOrderId", 32, true
	}
	return "", 0, false
}

// FetchOrderByClientID fetches one order by client order ID. found is false when
// the exchange answers OrderNotFound (binance -2013, -2011).
func (a *BinanceBrokerAdapter) FetchOrderByClientID(_ context.Context, market, symbol, clientOrderID string) (o ccxt.Order, found bool, err error) {
	if err := a.requireAuth(); err != nil {
		return o, false, err
	}
	opts := []ccxt.FetchOrderOptions{
		ccxt.WithFetchOrderSymbol(symbol),
		ccxt.WithFetchOrderParams(map[string]any{"clientOrderId": clientOrderID}),
	}
	switch market {
	case broker.OrderMarketSpot:
		err = catchPanic(func() error { o, err = a.spot.FetchOrder(clientOrderID, opts...); return err })
	case broker.OrderMarketFutures:
		err = catchPanic(func() error { o, err = a.usdm.FetchOrder(clientOrderID, opts...); return err })
	default:
		return o, false, fmt.Errorf("binance: unknown market %q", market)
	}
	if err != nil {
		if broker.IsOrderNotFound(err) {
			return ccxt.Order{}, false, nil
		}
		return ccxt.Order{}, false, err
	}
	return o, true, nil
}

// --- broker.TransferProvider ---

func (a *BinanceBrokerAdapter) Transfer(_ context.Context, asset string, amount float64, fromAccount, toAccount string) (ccxt.TransferEntry, error) {
	return a.spot.Transfer(asset, amount, fromAccount, toAccount)
}

// --- broker.FuturesProvider ---

func (a *BinanceBrokerAdapter) SetFuturesLeverage(_ context.Context, symbol string, leverage int64, marginMode, positionSide string) (out map[string]interface{}, err error) {
	if err := a.requireAuth(); err != nil {
		return nil, err
	}
	params := map[string]interface{}{}
	if positionSide != "" {
		params["positionSide"] = strings.ToUpper(positionSide)
	}
	logger.DebugCF("binance-leverage", "SetFuturesLeverage request", map[string]any{
		"symbol": symbol, "leverage": leverage, "marginMode": marginMode, "positionSide": positionSide,
	})
	if marginMode != "" {
		// Binance requires margin mode to be changed with a separate endpoint.
		marginErr := catchPanic(func() error {
			_, err = a.usdm.SetMarginMode(strings.ToUpper(marginMode), ccxt.WithSetMarginModeSymbol(symbol))
			return err
		})
		if marginErr != nil && !strings.Contains(strings.ToLower(marginErr.Error()), "no need to change margin type") {
			logger.WarnCF("binance-leverage", "SetMarginMode failed", map[string]any{
				"symbol": symbol, "marginMode": marginMode, "error": marginErr.Error(),
			})
			return nil, fmt.Errorf("binance futures: set margin mode: %w", marginErr)
		}
	}
	err = catchPanic(func() error {
		res, e := a.usdm.SetLeverage(leverage, ccxt.WithSetLeverageSymbol(symbol), ccxt.WithSetLeverageParams(params))
		if e != nil {
			return e
		}
		out = res
		return nil
	})
	if err != nil {
		logger.WarnCF("binance-leverage", "SetFuturesLeverage failed", map[string]any{
			"symbol": symbol, "leverage": leverage, "error": err.Error(),
		})
		return nil, fmt.Errorf("binance futures: set leverage: %w", err)
	}
	if len(out) > 0 {
		logger.InfoCF("binance-leverage", "SetFuturesLeverage response", map[string]any{
			"symbol": symbol, "response": out,
		})
	}
	return out, nil
}

func (a *BinanceBrokerAdapter) CreateFuturesOrder(_ context.Context, req broker.FuturesOrderRequest) (o ccxt.Order, err error) {
	if err := a.requireAuth(); err != nil {
		return o, err
	}
	opts := []ccxt.CreateOrderOptions{}
	if req.Price != nil {
		opts = append(opts, ccxt.WithCreateOrderPrice(*req.Price))
	}
	params := copyParams(req.Params)
	if req.PositionSide != "" {
		params["positionSide"] = strings.ToUpper(req.PositionSide)
	}
	if req.ReduceOnly {
		params["reduceOnly"] = true
	}
	if len(params) > 0 {
		opts = append(opts, ccxt.WithCreateOrderParams(params))
	}
	err = catchPanic(func() error {
		o, err = a.usdm.CreateOrder(req.Symbol, req.OrderType, req.Side, req.Amount, opts...)
		return err
	})
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesOrder(_ context.Context, id, symbol string) (o ccxt.Order, err error) {
	err = catchPanic(func() error { o, err = a.usdm.FetchOrder(id, ccxt.WithFetchOrderSymbol(symbol)); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesOpenOrders(_ context.Context, symbol string) (orders []ccxt.Order, err error) {
	err = catchPanic(func() error {
		if symbol != "" {
			orders, err = a.usdm.FetchOpenOrders(ccxt.WithFetchOpenOrdersSymbol(symbol))
		} else {
			orders, err = a.usdm.FetchOpenOrders()
		}
		return err
	})
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesPositions(_ context.Context, symbols []string) (positions []ccxt.Position, err error) {
	opts := []ccxt.FetchPositionsOptions{}
	if len(symbols) > 0 {
		opts = append(opts, ccxt.WithFetchPositionsSymbols(symbols))
	}
	err = catchPanic(func() error { positions, err = a.usdm.FetchPositions(opts...); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesFundingRate(_ context.Context, symbol string) (rate ccxt.FundingRate, err error) {
	err = catchPanic(func() error { rate, err = a.usdm.FetchFundingRate(symbol); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesFundingRates(_ context.Context, symbols []string) (map[string]ccxt.FundingRate, error) {
	var out map[string]ccxt.FundingRate
	err := catchPanic(func() error {
		var opts []ccxt.FetchFundingRatesOptions
		if len(symbols) > 0 {
			opts = append(opts, ccxt.WithFetchFundingRatesSymbols(symbols))
		}
		res, e := a.usdm.FetchFundingRates(opts...)
		if e != nil {
			return e
		}
		out = res.FundingRates
		return nil
	})
	if out == nil {
		out = map[string]ccxt.FundingRate{}
	}
	return out, err
}

func (a *BinanceBrokerAdapter) FetchFuturesFundingHistory(_ context.Context, symbol string, since *int64, limit int) (history []ccxt.FundingHistory, err error) {
	opts := []ccxt.FetchFundingHistoryOptions{}
	if symbol != "" {
		opts = append(opts, ccxt.WithFetchFundingHistorySymbol(symbol))
	}
	if since != nil {
		opts = append(opts, ccxt.WithFetchFundingHistorySince(*since))
	}
	if limit > 0 {
		opts = append(opts, ccxt.WithFetchFundingHistoryLimit(int64(limit)))
	}
	err = catchPanic(func() error { history, err = a.usdm.FetchFundingHistory(opts...); return err })
	return
}

// FetchPublicFundingRateHistory returns up to limit funding-rate rows of symbol, oldest
// first, or every row there is when the history is shorter. ccxt's built-in `paginate` is
// not wired for this method in ccxt-go (panics "method not found"), so the pages are walked
// by pageFundingRateHistory.
//
// With since nil the rows are the latest limit (the rows a trailing window is averaged
// over); with since set they are the first limit from it.
func (a *BinanceBrokerAdapter) FetchPublicFundingRateHistory(_ context.Context, symbol string, since *int64, limit int) (history []ccxt.FundingRateHistory, err error) {
	fetch := func(since *int64, until int64, limit int) ([]ccxt.FundingRateHistory, error) {
		opts := []ccxt.FetchFundingRateHistoryOptions{ccxt.WithFetchFundingRateHistoryLimit(int64(limit))}
		if symbol != "" {
			opts = append(opts, ccxt.WithFetchFundingRateHistorySymbol(symbol))
		}
		if since != nil {
			opts = append(opts, ccxt.WithFetchFundingRateHistorySince(*since))
		}
		if until > 0 {
			// ccxt maps the unified `until` to Binance's endTime (inclusive).
			opts = append(opts, ccxt.WithFetchFundingRateHistoryParams(map[string]any{"until": until}))
		}
		return a.usdm.FetchFundingRateHistory(opts...)
	}
	err = catchPanic(func() error {
		var e error
		history, e = pageFundingRateHistory(fetch, since, limit)
		return e
	})
	return
}

const (
	// binanceFundingPageMax is the most rows /fapi/v1/fundingRate returns in one page.
	binanceFundingPageMax = 1000
	// binanceFundingMinPage is the smallest page the request budget assumes. Binance cuts a
	// page at 500 rows when the request has no startTime, whatever limit says (measured
	// against the public endpoint: limit=1000 and no startTime answers 500 rows, with a
	// startTime up to 1000); the walk never relies on that figure, only its budget does.
	binanceFundingMinPage = 100
)

// fundingPageFetcher is one /fapi/v1/fundingRate request: the rows from since (startTime, nil
// when absent) up to until (endTime, inclusive, 0 when absent), at most limit of them, oldest
// first. With no startTime the exchange answers the latest rows before endTime; with one it
// answers the first rows from it.
type fundingPageFetcher func(since *int64, until int64, limit int) ([]ccxt.FundingRateHistory, error)

// pageFundingRateHistory walks the pages and returns up to limit rows, oldest first, with no
// timestamp twice. A page that comes back short is NOT the end of the history (Binance cuts a
// page at 500 rows when there is no startTime, however many were asked for): the walk ends
// on an empty page, on a page with nothing beyond the rows already held, or when limit rows
// are in. It never sends more than ceil(limit/100)+2 requests.
//
// since nil: backward from the newest row, each page ending (endTime) just before the oldest
// row held, so the result is the latest limit rows. 549 rows of an 8h symbol take 2 requests
// (500, then the 49 older), 1100 take 3 (500, 500, 100), a 300-row listing 2 (300, then an
// empty page). The count follows the rows, not the interval: a 1h symbol's 8,832 rows take 18.
// since set: forward from it, each page starting just after the newest row held.
func pageFundingRateHistory(fetch fundingPageFetcher, since *int64, limit int) ([]ccxt.FundingRateHistory, error) {
	if limit <= 0 {
		limit = 100
	}
	var (
		rows  []ccxt.FundingRateHistory
		seen  = map[int64]bool{}
		until int64   // backward: endTime of the next page, 0 = none yet
		from  = since // forward: startTime of the next page
		edge  int64   // backward: oldest timestamp held; forward: newest
	)
	budget := (limit+binanceFundingMinPage-1)/binanceFundingMinPage + 2
	for req := 0; req < budget && len(rows) < limit; req++ {
		page, err := fetch(from, until, min(limit-len(rows), binanceFundingPageMax))
		if err != nil {
			return nil, err
		}
		moved := false
		for _, r := range page {
			if r.Timestamp == nil || seen[*r.Timestamp] {
				continue
			}
			// A row on the wrong side of the edge is one this walk has already passed.
			if edge != 0 && ((since == nil && *r.Timestamp >= edge) || (since != nil && *r.Timestamp <= edge)) {
				continue
			}
			seen[*r.Timestamp] = true
			rows = append(rows, r)
			moved = true
		}
		if !moved {
			break // an empty page, or one with nothing new: the end of the history
		}
		if since == nil {
			edge = oldestTimestamp(rows)
			until = edge - 1
		} else {
			edge = newestTimestamp(rows)
			next := edge + 1
			from = &next
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return *rows[i].Timestamp < *rows[j].Timestamp })
	if len(rows) > limit {
		if since == nil {
			rows = rows[len(rows)-limit:]
		} else {
			rows = rows[:limit]
		}
	}
	return rows, nil
}

func oldestTimestamp(rows []ccxt.FundingRateHistory) int64 {
	var m int64
	for _, r := range rows {
		if r.Timestamp != nil && (m == 0 || *r.Timestamp < m) {
			m = *r.Timestamp
		}
	}
	return m
}

func newestTimestamp(rows []ccxt.FundingRateHistory) int64 {
	var m int64
	for _, r := range rows {
		if r.Timestamp != nil && *r.Timestamp > m {
			m = *r.Timestamp
		}
	}
	return m
}

func (a *BinanceBrokerAdapter) LoadFuturesMarkets(_ context.Context) (markets map[string]ccxt.MarketInterface, err error) {
	err = catchPanic(func() error { markets, err = a.usdm.LoadMarkets(); return err })
	return
}

func (a *BinanceBrokerAdapter) FetchFuturesMarkPrice(_ context.Context, symbol string) (price float64, err error) {
	err = catchPanic(func() error {
		ticker, e := a.usdm.FetchTicker(symbol)
		if e != nil {
			return e
		}
		// Mark price may be in Info map or fallback to Last price
		if ticker.Last != nil && *ticker.Last > 0 {
			price = *ticker.Last
		} else {
			return fmt.Errorf("no price available for %s", symbol)
		}
		return nil
	})
	return
}

func (a *BinanceBrokerAdapter) CancelFuturesOrder(_ context.Context, id, symbol string) (o ccxt.Order, err error) {
	if err := a.requireAuth(); err != nil {
		return o, err
	}
	err = catchPanic(func() error { o, err = a.usdm.CancelOrder(id, ccxt.WithCancelOrderSymbol(symbol)); return err })
	return
}

func (a *BinanceBrokerAdapter) CancelAllFuturesOrders(_ context.Context, symbol string) (orders []ccxt.Order, err error) {
	if err := a.requireAuth(); err != nil {
		return nil, err
	}
	err = catchPanic(func() error {
		if symbol != "" {
			orders, err = a.usdm.CancelAllOrders(ccxt.WithCancelAllOrdersSymbol(symbol))
		} else {
			orders, err = a.usdm.CancelAllOrders()
		}
		return err
	})
	return
}

func copyParams(in map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func init() {
	broker.RegisterFactory(Name, func(cfg *config.Config) (broker.Provider, error) {
		acc, ok := cfg.Exchanges.Binance.ResolveAccount("")
		if !ok {
			// No credentials configured — create a public-only instance for market data.
			return newBrokerAdapter(config.ExchangeAccount{}, cfg.Exchanges.Binance.Testnet)
		}
		return newBrokerAdapter(acc, cfg.Exchanges.Binance.Testnet)
	})
	broker.RegisterAccountFactory(Name, func(cfg *config.Config, accountName string) (broker.Provider, error) {
		acc, ok := cfg.Exchanges.Binance.ResolveAccount(accountName)
		if !ok {
			var names []string
			for i, a := range cfg.Exchanges.Binance.Accounts {
				n := a.Name
				if n == "" {
					n = fmt.Sprintf("%d", i+1)
				}
				names = append(names, n)
			}
			return nil, fmt.Errorf("%s: account %q not found (available: %v)", Name, accountName, names)
		}
		return newBrokerAdapter(acc, cfg.Exchanges.Binance.Testnet)
	})
}
