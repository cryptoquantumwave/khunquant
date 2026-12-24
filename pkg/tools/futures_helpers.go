package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// futuresSequenceTimeout bounds a multi-call futures sequence (entry plus protection,
// cancel plus replace, cancel plus flatten) once it has begun. The sequence runs
// detached from the caller's cancellation, so this is its only deadline.
const futuresSequenceTimeout = 60 * time.Second

// beginFuturesSequence marks the point of no return of a multi-call futures tool: the
// first mutating exchange call is about to be made.
//
// A turn can be cancelled at any moment (the cognition scheduler's turn deadline, a
// config reload draining jobs). Cancelling between the entry and its stop-loss would
// leave a leveraged position with no stop, and cancelling inside a mutating HTTP call
// leaves its outcome unknown. So the caller's ctx is consulted exactly once, here:
//
//   - already cancelled: the returned result refuses cleanly and nothing has been
//     placed (the caller must return it);
//   - otherwise: the returned context is detached from cancellation
//     (context.WithoutCancel keeps the caller's values, e.g. origin and turn id) and
//     bounded by futuresSequenceTimeout. The caller must use it for every remaining
//     call of the sequence, and call the returned cancel func when done.
func beginFuturesSequence(ctx context.Context, tool, providerID string) (context.Context, context.CancelFunc, *ToolResult) {
	if err := ctx.Err(); err != nil {
		return nil, nil, ErrorResult(fmt.Sprintf(
			"%s refused: the request was cancelled before any order was sent to %s (%v). Nothing was changed on the exchange; re-run it if you still want it.",
			tool, providerID, err)).WithError(err)
	}
	seqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), futuresSequenceTimeout)
	return seqCtx, cancel, nil
}

// mergeOrderFillData merges fill and fee data from a CreateOrder response and a
// subsequent FetchOrder response into a single ccxt.Order for leg recording.
//
// Motivation: OKX CreateOrder returns only an order ID; Filled/Average/Cost and
// Fee arrive only in the FetchOrder response. Binance CreateOrder (FULL response)
// carries fill data and commission in fills[]; the subsequent FetchOrder
// (GET /api/v3/order or GET /fapi/v1/order) does NOT return commission — so
// unconditionally overwriting with the fetched order discards the only fee source
// on Binance. This helper merges both objects so neither source is lost.
//
// Rules:
//   - Fill fields (Filled, Average, Cost, Status): prefer fetched when populated.
//   - Fee.Cost: keep whichever is non-nil. When both are populated, prefer fetched
//     (OKX: fetched reflects actual post-fill fee). When only create has fee
//     (Binance FULL response), it is preserved.
func mergeOrderFillData(create, fetched ccxt.Order) ccxt.Order {
	out := create // start from create; preserves order ID, side, and all other fields
	if fetched.Filled != nil && *fetched.Filled > 0 {
		out.Filled = fetched.Filled
	}
	if fetched.Average != nil && *fetched.Average > 0 {
		out.Average = fetched.Average
	}
	if fetched.Cost != nil && *fetched.Cost > 0 {
		out.Cost = fetched.Cost
	}
	if fetched.Status != nil {
		out.Status = fetched.Status
	}
	// Fee: prefer fetched when it carries data (OKX); else keep create's fee (Binance).
	if fetched.Fee.Cost != nil {
		out.Fee = fetched.Fee
	}
	return out
}

// spotFeeCostUSDT returns a positive USDT fee amount from a ccxt.Order for a spot leg.
// The conversion is side-dependent because exchanges charge spot fees in different
// currencies depending on order direction:
//
//	buy  — fee deducted from received base tokens; Fee.Cost is in base currency
//	       → multiply by fillPrice to get USDT
//	sell — fee deducted from received quote (USDT); Fee.Cost is already in USDT
//	       → no conversion needed
//
// Returns 0 when the order carries no fee data or fillPrice is zero.
// Callers should negate the result before storing (fees are costs; stored negative).
func spotFeeCostUSDT(order ccxt.Order, side string, fillPrice float64) float64 {
	if order.Fee.Cost == nil || *order.Fee.Cost <= 0 {
		return 0
	}
	// A fee the exchange says it took in the quote currency is already that much.
	if cur := order.Fee.Currency; cur != nil && order.Symbol != nil {
		if _, quote, ok := strings.Cut(*order.Symbol, "/"); ok && strings.EqualFold(*cur, quote) {
			if exchanges.USDLike(quote) {
				return *order.Fee.Cost
			}
			return 0
		}
	}
	if strings.EqualFold(side, "buy") {
		if fillPrice <= 0 {
			return 0
		}
		return *order.Fee.Cost * fillPrice // base token fee → USDT
	}
	return *order.Fee.Cost // sell: fee already in USDT
}

// futuresContractSize returns the base-currency size of one contract for the
// market, falling back to 1 when the exchange reports none or a non-positive value.
func futuresContractSize(m ccxt.MarketInterface) float64 {
	if m.ContractSize != nil && *m.ContractSize > 0 {
		return *m.ContractSize
	}
	return 1.0
}

// estimateFuturesNotional returns (notional, source, error). amount is a CONTRACT
// count, so notional = amount * contractSize * price, computed by
// positionNotionalUSD (a non-positive contractSize is treated as 1).
// Priority: explicit price → FetchFuturesMarkPrice → FetchFuturesFundingRate.MarkPrice.
// source is "explicit", "mark", or "funding_mark".
func estimateFuturesNotional(ctx context.Context, fp broker.FuturesProvider, symbol string, amount, contractSize float64, price *float64) (float64, string, error) {
	// positionNotionalUSD returns 0 for non-finite input; a zero value must not
	// read as "under the cap", so it is an error here.
	value := func(px float64, source string) (float64, string, error) {
		n := positionNotionalUSD(amount, contractSize, px)
		if n <= 0 {
			return 0, "", fmt.Errorf("cannot value %v contracts of %s at %v: non-finite or non-positive input", amount, symbol, px)
		}
		return n, source, nil
	}
	if price != nil && *price > 0 {
		// A limit order is valued at max(limit, mark), like a spot one (HYP-1): a limit
		// far below the mark is marketable and fills near the market, so valuing it at
		// its own limit would let it past max_order_value_usd. With no mark to compare
		// against, the order cannot be valued: an error, never the limit's lower figure.
		ref, ok := futuresMarkReference(ctx, fp, symbol)
		if !ok {
			return 0, "", fmt.Errorf("cannot value a limit order on %s: its mark price is unavailable to compare with the limit", symbol)
		}
		if ref > *price {
			return value(ref, "mark")
		}
		return value(*price, "explicit")
	}
	if mark, err := fp.FetchFuturesMarkPrice(ctx, symbol); err == nil && mark > 0 {
		return value(mark, "mark")
	}
	if rate, err := fp.FetchFuturesFundingRate(ctx, symbol); err == nil && rate.MarkPrice != nil && *rate.MarkPrice > 0 {
		return value(*rate.MarkPrice, "funding_mark")
	}
	return 0, "", fmt.Errorf("cannot estimate notional for %s: mark price and funding rate unavailable", symbol)
}

// futuresMarkReference is the market reference of a futures symbol: the mark price,
// else the funding rate's mark.
func futuresMarkReference(ctx context.Context, fp broker.FuturesProvider, symbol string) (float64, bool) {
	if mark, err := fp.FetchFuturesMarkPrice(ctx, symbol); err == nil && mark > 0 {
		return mark, true
	}
	if rate, err := fp.FetchFuturesFundingRate(ctx, symbol); err == nil && rate.MarkPrice != nil && *rate.MarkPrice > 0 {
		return *rate.MarkPrice, true
	}
	return 0, false
}

// validateActiveSwapMarket loads futures markets and validates the symbol is
// an active, linear perpetual swap. Also enforces per-market leverage ceiling.
func validateActiveSwapMarket(ctx context.Context, fp broker.FuturesProvider, symbol string, leverage int64) (ccxt.MarketInterface, error) {
	markets, err := fp.LoadFuturesMarkets(ctx)
	if err != nil {
		return ccxt.MarketInterface{}, fmt.Errorf("cannot load futures markets: %w", err)
	}
	m, ok := markets[symbol]
	if !ok {
		return ccxt.MarketInterface{}, fmt.Errorf("symbol %q not found in futures market catalogue", symbol)
	}
	if m.Active != nil && !*m.Active {
		return ccxt.MarketInterface{}, fmt.Errorf("symbol %q is not active", symbol)
	}
	if !m.Swap {
		t := "unknown"
		if m.Type != nil {
			t = *m.Type
		}
		return ccxt.MarketInterface{}, fmt.Errorf("symbol %q is not a perpetual swap (type=%s); use a CCXT contract symbol e.g. BTC/USDT:USDT", symbol, t)
	}
	if leverage > 0 && m.Limits.Leverage.Max != nil {
		maxLev := int64(*m.Limits.Leverage.Max)
		if maxLev > 0 && leverage > maxLev {
			return ccxt.MarketInterface{}, fmt.Errorf("leverage %d exceeds market maximum %d for %s", leverage, maxLev, symbol)
		}
	}
	return m, nil
}

// contractsFromNotional converts a USD notional value to the number of contracts
// for a given market. Returns the contract count rounded DOWN to the market's
// minimum amount step. contractSize is the base-currency value per contract
// (e.g. 0.01 BTC/contract for BTC/USDT:USDT on OKX).
//
// Rounding down (under-hedge) is intentional for delta-neutral strategies:
// a small long residual on the spot side is safer than a small short residual,
// because spot losses are bounded at 100% while a naked short is not.
func contractsFromNotional(notionalUSD, markPrice, contractSize, minAmount float64) (float64, error) {
	if markPrice <= 0 {
		return 0, fmt.Errorf("mark price must be positive")
	}
	if contractSize <= 0 {
		contractSize = 1 // fall back: treat 1 unit = 1 contract
	}
	usdPerContract := contractSize * markPrice
	contracts := notionalUSD / usdPerContract
	if minAmount <= 0 {
		minAmount = 1
	}
	// Round DOWN to nearest step of minAmount (under-hedge: prefer long residual)
	steps := math.Floor(contracts / minAmount)
	rounded := steps * minAmount
	return rounded, nil
}

// positionNotionalUSD returns the USD notional of a futures position given its
// contract count, the base-currency size of one contract and the mark price. The
// arithmetic lives in broker.PositionNotionalUSD, where the perception sources
// share it; see there for the rules (a position's Contracts is a contract count,
// a missing size is treated as 1, non-finite input is 0).
func positionNotionalUSD(contracts, contractSize, markPrice float64) float64 {
	return broker.PositionNotionalUSD(contracts, contractSize, markPrice)
}

// positionContractSizeResolver finds the contract size of futures positions: the
// position's own ContractSize when present and positive, otherwise the market's. The
// market catalogue is loaded at most once, and only if some position needs it. It
// wraps broker.ContractSizeResolver, which the perception sources share.
type positionContractSizeResolver struct {
	fp broker.FuturesProvider
	r  *broker.ContractSizeResolver
}

// size returns (contractSize, true) when it can be determined, else (0, false).
// symbol is the CCXT market symbol used for the catalogue lookup.
func (r *positionContractSizeResolver) size(ctx context.Context, p ccxt.Position, symbol string) (float64, bool) {
	if r.r == nil {
		r.r = broker.NewContractSizeResolver(r.fp)
	}
	return r.r.Size(ctx, p, symbol)
}

// verifyFuturesFill re-fetches a futures order to detect partial fills.
// Returns (filled, status, isPartial, err).
func verifyFuturesFill(ctx context.Context, fp broker.FuturesProvider, id, symbol string, requestedAmount float64) (float64, string, bool, error) {
	order, err := fp.FetchFuturesOrder(ctx, id, symbol)
	if err != nil {
		return 0, "", false, fmt.Errorf("fill verification: %w", err)
	}
	var filled float64
	if order.Filled != nil {
		filled = *order.Filled
	}
	status := "unknown"
	if order.Status != nil {
		status = *order.Status
	}
	partial := filled > 0 && requestedAmount > 0 && math.Abs(filled-requestedAmount)/requestedAmount > 1e-6
	return filled, status, partial, nil
}

// recordRealisedLoss feeds the daily loss limit (C-4) from a closing order.
//
// ccxt.Position also carries RealizedPnl, but no adapter in this repository
// populates or reads it: its value is whatever ccxt's generic parser happened to
// fill, and where non-nil its meaning varies by exchange (cumulative-since-open
// on some, per-close on others). The honest source is the position's
// UnrealizedPnl captured immediately before the close, prorated by how much of
// the position actually filled.
//
// positionContracts must be the size of the POSITION the snapshot describes,
// not the amount requested. Reducing 10% of a position and dividing by the
// requested amount would record the entire position's loss.
//
// Only losses are recorded; gains do not offset the limit, matching
// DailyLossTracker.RecordLoss.
func recordRealisedLoss(symbol string, pnlBeforeClose *float64, filled, requested, positionContracts float64, verifyErr error) {
	if pnlBeforeClose == nil {
		return
	}
	pnl := *pnlBeforeClose
	if math.IsNaN(pnl) || math.IsInf(pnl, 0) || pnl >= 0 {
		return
	}
	loss := -pnl

	switch {
	case verifyErr != nil:
		// The fill could not be verified, so filled is 0 and prorating by it
		// would silently record nothing. A safety control must not under-count
		// when its input is missing, but it must not wildly over-count either:
		// assume the requested amount filled. For a full close that is the whole
		// position; for a partial reduce it is the reduce amount, where charging
		// the whole position's loss would over-record by 1/fraction.
		if requested > 0 && positionContracts > 0 {
			fraction := requested / positionContracts
			if fraction > 1 {
				fraction = 1
			}
			loss *= fraction
		}
		logger.WarnCF("tools", "Could not verify the closing fill; recording the requested amount's loss against the daily limit",
			map[string]any{"symbol": symbol, "loss_usd": loss, "error": verifyErr.Error()})
	case filled <= 0 || positionContracts <= 0:
		return
	default:
		fraction := filled / positionContracts
		if fraction > 1 {
			fraction = 1
		}
		loss *= fraction
	}

	if loss > 0 && !math.IsNaN(loss) && !math.IsInf(loss, 0) {
		broker.GlobalLossTracker.RecordLoss(loss)
	}
}

// marginHealthFromPosition computes margin health from a ccxt.Position.
// Returns (liquidationDistancePct, marginRatioPct, label).
// label: "safe" (dist>20%), "warn" (dist>5%), "critical" (dist<=5%), or "unknown".
func marginHealthFromPosition(p ccxt.Position) (distPct, marginRatioPct float64, label string) {
	if p.MarkPrice != nil && p.LiquidationPrice != nil && *p.MarkPrice > 0 {
		dist := math.Abs(*p.MarkPrice-*p.LiquidationPrice) / *p.MarkPrice * 100
		distPct = dist
		switch {
		case dist > 20:
			label = "safe"
		case dist > 5:
			label = "warn"
		default:
			label = "critical"
		}
	}
	if p.MarginRatio != nil && label == "" {
		marginRatioPct = *p.MarginRatio * 100
		switch {
		case marginRatioPct < 50:
			label = "safe"
		case marginRatioPct < 80:
			label = "warn"
		default:
			label = "critical"
		}
	} else if p.MarginRatio != nil {
		marginRatioPct = *p.MarginRatio * 100
	}
	if label == "" {
		label = "unknown"
	}
	return
}
