package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/orderfeed"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// dcaPersistMaxAttempts is how many times a DCA row is written before giving up.
const dcaPersistMaxAttempts = 3

var (
	// dcaPersistBackoff is the pause between write attempts (tests set it to 0).
	dcaPersistBackoff = 100 * time.Millisecond

	// dcaNow is the clock behind row timestamps, expiry and the period cap.
	dcaNow = time.Now

	// dcaSaveExecutionTx is the single write path for DCA rows, as a seam so a
	// test can make persistence fail after an order was placed.
	dcaSaveExecutionTx = func(ctx context.Context, s *dca.Store, exec *dca.Execution, d *dca.StatsDelta) (int64, error) {
		return s.SaveExecutionTx(ctx, exec, d)
	}

	// dcaSleep waits between order read-back attempts (tests replace it so they
	// do not block for real seconds).
	dcaSleep = sleepCtx
)

// Read-back policy applied when CreateOrder's response does not already show a
// completed fill: re-fetch the order up to dcaReadBackTries times, waiting
// dcaReadBackDelay between attempts.
const (
	dcaReadBackTries = 3
	dcaReadBackDelay = time.Second
)

// Execution statuses written by this tool. "completed", "failed" and "skipped"
// predate the read-back; "pending" and "unknown" mean an order may exist on the
// exchange that has not (fully) filled, or whose fill could not be confirmed.
// Both count toward the per-period cap (dca.Store.CountExecutionsInPeriodAt).
const (
	dcaStatusCompleted = "completed"
	dcaStatusFailed    = "failed"
	dcaStatusPending   = "pending"
	dcaStatusUnknown   = "unknown"
)

// ExecuteDCAOrderTool executes one DCA order (buy or sell) for a plan.
// It exists so a scheduled agent turn can place the order a plan describes
// without a human confirming each tick. That does not exempt it from anything:
// it runs the same gates as create_order (permission, USD order-value caps,
// daily loss limit, paper mode, rate limit), evaluates the plan's indicator
// trigger and period cap, and records every attempt in the DCA store.
type ExecuteDCAOrderTool struct {
	cfg   *config.Config
	store *dca.Store
	cron  *cron.CronService // nil: a finished plan's job is stopped by its next tick
}

func NewExecuteDCAOrderTool(cfg *config.Config, store *dca.Store) *ExecuteDCAOrderTool {
	return &ExecuteDCAOrderTool{cfg: cfg, store: store}
}

// WithCron lets the tool stop the job of a plan it has finished.
func (t *ExecuteDCAOrderTool) WithCron(svc *cron.CronService) *ExecuteDCAOrderTool {
	t.cron = svc
	return t
}

func (t *ExecuteDCAOrderTool) Name() string { return NameExecuteDCAOrder }

func (t *ExecuteDCAOrderTool) Description() string {
	return "Executes one DCA order for a plan, buy (DCA-in) or sell (DCA-out), under the plan's limits and subject to trading_risk. " +
		"For indicator-triggered plans it evaluates the TA condition first and places nothing if it is not met. " +
		"A plan with a total cap judges its condition on closed candles only and turns itself off after its last execution. " +
		"It enforces the plan's per-period execution cap, the configured USD order-value ceilings (max_dca_amount_per_order_usd, max_order_value_usd) " +
		"and, for buys, the daily loss limit; with paper mode on it simulates instead of trading. " +
		"Every attempt, whether placed, failed or skipped, is recorded in the plan's execution history."
}

func (t *ExecuteDCAOrderTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"plan_id": map[string]any{"type": "integer", "description": "ID of the DCA plan to execute."},
		},
		"required": []string{"plan_id"},
	}
}

// dcaAttempt is one run of Execute against one plan. It writes the single
// dca_executions row the run owes: completed (the order path, in Execute),
// or failed / skipped through the helpers below.
type dcaAttempt struct {
	t     *ExecuteDCAOrderTool
	ctx   context.Context
	plan  *dca.Plan
	side  string
	price float64 // last market price read; 0 until the ticker has been read

	// orderID is set once the exchange has accepted an order, so a failure row
	// written afterwards (the order then ended with nothing filled) carries it.
	orderID string

	// claimID is the execution taken from a capped plan's cap, 0 before that.
	// release and failure say how the row settles it (dca.Execution).
	claimID   int64
	release   bool
	failure   string
	turnedOff bool

	// receipt is what the owner is to be sent about a run that placed, or may have
	// placed, an order. It is set only in the plan's scheduled job: in their own
	// conversation the result is the reply.
	receipt *dca.Receipt
}

// receiptNote tells a job's model turn not to repeat what the system sends.
const receiptNote = "The system sends the owner its own notice of this run. Do not repeat it."

// owe sets the receipt of a run that keeps its claim, or that took none because the
// plan has no total cap. Without a claim it is owed only when code reports on the run.
func (a *dcaAttempt) owe(kind string, qty, price float64, paper bool) {
	if !(ToolOrigin(a.ctx) == OriginCron && isDCAJobScope(a.ctx)) {
		return
	}
	if s, _ := AutomationScopeFrom(a.ctx); a.claimID == 0 && !s.Quiet {
		return
	}
	a.receipt = &dca.Receipt{Kind: kind, Side: a.side, Symbol: a.plan.Symbol, Qty: qty, Price: price, OrderID: a.orderID, Paper: paper}
	// A claim that is still open says that the run did not finish. Without one this
	// does, until the row is written.
	if a.claimID == 0 {
		a.outcome().hold(a, *a.receipt)
	}
}

// noOrder takes back what owe set: it is certain that nothing was traded.
func (a *dcaAttempt) noOrder() {
	a.receipt = nil
	a.outcome().settle(a, false)
}

// intendedQuote is the quote amount the plan meant to trade, for the row of an
// attempt that placed nothing. For a base-unit plan it is only knowable once a
// price is; before that it is 0 rather than the base quantity mislabelled as
// quote currency.
func (a *dcaAttempt) intendedQuote() float64 {
	q := a.plan.AmountPerOrder
	if a.plan.AmountUnit == "base" {
		if a.price <= 0 {
			return 0
		}
		q *= a.price
	}
	if math.IsNaN(q) || math.IsInf(q, 0) {
		return 0 // a corrupt plan amount must not be written into the audit row
	}
	return q
}

// record writes the row of an attempt that placed no order. It is best effort:
// when the write cannot be made the failure is logged, false is returned, and the
// caller still returns the gate's own result.
func (a *dcaAttempt) record(status, reason string) bool {
	now := dcaNow().UTC()
	exec := &dca.Execution{
		PlanID:      a.plan.ID,
		ExecutedAt:  now,
		Symbol:      a.plan.Symbol,
		Provider:    a.plan.Provider,
		Account:     a.plan.Account,
		OrderID:     a.orderID,
		AmountQuote: a.intendedQuote(),
		FilledPrice: a.price,
		Status:      status,
		ErrorMsg:    reason,
		Side:        a.side,
		CreatedAt:   now,

		ClaimID: a.claimID, ReleaseClaim: a.release, ClaimFailure: a.failure, Receipt: a.receipt,
	}
	bctx, cancel := bookkeepingContext(a.ctx)
	defer cancel()
	if err := saveDCAExecution(bctx, a.t.store, exec, nil); err != nil {
		logger.ErrorCF("dca", "Could not record DCA attempt", map[string]any{
			"plan_id": a.plan.ID, "status": status, "reason": reason, "error": err.Error(),
		})
		return false
	}
	a.turnedOff = exec.TurnedOff
	a.recorded()
	return true
}

// recorded says that the row just written holds the receipt, if one is owed.
func (a *dcaAttempt) recorded() {
	if a.receipt != nil {
		a.outcome().settle(a, true)
	}
}

// told adds receiptNote to the result of a run whose receipt is stored.
func (a *dcaAttempt) told(res *ToolResult, saved bool) *ToolResult {
	if saved && a.receipt != nil {
		res.ForLLM += "\n" + receiptNote
	}
	return res
}

// claim takes one execution of a capped plan. A non-nil result ends the run:
// there is nothing to take, so no order is placed.
func (a *dcaAttempt) claim(barMS int64) *ToolResult {
	id, err := a.t.store.Claim(a.ctx, a.plan.ID, barMS)
	if err != nil {
		return a.because(dca.NotRecorded).fail(fmt.Sprintf("could not reserve the execution: %v", err))
	}
	if id == 0 {
		reason := "nothing left to take from the plan's total cap, the plan is off, or it already acted on this bar"
		return a.because(dca.NotDue).skip(reason, SilentResult(fmt.Sprintf("DCA plan %d (%s): %s - skipping", a.plan.ID, a.plan.Name, reason)))
	}
	a.claimID = id
	return nil
}

// settleCapped re-reads a capped plan after its claim was settled, stops or
// restores its job to match, and returns the plan.
func (a *dcaAttempt) settleCapped() *dca.Plan {
	ctx, cancel := bookkeepingContext(a.ctx)
	defer cancel()
	p, err := a.t.store.GetPlan(ctx, a.plan.ID)
	if err != nil {
		return nil
	}
	if a.t.cron == nil || p.CronJobID == "" {
		return p
	}
	job := a.t.cron.GetJob(p.CronJobID)
	switch {
	case job == nil:
	case p.Finished() && !p.Enabled && job.Enabled:
		// A run that never finished is reported by the job's next tick.
		if n, err := a.t.store.OwedMessages(ctx, p.ID); err == nil && n == 0 {
			a.t.cron.EnableJob(p.CronJobID, false)
		}
	case a.release && p.Enabled && !job.Enabled:
		a.t.cron.EnableJob(p.CronJobID, true)
	}
	return p
}

// released settles a refused order's claim on the result of the run.
func (a *dcaAttempt) released(res *ToolResult) *ToolResult {
	if a.claimID == 0 {
		return res
	}
	p := a.settleCapped()
	if a.turnedOff {
		tell := "Tell the user"
		if s, ok := AutomationScopeFrom(a.ctx); ok && s.Quiet {
			tell = "The system tells the owner"
		}
		res.ForLLM += fmt.Sprintf("\nDCA plan %d (%s) turned itself off after %d failed attempts in a row. Last reason: %s. "+
			"Nothing more will be placed. %s; after they fix it, update_dca_plan with enabled=true turns it on again (it shows a preview first).",
			a.plan.ID, a.plan.Name, dca.FailedAttemptsLimit, dca.RefusalText(a.failure, false), tell)
	} else if p != nil && p.Enabled {
		res.ForLLM += "\nNothing was used from the plan's total cap. It will be tried again after the next bar closes."
	}
	return res
}

// progress says how far a capped plan is after a run that kept its claim.
func (a *dcaAttempt) progress() string {
	if a.claimID == 0 {
		return ""
	}
	p := a.settleCapped()
	if p == nil {
		return ""
	}
	out := fmt.Sprintf("Execution %d of %d.", p.Done, p.MaxTotalExec)
	if p.Finished() {
		out += " This plan is finished and has turned itself off; it will not trade again."
	}
	return out
}

// dcaRefusalCode classes a refused order for dca.RefusalText, which words it
// without any of the exchange's own text.
func dcaRefusalCode(err error) string {
	if errors.Is(err, exchanges.ErrNeedsReauth) {
		return "reauth"
	}
	if typ, ok := broker.CCXTErrorType(err); ok {
		return typ
	}
	return "not_sent"
}

// dcaPriceRefusal classes a failed read of the price.
func dcaPriceRefusal(err error) string {
	if errors.Is(err, exchanges.ErrNeedsReauth) {
		return "reauth"
	}
	return dca.NoPrice
}

// skip records a "skipped" row carrying the gate's reason and returns res.
func (a *dcaAttempt) skip(reason string, res *ToolResult) *ToolResult {
	a.record("skipped", reason)
	return res
}

// refuse is skip for a gate that blocks the order and tells the agent so as an
// error.
func (a *dcaAttempt) refuse(reason string) *ToolResult {
	return a.skip(reason, ErrorResult(fmt.Sprintf("DCA order not placed for plan %d (%s): %s", a.plan.ID, a.plan.Name, reason)))
}

// fail records a "failed" row and returns the matching error result.
func (a *dcaAttempt) fail(msg string) *ToolResult {
	a.record("failed", msg)
	return ErrorResult(fmt.Sprintf("DCA execution failed for plan %d (%s): %s", a.plan.ID, a.plan.Name, msg))
}

// failReauth records a "failed" row for an error that needs interactive
// re-authentication and returns the instruction the agent should relay.
func (a *dcaAttempt) failReauth(err error) *ToolResult {
	msg := reauthText(err, a.plan.Provider, a.plan.Account)
	if msg == "" {
		return nil
	}
	a.record("failed", msg)
	return ErrorResult(msg)
}

// saveDCAExecution writes a row (and, for a fill, its stats delta) atomically,
// retrying up to dcaPersistMaxAttempts times. It returns the last error.
func saveDCAExecution(ctx context.Context, store *dca.Store, exec *dca.Execution, delta *dca.StatsDelta) error {
	var err error
	for attempt := 1; attempt <= dcaPersistMaxAttempts; attempt++ {
		if _, err = dcaSaveExecutionTx(ctx, store, exec, delta); err == nil {
			return nil
		}
		logger.WarnCF("dca", "Failed to save DCA execution, retrying", map[string]any{
			"plan_id": exec.PlanID, "status": exec.Status, "attempt": attempt, "error": err.Error(),
		})
		if attempt < dcaPersistMaxAttempts && dcaPersistBackoff > 0 {
			select {
			case <-time.After(dcaPersistBackoff):
			case <-ctx.Done():
			}
		}
	}
	return err
}

func (t *ExecuteDCAOrderTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	// While an owner is configured, running a plan on demand is the owner's alone. The one
	// other route in is the plan's own scheduled job: a cron turn tagged with a "dca:" job
	// scope, which only the gateway's cron handler sets and which dcaScopeRefusal below
	// then pins to that job's own plan. The mandate workflow does not come through here.
	if !(ToolOrigin(ctx) == OriginCron && isDCAJobScope(ctx)) {
		if res := refuseNonOwnerExecution(ctx, NameExecuteDCAOrder, "run a DCA plan"); res != nil {
			return res
		}
	}
	planIDf, _ := args["plan_id"].(float64)
	planID := int64(planIDf)
	if planID <= 0 {
		return ErrorResult("plan_id is required")
	}
	// The kill switch stops a scheduled job from buying; the owner's own turn is not affected.
	if refusal := killRefusal(ctx); refusal != nil {
		(&dcaAttempt{ctx: ctx}).because(dca.Killed)
		return refusal
	}
	// A plan whose mandate took over is bought by the dca.execute workflow. The legacy
	// scheduled job (one that started before the switch, still inside its model turn)
	// must not buy as well; a run the owner asks for in their own turn is not affected.
	if ToolOrigin(ctx) == OriginCron && t.cfg != nil && t.store != nil && t.cfg.Proactive.Effective().Mandates {
		if _, promoted, _ := t.store.PromotedMandate(ctx, planID); promoted {
			(&dcaAttempt{ctx: ctx}).because(dca.NotDue)
			return SilentResult(fmt.Sprintf("DCA plan %d is executed by its mandate; the scheduled job places nothing", planID))
		}
	}
	if refusal := dcaScopeRefusal(ctx, planID); refusal != nil {
		return refusal
	}

	// Request validation, not an attempt, so no row: a plan that does not
	// exist cannot own one, and a disabled or expired plan is one the schedule
	// should not be firing at all.
	plan, err := t.store.GetPlan(ctx, planID)
	if err != nil {
		return ErrorResult(fmt.Sprintf("plan not found: %v", err))
	}
	if msg := contractSymbolRefusal(plan.Symbol); msg != "" {
		(&dcaAttempt{ctx: ctx}).because(dca.OnFutures)
		return ErrorResult(fmt.Sprintf("DCA plan %d (%s): %s", planID, plan.Name, msg))
	}
	if plan.Finished() {
		return ErrorResult(fmt.Sprintf("DCA plan %d (%s) is finished: %d of %d done. Nothing was placed.",
			planID, plan.Name, plan.Done, plan.MaxTotalExec))
	}
	if !plan.Enabled {
		return ErrorResult(fmt.Sprintf("DCA plan %d (%s) is disabled — enable it first with update_dca_plan", planID, plan.Name))
	}
	now := dcaNow()
	if plan.EndDate != nil && now.After(*plan.EndDate) {
		return ErrorResult(fmt.Sprintf("DCA plan %d (%s) has expired (end date: %s)", planID, plan.Name, plan.EndDate.Format("2006-01-02")))
	}
	side := plan.Side
	if side == "" {
		side = "buy"
	}
	a := &dcaAttempt{t: t, ctx: ctx, plan: plan, side: side}

	// Permission. The rate limiter is NOT consulted here: it is taken only
	// immediately before the order (below), so a tick that places nothing
	// does not spend a token.
	if err := broker.CheckPermission(t.cfg, plan.Provider, plan.Account, config.ScopeTrade); err != nil {
		reason := fmt.Sprintf("permission check failed: %v", err)
		return a.because(dca.NoPermission).skip(reason, ErrorResult(reason))
	}

	// Guardrail: enforce max executions per period. While paper mode is on,
	// the skipped rows of earlier paper runs count too, so a simulation is
	// held to the same cap a real run would be.
	if plan.ExecPeriod != "" && plan.MaxExecPerPeriod > 0 {
		count, err := t.store.CountExecutionsInPeriodAt(ctx, planID, plan.ExecPeriod, now, t.cfg.TradingRisk.PaperTradingMode)
		if err != nil {
			return a.because(dca.NotRecorded).fail(fmt.Sprintf("guardrail check failed: %v", err))
		}
		if count >= plan.MaxExecPerPeriod {
			return a.because(dca.NotDue).skip(
				fmt.Sprintf("period cap reached: %d/%d executions this %s", count, plan.MaxExecPerPeriod, plan.ExecPeriod),
				SilentResult(fmt.Sprintf(
					"guardrail: plan %d (%s) already executed %d/%d times this %s — skipping",
					planID, plan.Name, count, plan.MaxExecPerPeriod, plan.ExecPeriod,
				)))
		}
	}

	// Build provider early — needed for both trigger evaluation and order placement.
	p, err := broker.CreateProviderForAccount(plan.Provider, plan.Account, t.cfg)
	if err != nil {
		return a.because(dca.NoAccount).fail(fmt.Sprintf("failed to create provider: %v", err))
	}
	md, ok := p.(broker.MarketDataProvider)
	if !ok {
		return a.because(dca.NoPrice).fail(fmt.Sprintf("provider %q does not support market data", plan.Provider))
	}

	// Indicator trigger evaluation — only for plans with a trigger configured.
	var barMS int64
	if plan.Trigger != nil {
		j, err := dca.EvaluatePlanTrigger(ctx, plan, md, now)
		if err != nil {
			return a.because(dca.NoPrice).fail(fmt.Sprintf("trigger evaluation failed: %v", err))
		}
		if !j.Judged {
			reason := "condition not judged: no closed " + plan.Trigger.Timeframe + " candle of " + plan.ConditionSymbol() + " recent enough"
			return a.because(dca.NotDue).skip(reason, SilentResult(fmt.Sprintf("DCA plan '%s' (id=%d) skipped — %s", plan.Name, planID, reason)))
		}
		if !j.Met {
			return a.because(dca.NotDue).skip(
				"trigger condition not met: "+dcaConditionText(plan, false),
				SilentResult(fmt.Sprintf(
					"DCA plan '%s' (id=%d) skipped — expression false on %s\n  %s",
					plan.Name, planID, plan.ConditionSymbol(), j.Snapshot.FormatSnapshot(),
				)))
		}
		if barMS = j.BarMS; barMS > 0 {
			done, err := t.store.BarClaimed(ctx, planID, barMS)
			if err != nil {
				return a.because(dca.NotRecorded).fail(fmt.Sprintf("guardrail check failed: %v", err))
			}
			if done {
				reason := "already acted on this candle"
				return a.because(dca.NotDue).skip(reason, SilentResult(fmt.Sprintf("DCA plan '%s' (id=%d) skipped — %s", plan.Name, planID, reason)))
			}
		}
	}

	// Fetch current price for quote→base conversion and diagnostics.
	ticker, err := md.FetchTicker(ctx, plan.Symbol)
	if err != nil {
		if res := a.because(dcaPriceRefusal(err)).failReauth(err); res != nil {
			return res
		}
		return a.fail(fmt.Sprintf("failed to fetch ticker for %s: %v", plan.Symbol, err))
	}
	if ticker.Last == nil {
		return a.because(dca.NoPrice).fail(fmt.Sprintf("ticker for %s has no last price", plan.Symbol))
	}
	currentPrice := *ticker.Last
	if !dcaPositiveFinite(currentPrice) {
		return a.because(dca.NoPrice).fail(fmt.Sprintf("invalid price %v for %s", currentPrice, plan.Symbol))
	}
	a.price = currentPrice

	// Resolve base amount based on amount_unit.
	var baseAmount float64
	switch plan.AmountUnit {
	case "base":
		// amount_per_order is already in base units (e.g. shares or BTC).
		baseAmount = plan.AmountPerOrder
	default:
		// "quote": divide the quote budget by the current price.
		baseAmount = plan.AmountPerOrder / currentPrice
	}
	// A corrupt amount_per_order (NaN, Inf, zero or negative) must not reach
	// the exchange or the stats.
	if !dcaPositiveFinite(baseAmount) {
		return a.because(dca.BadAmount).fail(fmt.Sprintf("invalid order amount %v (amount_per_order %v %s at price %v)",
			baseAmount, plan.AmountPerOrder, plan.AmountUnit, currentPrice))
	}

	// Risk gates. Both ceilings are in USD, but baseAmount*price is in the
	// symbol's QUOTE currency (THB on Bitkub), so with a ceiling set the order
	// is valued through EstimateNotionalUSDWithFallback, which converts the
	// quote. An order whose USD value cannot be determined is refused rather
	// than placed unchecked. With neither ceiling set no USD rate is fetched.
	// Gates run before the order, so a refusal places nothing.
	maxDCA := t.cfg.TradingRisk.MaxDCAAmountPerOrderUSD
	maxOrder := t.cfg.TradingRisk.MaxOrderValueUSD
	var nq broker.NotionalQuote
	if maxDCA > 0 || maxOrder > 0 {
		est, estErr := broker.EstimateNotionalUSDWithFallback(ctx, t.cfg, md, plan.Symbol, side, baseAmount, nil)
		if estErr != nil {
			return a.because(dca.NoUSDValue).refuse(unmeasurableDCAMessage(plan.Symbol, plan.Provider, estErr, maxDCA, maxOrder))
		}
		if maxDCA > 0 && est.USD > maxDCA {
			return a.because(dca.OverLimit).refuse(fmt.Sprintf(
				"DCA order notional %.2f USD exceeds configured max_dca_amount_per_order_usd %.2f", est.USD, maxDCA))
		}
		if err := broker.CheckRiskNotional(t.cfg, est.USD); err != nil {
			return a.because(dca.OverLimit).refuse(err.Error())
		}
		nq = est
	} else if est, estErr := broker.EstimateNotionalQuote(ctx, md, plan.Symbol, side, baseAmount, nil); estErr == nil {
		nq = est
	}

	// A plain sell reduces exposure, so the daily loss limit (which exists to
	// stop new risk after losses) does not block it. A sell of a contract
	// symbol ("BTC/USDT:USDT") can open a short, so it is gated like a buy
	// (the same rule create_order uses). ErrEquityUnknown (equity guard armed,
	// account stale) is a refusal like any other.
	if side != "sell" || strings.Contains(plan.Symbol, ":") {
		key := broker.AccountKey(t.cfg, plan.Provider, plan.Account)
		if err := broker.GlobalLossTracker.CheckDailyLossFor(t.cfg.TradingRisk.DailyLossLimitUSD, key); err != nil {
			code := dca.LossLimit
			if errors.Is(err, broker.ErrEquityUnknown) {
				code = dca.EquityUnknown
			}
			return a.because(code).refuse(err.Error())
		}
	}

	// Paper trading mode: report what would have happened and place nothing.
	// The attempt leaves one "skipped" row (counted toward the period cap while
	// paper mode is on) and plan statistics are not touched, so they stay a
	// record of real fills only.
	if t.cfg.TradingRisk.PaperTradingMode {
		quoteNotional := baseAmount * currentPrice
		// A simulated run uses the total cap as a real one does.
		if plan.MaxTotalExec > 0 {
			if res := a.claim(barMS); res != nil {
				return res
			}
		}
		a.owe("filled", baseAmount, currentPrice, true)
		saved := a.record("skipped", dca.PaperSkipReason)
		res := UserResult(fmt.Sprintf(
			"[paper] DCA %s for plan %d (%s) simulated — no live order placed:\n  Symbol: %s\n  Price:  %.8g\n  Qty:    %.8g\n  Amount: %.4f\n",
			side, planID, plan.Name, plan.Symbol, currentPrice, baseAmount, quoteNotional))
		if line := a.progress(); line != "" {
			res.ForUser += "  [paper] " + line + "\n"
			res.ForLLM += "  [paper] " + line + "\n"
		}
		return a.told(res, saved)
	}

	tp, ok := p.(broker.TradingProvider)
	if !ok {
		return a.because(dca.NoPermission).fail(fmt.Sprintf("provider %q does not support order execution", plan.Provider))
	}

	// Rate limit: the last gate, taken immediately before the order, so only
	// an attempt that is about to trade spends a token.
	if !broker.DefaultLimiter.Allow(plan.Provider) {
		reason := fmt.Sprintf("rate limit exceeded for provider %q — try again in a minute", plan.Provider)
		return a.because(dca.TooManyOrders).skip(reason, ErrorResult(reason).WithError(broker.ErrRateLimited))
	}

	// A capped plan places nothing without first taking one of its executions.
	// Everything from here keeps that claim unless it is certain no order exists.
	if plan.MaxTotalExec > 0 {
		if res := a.claim(barMS); res != nil {
			return res
		}
	}

	if a.claimID == 0 { // for a capped plan the open claim says it
		a.owe("unknown", 0, 0, false)
	}

	// A market order carries no price: some adapters read a non-nil price as a
	// limit. A lost answer is looked for, never answered by placing again
	// (order_place_once.go).
	order, lostNote, pending, err := placeOrderOnce(ctx, tp, broker.OrderRequest{
		Market: broker.OrderMarketSpot, Symbol: plan.Symbol, Type: "market", Side: side, Amount: baseAmount,
	}, NameExecuteDCAOrder)
	if err != nil {
		a.noOrder()
		a.release = a.claimID != 0
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			code := dcaRefusalCode(err)
			a.because(code)
			if a.release {
				a.failure = code
			}
		}
		if res := a.failReauth(err); res != nil {
			return a.released(res)
		}
		return a.released(a.fail(fmt.Sprintf("order placement failed: %v", err)))
	}
	if pending != nil {
		// The order may exist, so this is not a failure: the "unknown" row counts toward
		// the period cap, and nothing is recorded as bought.
		msg := pending.unknownText(plan.Provider) + " Nothing was recorded as bought: check the exchange's orders and balances. Do not re-run this plan for the same period. " +
			pending.clientIDLine()
		a.owe("unknown", 0, 0, false)
		saved := a.record(dcaStatusUnknown, msg)
		if line := a.progress(); line != "" {
			msg += " " + line + " It counts because the order may exist."
		}
		return a.told(ErrorResult(fmt.Sprintf("DCA plan %d (%s): %s", planID, plan.Name, msg)).WithError(pending.unknownErr()), saved)
	}

	orderID := ""
	if order.Id != nil {
		orderID = *order.Id
	}
	a.orderID = orderID

	// Only a create response that already shows a completed fill (or a hard
	// terminal end) is trusted as-is. Anything else (open, queued, missing
	// status) is read back from the exchange before recording, so the plan's
	// stats never claim a buy that has not actually filled. The read-back runs on
	// a context that outlives the request: the order exists either way.
	final := order
	state := classifyDCAOrder(order)
	var readErr error
	if state != dcaOrderFilled && state != dcaOrderDead {
		rctx, rcancel := bookkeepingContext(ctx)
		if orderID == "" {
			state = dcaOrderUnknown
			final = ccxt.Order{}
			readErr = errors.New("the order response carried no order id, so it cannot be read back")
		} else if o, ok, err := readBackDCAOrder(rctx, tp, orderID, plan.Symbol); ok {
			final, state = o, classifyDCAOrder(o)
		} else {
			state = dcaOrderUnknown
			final = ccxt.Order{}
			readErr = err
		}
		rcancel()
	}

	status := ""
	if final.Status != nil {
		status = *final.Status
	}
	filledQty := dcaFilledQty(final)
	filledPrice := currentPrice
	// A non-finite value from an adapter is treated as missing, so it can
	// never reach the plan's totals.
	if final.Average != nil && dcaPositiveFinite(*final.Average) {
		filledPrice = *final.Average
	} else if final.Price != nil && dcaPositiveFinite(*final.Price) {
		filledPrice = *final.Price
	}
	feeQuote := 0.0
	if final.Fee.Cost != nil && dcaPositiveFinite(*final.Fee.Cost) {
		feeQuote = *final.Fee.Cost
	}

	// What goes on the row. Nothing is recorded as bought beyond what the
	// exchange reports as filled, and the order is never cancelled here.
	var (
		execStatus string
		note       string
	)
	switch {
	case state == dcaOrderFilled:
		execStatus = dcaStatusCompleted
	case state == dcaOrderDead && filledQty == 0 && a.claimID != 0 && !dcaProvenEmpty(final):
		// The claim is kept: the order's end does not say that nothing filled.
		execStatus = dcaStatusUnknown
		filledPrice, feeQuote = currentPrice, 0
		note = fmt.Sprintf("order %s ended %q and the exchange did not report how much filled. Check it on the exchange.",
			orElse(orderID, "(no id)"), status)
	case state == dcaOrderDead && filledQty == 0:
		// Ended with nothing filled: no position, so a failure row (carrying the
		// order id) and an error result.
		const code = "nothing_filled"
		if a.claimID != 0 {
			a.release, a.failure = true, code
		}
		if a.claimID != 0 || dcaProvenEmpty(final) {
			a.noOrder()
			a.because(code)
		} else { // nothing filled as far as the exchange says, which is not proof
			a.owe("unknown", 0, 0, false)
		}
		return a.released(a.fail(fmt.Sprintf("order %s ended %q with nothing filled", orElse(orderID, "(no id)"), status)))
	case state == dcaOrderDead:
		// Canceled/expired after a partial fill: final, so the filled part is a
		// real (smaller) completed buy.
		execStatus = dcaStatusCompleted
		note = fmt.Sprintf("order %s ended %q after a partial fill: filled %.8g of %.8g", orderID, status, filledQty, baseAmount)
	case state == dcaOrderOpen || filledQty > 0:
		execStatus = dcaStatusPending
		note = fmt.Sprintf("order %s is still %q, filled %.8g of %.8g. It was NOT cancelled; check it on the exchange. Do not re-run this plan for the same period.",
			orderID, status, filledQty, baseAmount)
	default:
		execStatus = dcaStatusUnknown
		filledQty, filledPrice, feeQuote = 0, currentPrice, 0
		why := fmt.Sprintf("status %q is not recognised", status)
		if readErr != nil {
			why = fmt.Sprintf("reading it back failed: %v", readErr)
		}
		note = fmt.Sprintf("order %s was placed but its fill could not be confirmed (%s). Nothing was recorded as bought and the order was NOT cancelled; check it on the exchange. Do not re-run this plan for the same period.",
			orElse(orderID, "(no id)"), why)
	}
	actualQuote := filledQty * filledPrice

	// Report the accepted order to the perception order feed, before the bookkeeping
	// below (which can fail without the order ceasing to exist). The USD value is the
	// one the risk gates computed, scaled to what filled; unknown stays unknown, and
	// so does the value of an order that has not filled.
	dcaUSD, dcaUSDKnown := 0.0, false
	if nq.USDKnown && nq.USDPerQuote > 0 && filledQty > 0 {
		dcaUSD, dcaUSDKnown = actualQuote*nq.USDPerQuote, true
	}
	report := orderReport{
		tool: NameExecuteDCAOrder, provider: plan.Provider, account: plan.Account, symbol: plan.Symbol,
		side: side, kind: "market", amount: baseAmount, unit: orderfeed.UnitBase, order: order,
		notionalUSD: dcaUSD, notionalKnown: dcaUSDKnown,
	}
	if state != dcaOrderUnknown { // an answer from the exchange: report what it says
		report.order, report.status, report.filled, report.filledKnown = final, strings.ToLower(status), filledQty, true
	}
	publishOrder(ctx, report)

	// The order is on the exchange. Everything from here is bookkeeping on a
	// context that outlives the request, and nothing below may report the order
	// as "not placed".
	bctx, cancel := bookkeepingContext(ctx)
	defer cancel()

	// A sell below the plan's average cost realises a loss; feed it to the
	// daily loss tracker whether or not the row below can be saved.
	if side == "sell" {
		t.recordSellLoss(bctx, md, plan, nq, filledPrice, filledQty)
	}

	execAt := dcaNow().UTC()
	exec := &dca.Execution{
		PlanID:         planID,
		ExecutedAt:     execAt,
		Symbol:         plan.Symbol,
		Provider:       plan.Provider,
		Account:        plan.Account,
		OrderID:        orderID,
		AmountQuote:    actualQuote,
		FilledPrice:    filledPrice,
		FilledQuantity: filledQty,
		FeeQuote:       feeQuote,
		Status:         execStatus,
		ErrorMsg:       note,
		Side:           side,
		CreatedAt:      execAt,
		ClaimID:        a.claimID,
	}
	kind := map[string]string{dcaStatusCompleted: "filled", dcaStatusPending: "pending"}[execStatus]
	a.owe(orElse(kind, "unknown"), filledQty, filledPrice, false)
	exec.Receipt = a.receipt
	var delta *dca.StatsDelta
	if filledQty > 0 {
		delta = &dca.StatsDelta{Side: side, AmountQuote: actualQuote, Quantity: filledQty}
	}
	if err := saveDCAExecution(bctx, t.store, exec, delta); err != nil {
		idLabel := orElse(orderID, "(no id returned)")
		logger.ErrorCF("dca", "DCA order placed but not recorded", map[string]any{
			"order_id": orderID, "plan_id": planID, "symbol": plan.Symbol, "side": side, "status": execStatus,
			"filled_qty": filledQty, "filled_price": filledPrice, "error": err.Error(),
		})
		return ErrorResult(fmt.Sprintf(
			"order %s placed but not recorded; do not retry. DCA plan %d (%s): %s %s, %s, filled quantity %.8g at %.8g. "+
				"The exchange accepted this order; saving its record failed after %d attempts (%v), so the plan's totals and history do not include it.",
			idLabel, planID, plan.Name, side, plan.Symbol, execStatus, filledQty, filledPrice, dcaPersistMaxAttempts, err))
	}
	a.recorded()

	baseAsset := split(plan.Symbol)
	var out string
	switch execStatus {
	case dcaStatusCompleted:
		out = fmt.Sprintf("DCA %s order executed for plan %d (%s):\n", side, planID, plan.Name)
	case dcaStatusPending:
		out = fmt.Sprintf("DCA %s order PENDING for plan %d (%s):\n", side, planID, plan.Name)
	default:
		out = fmt.Sprintf("DCA %s order UNCONFIRMED for plan %d (%s):\n", side, planID, plan.Name)
	}
	out += fmt.Sprintf("  Symbol:    %s\n", plan.Symbol)
	out += fmt.Sprintf("  Order ID:  %s\n", orderID)
	if execStatus != dcaStatusUnknown {
		out += fmt.Sprintf("  Price:     %.8g\n", filledPrice)
		out += fmt.Sprintf("  Qty:       %.8g %s\n", filledQty, baseAsset)
		out += fmt.Sprintf("  Amount:    %.4f\n", actualQuote)
	}
	if feeQuote > 0 {
		out += fmt.Sprintf("  Fee:       %.6f\n", feeQuote)
	}
	if note != "" {
		out += "  Note:      " + note + "\n"
	}
	if lostNote != "" {
		out += "\n" + lostNote + "\n"
	}
	if line := a.progress(); line != "" {
		out += "  " + line + "\n"
	}
	return a.told(UserResult(out), true)
}

// sleepCtx waits for d or until ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// dcaOrderState is the tool's reading of an exchange order.
type dcaOrderState int

const (
	dcaOrderUnknown dcaOrderState = iota // status missing/unrecognised and nothing filled
	dcaOrderOpen                         // live on the book (or queued); may still fill
	dcaOrderFilled                       // closed with a positive fill
	dcaOrderDead                         // canceled/expired/rejected (fill may be partial)
)

// dcaProvenEmpty reports whether an ended order certainly filled nothing: it was
// rejected, or the exchange reports a filled quantity of zero.
func dcaProvenEmpty(o ccxt.Order) bool {
	if o.Status != nil && strings.EqualFold(strings.TrimSpace(*o.Status), "rejected") {
		return o.Filled == nil || *o.Filled == 0
	}
	return o.Filled != nil && *o.Filled == 0
}

// dcaFilledQty is the filled quantity an order reports, 0 when missing or
// non-finite.
func dcaFilledQty(o ccxt.Order) float64 {
	if o.Filled != nil && dcaPositiveFinite(*o.Filled) {
		return *o.Filled
	}
	return 0
}

// classifyDCAOrder maps a ccxt order status onto dcaOrderState. A closed or
// filled status only counts as filled when the order also reports Filled > 0;
// a "closed" order with no reported fill is treated as unknown rather than
// assumed to have filled.
func classifyDCAOrder(o ccxt.Order) dcaOrderState {
	status := ""
	if o.Status != nil {
		status = strings.ToLower(strings.TrimSpace(*o.Status))
	}
	switch status {
	case "closed", "filled":
		if dcaFilledQty(o) > 0 {
			return dcaOrderFilled
		}
		return dcaOrderUnknown
	case "canceled", "cancelled", "expired", "rejected":
		return dcaOrderDead
	case "open", "new", "pending", "partially_filled", "partial", "queued", "accepted":
		return dcaOrderOpen
	}
	return dcaOrderUnknown
}

// readBackDCAOrder re-fetches the order until it reaches a terminal state or
// the attempts run out. It returns the last order successfully read (ok=false
// when every read failed) and the last read error. It never cancels the order.
func readBackDCAOrder(ctx context.Context, tp broker.TradingProvider, id, symbol string) (last ccxt.Order, ok bool, lastErr error) {
	for i := 0; i < dcaReadBackTries; i++ {
		if i > 0 {
			dcaSleep(ctx, dcaReadBackDelay)
		}
		if ctx.Err() != nil {
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			return last, ok, lastErr
		}
		o, err := tp.FetchOrder(ctx, id, symbol)
		if err != nil {
			lastErr = err
			continue
		}
		last, ok = o, true
		if st := classifyDCAOrder(o); st == dcaOrderFilled || st == dcaOrderDead {
			break
		}
	}
	return last, ok, lastErr
}

// orElse returns s, or alt when s is empty.
func orElse(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

// recordSellLoss feeds the daily loss tracker when a DCA sell filled below the
// plan's average cost: (avg_cost - fill) x qty, converted to USD. Nothing is
// recorded for a sell at or above cost, for a plan with no average cost yet,
// or when the quote cannot be converted to USD (the loss is then unknown, and
// the sell is not blocked on it).
func (t *ExecuteDCAOrderTool) recordSellLoss(ctx context.Context, md broker.MarketDataProvider, plan *dca.Plan, nq broker.NotionalQuote, fillPrice, filledQty float64) {
	if plan.AvgCost <= 0 || fillPrice >= plan.AvgCost || filledQty <= 0 {
		return
	}
	lossQuote := (plan.AvgCost - fillPrice) * filledQty

	usdPerQuote := 0.0
	if nq.USDKnown && nq.USDPerQuote > 0 {
		usdPerQuote = nq.USDPerQuote
	} else {
		quote := nq.Quote
		if quote == "" {
			quote = broker.SymbolQuote(plan.Symbol, md.ID())
		}
		rate, _, err := broker.QuoteToUSDWithFallback(ctx, t.cfg, md, quote)
		if err != nil {
			logger.WarnCF("dca", "Realised DCA sell loss not recorded: no USD rate", map[string]any{
				"plan_id": plan.ID, "quote": quote, "loss_quote": lossQuote, "error": err.Error(),
			})
			return
		}
		usdPerQuote = rate
	}
	broker.GlobalLossTracker.RecordLoss(lossQuote * usdPerQuote)
}

// unmeasurableDCAMessage explains why a DCA order could not be valued in USD
// while a USD ceiling is set. The order is refused rather than placed
// unchecked.
func unmeasurableDCAMessage(symbol, providerID string, err error, maxDCA, maxOrder float64) string {
	cause := "price"
	if errors.Is(err, broker.ErrNoUSDRate) {
		cause = "USD conversion rate"
	}
	var caps []string
	if maxDCA > 0 {
		caps = append(caps, "max_dca_amount_per_order_usd")
	}
	if maxOrder > 0 {
		caps = append(caps, "max_order_value_usd")
	}
	return fmt.Sprintf(
		"cannot determine the %s of %s on %s to enforce %s (%v) — refusing the order rather than placing it unchecked",
		cause, symbol, providerID, strings.Join(caps, " and "), err)
}

// dcaPositiveFinite reports whether v is a usable price or quantity.
func dcaPositiveFinite(v float64) bool {
	return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// split returns the base asset part of a symbol like "BTC/USDT" → "BTC".
func split(symbol string) string {
	for i, ch := range symbol {
		if ch == '/' {
			return symbol[:i]
		}
	}
	return symbol
}
