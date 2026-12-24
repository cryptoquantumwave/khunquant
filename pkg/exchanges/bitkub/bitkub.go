package bitkub

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/utils"
)

// Name is the canonical identifier for this exchange.
const Name = "bitkub"

// BitkubExchange implements exchanges.PricedExchange using Bitkub REST API.
type BitkubExchange struct {
	apiKey    string
	apiSecret string
	client    *http.Client
	hasAuth   bool
}

// NewBitkubExchange creates a new BitkubExchange using resolved credentials.
// If credentials are empty, a public-only instance is created for market data endpoints.
func NewBitkubExchange(creds config.ExchangeAccount) (*BitkubExchange, error) {
	hasAuth := creds.APIKey.String() != "" && creds.Secret.String() != ""
	client, err := utils.CreateExchangeHTTPClient(Name, creds.Proxy, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("bitkub: %w", err)
	}
	return &BitkubExchange{
		apiKey:    creds.APIKey.String(),
		apiSecret: creds.Secret.String(),
		client:    client,
		hasAuth:   hasAuth,
	}, nil
}

func (b *BitkubExchange) requireAuth() error {
	if !b.hasAuth {
		return fmt.Errorf("bitkub: api_key and secret are required for this operation")
	}
	return nil
}

// Name returns the exchange identifier.
func (b *BitkubExchange) Name() string { return Name }

// SupportedWalletTypes returns all wallet types this exchange supports.
func (b *BitkubExchange) SupportedWalletTypes() []string {
	return []string{"spot", "all"}
}

// SupportedQuotes implements exchanges.QuoteLister.
func (b *BitkubExchange) SupportedQuotes() []string {
	return []string{"THB", "USDT"}
}

// GetBalances implements the basic Exchange interface.
func (b *BitkubExchange) GetBalances(ctx context.Context) ([]exchanges.Balance, error) {
	if err := b.requireAuth(); err != nil {
		return nil, err
	}
	wb, err := b.getSpotBalances(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]exchanges.Balance, len(wb))
	for i, w := range wb {
		out[i] = w.Balance
	}
	return out, nil
}

// GetWalletBalances implements WalletExchange.
func (b *BitkubExchange) GetWalletBalances(ctx context.Context, walletType string) ([]exchanges.WalletBalance, error) {
	if err := b.requireAuth(); err != nil {
		return nil, err
	}
	switch walletType {
	case "spot", "all":
		return b.getSpotBalances(ctx)
	default:
		return nil, fmt.Errorf("bitkub: unsupported wallet type %q (supported: %v)", walletType, b.SupportedWalletTypes())
	}
}

// FetchPrice implements PricedExchange.
// Bitkub only lists pairs against THB (e.g. BTC_THB). When a different quote
// currency is requested (e.g. USDT), the price is converted via THB as an
// intermediate: price_in_quote = asset_THB / quote_THB.
// Returns (0, nil) when asset == quote (face value).
func (b *BitkubExchange) FetchPrice(ctx context.Context, asset, quote string) (float64, error) {
	upper := strings.ToUpper(asset)
	upperQuote := strings.ToUpper(quote)

	if upper == upperQuote {
		return 0, nil
	}

	tickers, err := b.fetchTickers(ctx)
	if err != nil {
		return 0, err
	}

	// Fast path: direct pair exists (e.g. BTC_THB when quote is THB).
	if price, ok := tickers[upper+"_"+upperQuote]; ok {
		return price, nil
	}

	// Bitkub only quotes in THB — convert via THB as intermediate.
	// Special case: asset IS THB → 1 THB = 1/quote_THB_rate quote units.
	if upper == "THB" {
		if quoteTHBRate, ok := tickers[upperQuote+"_THB"]; ok && quoteTHBRate > 0 {
			return 1.0 / quoteTHBRate, nil
		}
		return 0, fmt.Errorf("bitkub: no %s_THB pair to convert THB to %s", upperQuote, upperQuote)
	}

	// General case: asset_THB / quote_THB = asset price in requested quote.
	assetTHB, hasAsset := tickers[upper+"_THB"]
	if !hasAsset {
		return 0, fmt.Errorf("bitkub: no %s_THB pair available", upper)
	}

	// If quote IS THB no conversion needed.
	if upperQuote == "THB" {
		return assetTHB, nil
	}

	quoteTHB, hasQuote := tickers[upperQuote+"_THB"]
	if !hasQuote || quoteTHB == 0 {
		return 0, fmt.Errorf("bitkub: no %s_THB pair to convert from THB to %s", upperQuote, upperQuote)
	}

	return assetTHB / quoteTHB, nil
}

// ---- Response types ----

// walletBalancesResponse is the v4 envelope. Code is "0" on success and a string
// such as "A1003-MK" on failure.
type walletBalancesResponse struct {
	Code    numericString   `json:"code"`
	Message string          `json:"message"`
	Data    []walletBalance `json:"data"`
}

type walletBalance struct {
	Currency  string        `json:"currency"`
	Available numericString `json:"available"`
	Reserved  numericString `json:"reserved"`
}

// tickerEntry holds all fields from GET /api/v3/market/ticker.
// The endpoint returns a plain JSON array (no envelope) when sym is omitted.
type tickerEntry struct {
	Symbol        string        `json:"symbol"`
	Last          numericString `json:"last"`
	LowestAsk     numericString `json:"lowest_ask"`
	HighestBid    numericString `json:"highest_bid"`
	PercentChange numericString `json:"percent_change"`
	BaseVolume    numericString `json:"base_volume"`
	QuoteVolume   numericString `json:"quote_volume"`
	High24Hr      numericString `json:"high_24_hr"`
	Low24Hr       numericString `json:"low_24_hr"`
}

type depthResponse struct {
	Error  int `json:"error"`
	Result struct {
		Asks [][]float64 `json:"asks"`
		Bids [][]float64 `json:"bids"`
	} `json:"result"`
}

type symbolEntry struct {
	Symbol     string  `json:"symbol"`
	Name       string  `json:"name"`
	BaseAsset  string  `json:"base_asset"`
	QuoteAsset string  `json:"quote_asset"`
	MinQuote   float64 `json:"min_quote_size"`
	Status     string  `json:"status"`
}

type symbolsResponse struct {
	Error  int           `json:"error"`
	Result []symbolEntry `json:"result"`
}

// numericString handles JSON fields that may be either a quoted string or a bare number.
type numericString string

func (n *numericString) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*n = numericString(s)
		return nil
	}
	// bare number — store as string representation
	*n = numericString(string(b))
	return nil
}

func (n numericString) String() string { return string(n) }

// flexInt64 handles JSON fields that may be either a bare number or a quoted string containing a number.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return err
		}
		*f = flexInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = flexInt64(v)
	return nil
}

// bitkubOrder is the unified order shape of open-orders, order-history, place-bid and
// place-ask. Field names match Bitkub's compact API keys.
type bitkubOrder struct {
	ID  string        `json:"id"`
	Sym string        `json:"sym"`
	Sd  string        `json:"sd"`  // "buy" | "sell"
	Typ string        `json:"typ"` // "limit" | "market"
	Rat numericString `json:"rat"` // limit price
	Amt numericString `json:"amt"` // amount remaining (THB for buy, base for sell)
	Rec numericString `json:"rec"` // received (base for buy, THB for sell)
	Fee numericString `json:"fee"`
	Ts  flexInt64     `json:"ts"` // Unix milliseconds
	St  string        `json:"st"` // "open" | "filled" | "cancelled" (not in the place answers)
	Ci  string        `json:"ci"` // client_id
}

type bitkubFill struct {
	Amount    numericString `json:"amount"`
	Fee       numericString `json:"fee"`
	ID        string        `json:"id"`
	Rate      numericString `json:"rate"`
	Timestamp flexInt64     `json:"timestamp"`
}

// bitkubOpenOrder maps the my-open-orders endpoint response which uses full field names
// (unlike order-history/place-bid/place-ask which use compact 2-3 letter keys).
type bitkubOpenOrder struct {
	ID      string        `json:"id"`
	Side    string        `json:"side"`    // "buy" | "sell"
	Type    string        `json:"type"`    // "limit" | "market"
	Rate    numericString `json:"rate"`    // limit price
	Amount  numericString `json:"amount"`  // base amount
	Receive numericString `json:"receive"` // received
	Fee     numericString `json:"fee"`
	Credit  numericString `json:"credit"`
	Ts      flexInt64     `json:"ts"` // Unix milliseconds
}

type openOrdersResponse struct {
	Error  int               `json:"error"`
	Result []bitkubOpenOrder `json:"result"`
}

// bitkubHistoryOrder handles the my-order-history response which may use either
// compact field names (sd, typ, rat, amt, rec) or full names (side, type, rate, amount, receive).
type bitkubHistoryOrder struct {
	ID  string
	Sym string
	Sd  string
	Typ string
	Rat numericString
	Amt numericString
	Rec numericString
	Fee numericString
	Ts  flexInt64
	St  string
	Ci  string
}

func (o *bitkubHistoryOrder) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}

	getString := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				var s string
				if json.Unmarshal(v, &s) == nil {
					return s
				}
			}
		}
		return ""
	}

	getNumeric := func(keys ...string) numericString {
		for _, k := range keys {
			if v, ok := m[k]; ok {
				var n numericString
				if json.Unmarshal(v, &n) == nil && string(n) != "" && string(n) != "null" {
					return n
				}
			}
		}
		return ""
	}

	// txn_id is the trade-level ID; order_id is the order-level ID. Prefer txn_id.
	o.ID = getString("txn_id", "id", "order_id")
	o.Sym = getString("sym", "symbol")
	o.Sd = getString("sd", "side")
	o.Typ = getString("typ", "type")
	o.Rat = getNumeric("rat", "rate")
	// "amount" in the v3 order-history response is THB for buys, base for sells.
	// There is no "received" (rec) field; amount IS the spend/receive value.
	o.Amt = getNumeric("amt", "amount")
	o.Rec = getNumeric("rec", "receive") // absent in v3; stays empty
	o.Fee = getNumeric("fee")
	o.St = getString("st", "status")
	o.Ci = getString("ci", "client_id")
	if v, ok := m["ts"]; ok {
		_ = json.Unmarshal(v, &o.Ts)
	}
	return nil
}

type orderHistoryResponse struct {
	Error  int                  `json:"error"`
	Result []bitkubHistoryOrder `json:"result"`
}

type orderInfoResponse struct {
	Error  int             `json:"error"`
	Result bitkubOrderInfo `json:"result"`
}

type placeOrderResponse struct {
	Error  int         `json:"error"`
	Result bitkubOrder `json:"result"`
}

// placeRefusals are the error codes of a place order that Bitkub's official API
// documentation (rest-v3.md, "Error Codes") gives for a request it did not accept,
// as ccxt's error classes. A code that is not here leaves the outcome unknown: 9,
// 10, 16, 19, 20, 23, 24 and 90 report a failure that does not say the order was
// not made.
var placeRefusals = map[int]ccxt.ErrorType{
	1: "BadRequest",
	2: "AuthenticationError", 3: "AuthenticationError", 4: "AuthenticationError", 5: "AuthenticationError",
	6: "AuthenticationError", 7: "AuthenticationError", 8: "AuthenticationError",
	11: "BadSymbol",
	12: "InvalidOrder", 13: "InvalidOrder", 14: "InvalidOrder", 15: "InvalidOrder", 22: "InvalidOrder",
	17: "InsufficientFunds", 18: "InsufficientFunds",
	25: "OperationRejected", 30: "OperationRejected", 55: "OperationRejected", 61: "OperationRejected",
	52: "PermissionDenied",
	56: "AccountSuspended", 57: "AccountSuspended",
}

// placeError is the failure of a place order that Bitkub answered with a non-zero
// error code. A refusal carries a ccxt error, which is what the order placer reads.
func placeError(side string, code int) error {
	err := fmt.Errorf("bitkub: place %s error code %d", side, code)
	if typ, ok := placeRefusals[code]; ok {
		return fmt.Errorf("%w: %w", err, &ccxt.Error{Type: typ, Message: fmt.Sprintf("bitkub error code %d", code)})
	}
	return err
}

// ---- Internal fetch methods ----

// getSpotBalances fetches all spot balances from GET /api/v4/wallet/balances.
// No segment parameter: Bitkub refuses one, and the default holds THB and coins.
func (b *BitkubExchange) getSpotBalances(ctx context.Context) ([]exchanges.WalletBalance, error) {
	var resp walletBalancesResponse
	if err := b.privateGet(ctx, endpointBalances, nil, &resp); err != nil {
		return nil, fmt.Errorf("spot: %w", err)
	}
	if resp.Code != "0" {
		return nil, fmt.Errorf("spot: bitkub error code %q: %s", resp.Code, resp.Message)
	}

	// An empty account still lists its assets, so no list means no answer.
	if resp.Data == nil {
		return nil, fmt.Errorf("spot: bitkub returned no balance list")
	}

	var out []exchanges.WalletBalance
	for _, bal := range resp.Data {
		free, err := parseAmount(bal.Available)
		if err != nil {
			return nil, fmt.Errorf("spot: %s available: %w", bal.Currency, err)
		}
		locked, err := parseAmount(bal.Reserved)
		if err != nil {
			return nil, fmt.Errorf("spot: %s reserved: %w", bal.Currency, err)
		}
		if free == 0 && locked == 0 {
			continue
		}
		out = append(out, exchanges.WalletBalance{
			Balance:    exchanges.Balance{Asset: bal.Currency, Free: free, Locked: locked},
			WalletType: "spot",
		})
	}
	return out, nil
}

// parseAmount reads a balance amount. An absent or non-finite value is an error,
// not zero.
func parseAmount(n numericString) (float64, error) {
	v, err := strconv.ParseFloat(n.String(), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("unreadable amount %q", n)
	}
	return v, nil
}

// fetchRichTickers returns all tickers with full market data keyed by symbol (e.g. "BTC_THB").
func (b *BitkubExchange) fetchRichTickers(ctx context.Context) (map[string]tickerEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+endpointTicker, nil)
	if err != nil {
		return nil, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bitkub: ticker request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("bitkub: reading ticker response: %w", err)
	}

	var entries []tickerEntry
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("bitkub: parsing ticker response: %w", err)
	}

	out := make(map[string]tickerEntry, len(entries))
	for _, e := range entries {
		out[e.Symbol] = e
	}
	return out, nil
}

// fetchTickers returns a map of symbol → last price (used by FetchPrice).
func (b *BitkubExchange) fetchTickers(ctx context.Context) (map[string]float64, error) {
	rich, err := b.fetchRichTickers(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]float64, len(rich))
	for sym, e := range rich {
		last, err := strconv.ParseFloat(string(e.Last), 64)
		if err != nil {
			continue
		}
		out[sym] = last
	}
	return out, nil
}

// fetchDepth returns the order book for sym with the given number of levels per side.
func (b *BitkubExchange) fetchDepth(ctx context.Context, sym string, limit int) (depthResponse, error) {
	params := url.Values{}
	params.Set("sym", strings.ToLower(sym))
	params.Set("lmt", strconv.Itoa(limit))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		baseURL+endpointDepth+"?"+params.Encode(), nil)
	if err != nil {
		return depthResponse{}, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return depthResponse{}, fmt.Errorf("bitkub: depth request failed: %w", err)
	}
	defer resp.Body.Close()

	var out depthResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return depthResponse{}, fmt.Errorf("bitkub: parsing depth response: %w", err)
	}
	return out, nil
}

// fetchSymbols returns all listed trading pairs.
func (b *BitkubExchange) fetchSymbols(ctx context.Context) ([]symbolEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+endpointSymbols, nil)
	if err != nil {
		return nil, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("bitkub: symbols request failed: %w", err)
	}
	defer resp.Body.Close()

	var out symbolsResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("bitkub: parsing symbols response: %w", err)
	}
	if out.Error != 0 {
		return nil, fmt.Errorf("bitkub: symbols error code %d", out.Error)
	}
	return out.Result, nil
}

// fetchMyOpenOrders returns all open orders for the given symbol (authenticated).
// The my-open-orders endpoint uses full field names (side/type/rate/amount/receive)
// unlike other order endpoints which use compact names (sd/typ/rat/amt/rec).
func (b *BitkubExchange) fetchMyOpenOrders(ctx context.Context, sym string) ([]bitkubOrder, error) {
	params := map[string]string{"sym": strings.ToLower(sym)}
	var resp openOrdersResponse
	if err := b.privateGet(ctx, endpointMyOpenOrders, params, &resp); err != nil {
		return nil, fmt.Errorf("bitkub: open orders: %w", err)
	}
	if resp.Error != 0 {
		return nil, fmt.Errorf("bitkub: open orders error code %d", resp.Error)
	}
	// Convert full-name fields to the unified bitkubOrder shape.
	out := make([]bitkubOrder, len(resp.Result))
	for i, o := range resp.Result {
		out[i] = bitkubOrder{
			ID:  o.ID,
			Sym: sym,
			Sd:  o.Side,
			Typ: o.Type,
			Rat: o.Rate,
			Amt: o.Amount,
			Rec: o.Receive,
			Fee: o.Fee,
			Ts:  o.Ts,
			St:  "open",
		}
	}
	return out, nil
}

// fetchOrderHistory returns filled/cancelled orders for the given symbol (authenticated).
// page is 1-based; limit defaults to 20 if ≤0.
func (b *BitkubExchange) fetchOrderHistory(ctx context.Context, sym string, page, limit int) ([]bitkubOrder, error) {
	if limit <= 0 {
		limit = 20
	}
	params := map[string]string{
		"sym": strings.ToLower(sym),
		"p":   strconv.Itoa(page),
		"lmt": strconv.Itoa(limit),
	}
	var resp orderHistoryResponse
	if err := b.privateGet(ctx, endpointOrderHistory, params, &resp); err != nil {
		return nil, fmt.Errorf("bitkub: order history: %w", err)
	}
	if resp.Error != 0 {
		return nil, fmt.Errorf("bitkub: order history error code %d", resp.Error)
	}
	out := make([]bitkubOrder, len(resp.Result))
	for i, h := range resp.Result {
		resSym := h.Sym
		if resSym == "" {
			resSym = sym // fallback to request symbol if API omits it
		}
		out[i] = bitkubOrder{
			ID:  h.ID,
			Sym: resSym,
			Sd:  h.Sd,
			Typ: h.Typ,
			Rat: h.Rat,
			Amt: h.Amt,
			Rec: h.Rec,
			Fee: h.Fee,
			Ts:  h.Ts,
			St:  h.St,
			Ci:  h.Ci,
		}
	}
	return out, nil
}

// fetchOrderInfo returns details for a single order (authenticated). An answer that
// is not about the order asked for is an error.
func (b *BitkubExchange) fetchOrderInfo(ctx context.Context, sym, id, side string) (bitkubOrderInfo, error) {
	params := map[string]string{
		"sym": strings.ToLower(sym),
		"id":  id,
		"sd":  side,
	}
	var resp orderInfoResponse
	if err := b.privateGet(ctx, endpointOrderInfo, params, &resp); err != nil {
		return bitkubOrderInfo{}, fmt.Errorf("bitkub: order info: %w", err)
	}
	if resp.Error != 0 {
		return bitkubOrderInfo{}, fmt.Errorf("bitkub: order info error code %d", resp.Error)
	}
	if got := resp.Result.ID.String(); got != id {
		return bitkubOrderInfo{}, fmt.Errorf("bitkub: order info answered for order %q, not %q", got, id)
	}
	return resp.Result, nil
}

// bitkubFloat formats a float for Bitkub: fixed-point, no trailing zeros, no scientific notation.
// Bitkub rejects values with trailing zeros (e.g. 1000.00) or scientific notation.
func bitkubFloat(f float64) json.Number {
	return json.Number(strconv.FormatFloat(f, 'f', -1, 64))
}

// placeBid submits a buy order. amt is in THB (quote currency), rat is the price.
// For market orders pass rat=0.
func (b *BitkubExchange) placeBid(ctx context.Context, sym string, amt, rat float64, orderType string) (bitkubOrder, error) {
	payload := map[string]interface{}{
		"sym": strings.ToLower(sym),
		"amt": bitkubFloat(amt),
		"rat": bitkubFloat(rat),
		"typ": orderType,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return bitkubOrder{}, err
	}
	var resp placeOrderResponse
	if err := b.privatePost(ctx, endpointPlaceBid, body, &resp); err != nil {
		return bitkubOrder{}, fmt.Errorf("bitkub: place bid: %w", err)
	}
	if resp.Error != 0 {
		return bitkubOrder{}, placeError("bid", resp.Error)
	}
	resp.Result.Sd = "buy"
	resp.Result.Sym = sym
	b.rememberSide(sym, resp.Result.ID, "buy")
	return resp.Result, nil
}

// placeAsk submits a sell order. amt is in base currency (e.g. BTC), rat is the price in THB.
// For market orders pass rat=0.
func (b *BitkubExchange) placeAsk(ctx context.Context, sym string, amt, rat float64, orderType string) (bitkubOrder, error) {
	payload := map[string]interface{}{
		"sym": strings.ToLower(sym),
		"amt": bitkubFloat(amt),
		"rat": bitkubFloat(rat),
		"typ": orderType,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return bitkubOrder{}, err
	}
	var resp placeOrderResponse
	if err := b.privatePost(ctx, endpointPlaceAsk, body, &resp); err != nil {
		return bitkubOrder{}, fmt.Errorf("bitkub: place ask: %w", err)
	}
	if resp.Error != 0 {
		return bitkubOrder{}, placeError("ask", resp.Error)
	}
	resp.Result.Sd = "sell"
	resp.Result.Sym = sym
	b.rememberSide(sym, resp.Result.ID, "sell")
	return resp.Result, nil
}

// cancelBitkubOrder cancels an open order. side must be "buy" or "sell".
func (b *BitkubExchange) cancelBitkubOrder(ctx context.Context, sym, id, side string) error {
	payload := map[string]interface{}{
		"sym": strings.ToLower(sym),
		"id":  id,
		"sd":  side,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var resp struct {
		Error int `json:"error"`
	}
	if err := b.privatePost(ctx, endpointCancelOrder, body, &resp); err != nil {
		return fmt.Errorf("bitkub: cancel order: %w", err)
	}
	if resp.Error != 0 {
		return fmt.Errorf("bitkub: cancel order error code %d", resp.Error)
	}
	return nil
}

// orderToCCXT converts a Bitkub order to a ccxt.Order.
// Bitkub amount semantics differ by side:
//   - buy: amt = THB remaining, rec = base received → base_amount ≈ rec + amt/rat
//   - sell: amt = base remaining, rec = THB received → base_amount ≈ amt + rec/rat
func (b *BitkubExchange) orderToCCXT(o bitkubOrder) ccxt.Order {
	id := o.ID
	sym := strings.ReplaceAll(strings.ToUpper(o.Sym), "_", "/")
	side := o.Sd
	typ := o.Typ

	rat, _ := strconv.ParseFloat(string(o.Rat), 64)
	amt, _ := strconv.ParseFloat(string(o.Amt), 64)
	rec, _ := strconv.ParseFloat(string(o.Rec), 64)
	feeAmt, _ := strconv.ParseFloat(string(o.Fee), 64)

	tsMs := int64(o.Ts) // already Unix milliseconds

	var amount, filled float64
	if side == "buy" {
		// amt = THB remaining, rec = base received
		if rat > 0 {
			amount = rec + amt/rat
		} else {
			amount = rec
		}
		filled = rec
	} else {
		// amt = base remaining, rec = THB received
		if rat > 0 {
			amount = amt + rec/rat
		} else {
			amount = amt
		}
		filled = amount - amt
		if filled < 0 {
			filled = 0
		}
	}

	remaining := amount - filled
	if remaining < 0 {
		remaining = 0
	}

	status := o.St
	switch status {
	case "filled":
		status = "closed"
	case "cancelled":
		status = "canceled"
	case "":
		if filled > 0 && remaining < 1e-10 {
			status = "closed"
		} else {
			status = "open"
		}
	}

	return ccxt.Order{
		Id:        &id,
		Symbol:    &sym,
		Type:      &typ,
		Side:      &side,
		Price:     &rat,
		Amount:    &amount,
		Filled:    &filled,
		Remaining: &remaining,
		Status:    &status,
		Timestamp: &tsMs,
		Fee:       ccxt.Fee{Cost: &feeAmt},
		Info: map[string]interface{}{
			"id": o.ID, "sym": o.Sym, "sd": o.Sd, "typ": o.Typ,
			"rat": o.Rat, "amt": o.Amt, "rec": o.Rec, "fee": o.Fee,
			"ts": o.Ts, "st": o.St, "ci": o.Ci,
		},
	}
}

// tvHistoryResponse is the response from GET /tradingview/history.
// All arrays are parallel and indexed by bar position.
type tvHistoryResponse struct {
	Status string    `json:"s"` // "ok" or "no_data"
	T      []int64   `json:"t"` // Unix seconds
	O      []float64 `json:"o"`
	H      []float64 `json:"h"`
	L      []float64 `json:"l"`
	C      []float64 `json:"c"`
	V      []float64 `json:"v"`
}

// tvResolution maps a CCXT-style timeframe string to a Bitkub TradingView resolution.
var tvResolution = map[string]string{
	"1m": "1", "3m": "3", "5m": "5", "15m": "15", "30m": "30",
	"1h": "60", "2h": "120", "4h": "240", "6h": "360", "12h": "720",
	"1d": "1D", "1w": "1W", "1M": "1M",
}

// tvTimeframeSeconds maps CCXT timeframe to its duration in seconds (for computing `from`).
var tvTimeframeSeconds = map[string]int64{
	"1m": 60, "3m": 180, "5m": 300, "15m": 900, "30m": 1800,
	"1h": 3600, "2h": 7200, "4h": 14400, "6h": 21600, "12h": 43200,
	"1d": 86400, "1w": 604800, "1M": 2592000,
}

// fetchTradingViewHistory fetches OHLCV bars via the public TradingView endpoint.
func (b *BitkubExchange) fetchTradingViewHistory(ctx context.Context, symbol, timeframe string, since *int64, limit int) (tvHistoryResponse, error) {
	res, ok := tvResolution[timeframe]
	if !ok {
		res = "60" // default to 1h
	}
	tfSecs, ok := tvTimeframeSeconds[timeframe]
	if !ok {
		tfSecs = 3600
	}
	if limit <= 0 {
		limit = 100
	}

	now := time.Now().Unix()
	var from int64
	if since != nil {
		from = *since / 1000 // ms → s
	} else {
		from = now - int64(limit)*tfSecs
		// For thinly-traded pairs, a limit×timeframe window may return far fewer bars
		// than requested (e.g. TON/THB averages one 5m candle per hour).
		// Always look back at least 7 days so sparse pairs accumulate enough bars.
		minFrom := now - 7*86400
		if from > minFrom {
			from = minFrom
		}
	}

	params := url.Values{}
	params.Set("symbol", normalizeSymbol(symbol))
	params.Set("resolution", res)
	params.Set("from", strconv.FormatInt(from, 10))
	params.Set("to", strconv.FormatInt(now, 10))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		baseURL+endpointTVHistory+"?"+params.Encode(), nil)
	if err != nil {
		return tvHistoryResponse{}, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return tvHistoryResponse{}, fmt.Errorf("bitkub: tradingview history request failed: %w", err)
	}
	defer resp.Body.Close()

	var out tvHistoryResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return tvHistoryResponse{}, fmt.Errorf("bitkub: parsing tradingview history: %w", err)
	}
	return out, nil
}

// ---- HTTP helpers ----

// privateGet sends a signed GET request with query parameters to a private Bitkub endpoint.
func (b *BitkubExchange) privateGet(ctx context.Context, path string, params map[string]string, out interface{}) error {
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)

	q := url.Values{}
	for k, v := range params {
		q.Set(k, v)
	}
	queryString := q.Encode()
	// Bitkub v3: signature payload for GET is ts+METHOD+path+"?"+queryString
	sigPath := path
	if queryString != "" {
		sigPath = path + "?" + queryString
	}
	sig := b.sign(ts, http.MethodGet, sigPath, "")

	urlStr := baseURL + path
	if queryString != "" {
		urlStr += "?" + queryString
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-BTK-APIKEY", b.apiKey)
	req.Header.Set("X-BTK-TIMESTAMP", ts)
	req.Header.Set("X-BTK-SIGN", sig)

	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBody))
	}
	return json.Unmarshal(respBody, out)
}

// privatePost sends a signed POST request to a private Bitkub endpoint.
// body may be nil for requests with no payload.
func (b *BitkubExchange) privatePost(ctx context.Context, path string, body []byte, out interface{}) error {
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)

	bodyStr := ""
	if len(body) > 0 {
		bodyStr = string(body)
	}

	sig := b.sign(ts, http.MethodPost, path, bodyStr)

	var reqBody io.Reader
	if len(body) > 0 {
		reqBody = strings.NewReader(bodyStr)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, reqBody)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-BTK-APIKEY", b.apiKey)
	req.Header.Set("X-BTK-TIMESTAMP", ts)
	req.Header.Set("X-BTK-SIGN", sig)

	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(respBody))
	}

	return json.Unmarshal(respBody, out)
}

// sign computes the HMAC-SHA256 signature for a Bitkub API request.
// Payload: timestamp + METHOD + path + body
func (b *BitkubExchange) sign(timestamp, method, path, body string) string {
	payload := timestamp + method + path + body
	mac := hmac.New(sha256.New, []byte(b.apiSecret))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}
