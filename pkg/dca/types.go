package dca

import "time"

// Trigger defines an indicator-based condition that must be true for an order to be placed.
// When Trigger is nil the plan executes unconditionally on its cron schedule.
type Trigger struct {
	// Symbol is the market whose candles the condition is about, on the plan's
	// provider and account. "" is the plan's own symbol; see Plan.ConditionSymbol.
	Symbol     string          `json:"symbol,omitempty"`
	Timeframe  string          `json:"timeframe"`
	Lookback   int             `json:"lookback,omitempty"` // OHLCV bars to fetch; default 200, min 30, max 1000
	Indicators []IndicatorSpec `json:"indicators,omitempty"`
	Expression string          `json:"expression"` // boolean expression referencing indicator aliases and bar vars
}

// IndicatorSpec declares a named indicator instance with its parameters.
type IndicatorSpec struct {
	Alias  string         `json:"alias"`  // variable name used in Expression, e.g. "rsi14"
	Kind   string         `json:"kind"`   // "rsi" | "sma" | "ema" | "macd" | "bb" | "atr" | "stoch" | "vwap"
	Params map[string]any `json:"params"` // kind-specific params; see indicators.go
}

// Plan represents a DCA (Dollar Cost Averaging) plan configuration.
type Plan struct {
	ID             int64
	Name           string
	Provider       string
	Account        string
	Symbol         string
	AmountPerOrder float64 // amount per execution; unit depends on AmountUnit
	AmountUnit     string  // "quote" (default) or "base"; see Order Sizing in the DCA skill
	FrequencyExpr  string  // cron expression: "0 9 * * 1" = every Monday at 9am
	Timezone       string
	CronJobID      string     // ID of the associated cron service job
	StartDate      time.Time
	EndDate        *time.Time // nil = ongoing
	Enabled        bool
	TotalInvested  float64 // cumulative quote spent across all executions
	TotalQuantity  float64 // cumulative base asset acquired/sold
	AvgCost        float64 // volume-weighted average purchase price

	// Extended fields
	Side             string   // "buy" (default) | "sell"
	Trigger          *Trigger // nil = schedule-based (unconditional)
	MaxExecPerPeriod int      // 0 = unlimited
	ExecPeriod       string   // "hour" | "day" | "week" | "" (no guardrail)
	NotifyChannel    string   // channel to route cron results to
	NotifyChatID     string   // chatID / user ID to route cron results to

	MaxTotalExec int    // most executions over the plan's life; 0 = no cap
	Done         int    // read-only: executions taken from the cap
	FailStreak   int    // read-only: refused orders in a row
	OffNotice    string // read-only: why failures turned the plan off, not yet told

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Finished reports whether a capped plan has no execution left.
func (p *Plan) Finished() bool { return p.MaxTotalExec > 0 && p.Done >= p.MaxTotalExec }

// ConditionSymbol is the market the plan's condition is judged on. The order is
// always placed on Symbol.
func (p *Plan) ConditionSymbol() string {
	if p.Trigger != nil && p.Trigger.Symbol != "" {
		return p.Trigger.Symbol
	}
	return p.Symbol
}

// ClosedBarsOnly reports whether the plan's condition is judged on closed bars
// only: a capped plan with a condition.
func (p *Plan) ClosedBarsOnly() bool { return p.MaxTotalExec > 0 && p.Trigger != nil }

// Execution records a single DCA order that was placed by the scheduler.
type Execution struct {
	ID             int64
	PlanID         int64
	ExecutedAt     time.Time
	Symbol         string
	Provider       string
	Account        string
	OrderID        string
	AmountQuote    float64 // quote currency spent (buy) or received (sell)
	FilledPrice    float64 // execution price
	FilledQuantity float64 // base asset amount
	FeeQuote       float64 // fee in quote currency
	Status         string  // "completed" | "failed" | "skipped" | "pending" (order not fully filled) | "unknown" (fill unconfirmed)
	ErrorMsg       string  // failure reason, or the gate that produced a "skipped" row
	Side           string  // "buy" (default) | "sell"
	CreatedAt      time.Time

	// The claim this run took, settled in the transaction that writes the row.
	// ReleaseClaim says that no order exists; ClaimFailure, set with it, says the
	// order was refused. TurnedOff is set by the store when that refusal was the
	// last one allowed.
	ClaimID      int64
	ReleaseClaim bool
	ClaimFailure string
	TurnedOff    bool
	// Receipt, on a claim that is kept or a run without one, is what the owner is
	// still to be sent.
	Receipt *Receipt
}

// PaperSkipReason is the error_msg of the "skipped" row a paper-mode run
// leaves behind. It doubles as the marker CountExecutionsInPeriodAt matches
// when it is asked to count paper runs toward the per-period cap, so existing
// rows depend on it staying exactly as written.
const PaperSkipReason = "paper mode: simulated, no order placed"

// StatsDelta is the change one filled order makes to its plan's cumulative
// totals. AmountQuote is the quote value of the fill (cost for a buy, proceeds
// for a sell) and Quantity the base quantity filled; both are non-negative.
//
// A buy adds both and recomputes the average cost. A sell removes Quantity and
// AvgCost x Quantity of invested capital (neither goes below zero) and leaves
// the average cost alone, so the remaining holding keeps the cost it was
// bought at.
type StatsDelta struct {
	Side        string // "buy" (default) | "sell"
	AmountQuote float64
	Quantity    float64
}

// DCASummary holds PnL and aggregate statistics for a plan.
type DCASummary struct {
	PlanID           int64
	TotalInvested    float64
	TotalQuantity    float64
	AvgCost          float64
	CurrentPrice     float64
	CurrentValue     float64 // total_quantity * current_price
	UnrealizedPnL    float64 // current_value - total_invested
	UnrealizedPnLPct float64 // unrealized_pnl / total_invested * 100
	ExecutionCount   int
	LastExecutionAt  *time.Time
}

// QueryFilter controls which plans or executions are returned.
type QueryFilter struct {
	PlanID  *int64
	Enabled *bool
	Since   *time.Time
	Until   *time.Time
	Limit   int
	Offset  int
}
