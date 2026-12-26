package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// This file tells the owner of a plan that no order is coming when nothing else
// would: a run that was due ended without one, or the condition cannot be checked.
// It speaks only when it is certain that no order exists.

const (
	// dcaSilenceRepeat is how long one reason is not told again for one plan.
	// Under a day, so that a daily plan is told each day after a shorter run or a 23-hour day.
	dcaSilenceRepeat = 22 * time.Hour
	// A condition that cannot be read is told after this long and this many checks in
	// a row. A schedule checks each candle twice, so by the third a whole candle went
	// unjudged and the next is failing too; an exchange's short outage is over by
	// then. After dcaUncheckedLong the number of checks no longer matters.
	dcaUncheckedAfter  = time.Hour
	dcaUncheckedChecks = 3
	dcaUncheckedLong   = 24 * time.Hour
	// A market without a new candle for this long has stopped rather than paused. A
	// thin pair can go hours without a trade, a stock exchange closes for holidays.
	dcaNoCandlesAfter      = 24 * time.Hour
	dcaNoStockCandlesAfter = 7 * 24 * time.Hour
)

// dcaSilence remembers, for the life of the process, what was told and which plans'
// conditions cannot be read.
type dcaSilence struct {
	mu        sync.Mutex
	told      map[string]time.Time
	unsent    map[string]bool // told in vain: the publish failed
	unchecked map[int64]dcaUnchecked
}

type dcaUnchecked struct {
	since  time.Time
	checks int
}

func newDCASilence() *dcaSilence {
	return &dcaSilence{told: map[string]time.Time{}, unsent: map[string]bool{}, unchecked: map[int64]dcaUnchecked{}}
}

// dcaSilences is package-level because the dispatcher is rebuilt on every config
// reload, which must not repeat a notice.
var dcaSilences = newDCASilence()

// take reserves the telling of a reason; it is false within dcaSilenceRepeat of the
// last. forget gives it back, and again says that this was so the last time.
func (s *dcaSilence) take(key string, now time.Time) (ok, again bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, at := range s.told {
		if now.Sub(at) >= dcaSilenceRepeat {
			delete(s.told, k)
		}
	}
	if _, ok := s.told[key]; ok {
		return false, false
	}
	s.told[key], again = now, s.unsent[key]
	delete(s.unsent, key)
	return true, again
}

func (s *dcaSilence) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.told, key)
	s.unsent[key] = true
}

// failed counts one more check that could not be made, and returns since when that
// is so and whether it has lasted long enough to be told.
func (s *dcaSilence) failed(planID int64, now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.unchecked[planID]
	if !ok {
		u.since = now
	}
	u.checks++
	s.unchecked[planID] = u
	lasted := now.Sub(u.since)
	return u.since, lasted >= dcaUncheckedLong || lasted >= dcaUncheckedAfter && u.checks >= dcaUncheckedChecks
}

func (s *dcaSilence) checked(planID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.unchecked, planID)
}

// tellNoOrder sends one notice about a plan that is on, unless the reason was told
// within dcaSilenceRepeat or an order may exist that the owner has not been told about.
func (d dcaGateDeps) tellNoOrder(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, planID int64,
	class string, message func(thai, paper bool, p *dca.Plan) wording.Message,
) {
	if d.silence == nil || !d.canTell(job) {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dcaNoticePublishTimeout)
	defer cancel()
	now := processNow()
	plan, err := store.GetPlan(sctx, planID)
	if err != nil || !plan.Enabled || plan.Finished() || (plan.EndDate != nil && now.After(*plan.EndDate)) {
		return
	}
	if n, err := store.OwedMessages(sctx, planID); err != nil || n != 0 {
		return
	}
	key := fmt.Sprintf("%d:%s", planID, class)
	ok, again := d.silence.take(key, now)
	if !ok {
		return
	}
	m := message(d.thai != nil && d.thai(), cfg.TradingRisk.PaperTradingMode, plan)
	m.AtOnce = again
	if err := d.publish(ctx, job, "", m); err != nil {
		d.silence.forget(key)
		logger.WarnCF("dca-gate", "failed to publish a no-order notice", map[string]any{
			"plan_id": planID, "reason": class, "error": err.Error(),
		})
	}
}

// notPlaced tells why a due run placed no order. code is one of pkg/dca's reasons.
func (d dcaGateDeps) notPlaced(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, planID int64, code string) {
	if code == dca.NotDue {
		return
	}
	d.tellNoOrder(ctx, job, cfg, store, planID, code, func(th, paper bool, p *dca.Plan) wording.Message {
		return dca.NotPlacedMessage(th, paper, p, code)
	})
}

// notChecked tells, once it has lasted, that the condition could not be checked:
// account when the exchange account could not be opened.
func (d dcaGateDeps) notChecked(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, plan *dca.Plan, account bool) {
	if d.silence == nil || errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	if plan.Trigger.Unreadable() {
		d.tellNoOrder(ctx, job, cfg, store, plan.ID, "unreadable", dca.ConditionUnreadableMessage)
		return
	}
	since, lasted := d.silence.failed(plan.ID, processNow())
	if !lasted {
		return
	}
	class := "candles"
	if account {
		class = "account"
	}
	d.tellNoOrder(ctx, job, cfg, store, plan.ID, class, func(th, paper bool, p *dca.Plan) wording.Message {
		return dca.NotCheckedMessage(th, paper, account, p, since)
	})
}

// noNewCandles tells that the condition's market stopped at last.
func (d dcaGateDeps) noNewCandles(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, plan *dca.Plan,
	category broker.AssetCategory, last time.Time,
) {
	limit := dcaNoCandlesAfter
	if category == broker.CategoryStock {
		limit = dcaNoStockCandlesAfter
	}
	if processNow().Sub(last) < limit {
		return
	}
	d.tellNoOrder(ctx, job, cfg, store, plan.ID, "stopped", func(th, paper bool, p *dca.Plan) wording.Message {
		return dca.NoNewCandlesMessage(th, paper, p, last)
	})
}

// runReported runs a plan's turn and tells the owner what it did, from code alone:
// its receipt, that the plan turned itself off, or that no order was placed. owed is what
// report left untold before the run.
func (d dcaGateDeps) runReported(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, cronTool *tools.CronTool, plan *dca.Plan, owed map[string]bool) (string, error) {
	planID := plan.ID
	keptBefore, known := lastKeptClaim(ctx, store, planID)
	refusal := &tools.DCARefusal{}
	scope := tools.AutomationScope{JobName: job.Name, DCAPlanID: planID, Quiet: true, Refusal: refusal}
	res, err := cronTool.ExecuteJob(tools.WithAutomationScope(ctx, scope), job)
	d.unrecorded(ctx, job, plan, refusal.Unrecorded()) // first: only this process knows of them
	d.report(ctx, job, cfg, store, planID, owed)
	// A run that took an execution may have an order, whatever became of the run.
	if kept, ok := lastKeptClaim(ctx, store, planID); !known || !ok || kept != keptBefore || refusal.Ordered() {
		return res, err
	}
	code := refusal.Code()
	switch {
	case code != "":
	case !cfg.Tools.IsToolEnabled(tools.NameExecuteDCAOrder):
		code = dca.ToolOff
	case err != nil:
		code = dca.RunFailed
	default:
		code = dca.OrderNotSent
	}
	d.notPlaced(ctx, job, cfg, store, planID, code)
	return res, err
}

// unrecorded tells the owner of an order that has no execution row. Nothing else holds
// it, so this is tried once, and it reads nothing from the store that failed.
func (d dcaGateDeps) unrecorded(ctx context.Context, job *cron.CronJob, plan *dca.Plan, receipts []dca.Receipt) {
	for _, r := range receipts {
		if err := d.publish(ctx, job, "", dca.ReceiptMessage(d.thai != nil && d.thai(), plan, dca.PendingReceipt{Unrecorded: true, Receipt: r})); err != nil {
			logger.ErrorCF("dca-gate", "The owner was not told of an order that was not recorded", map[string]any{
				"plan_id": plan.ID, "order_id": r.OrderID, "error": err.Error(),
			})
		}
	}
}

func lastKeptClaim(ctx context.Context, store *dca.Store, planID int64) (int64, bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dcaNoticePublishTimeout)
	defer cancel()
	id, err := store.LastKeptClaim(ctx, planID)
	if err != nil {
		logger.WarnCF("dca-gate", "Could not read a plan's claims; the owner is not told whether an order was placed", map[string]any{
			"plan_id": planID, "error": err.Error(),
		})
	}
	return id, err == nil
}
