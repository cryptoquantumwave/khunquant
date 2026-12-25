package gateway

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// errDCAJobNotPlanOwned is what handleDCAAutoJob returns for a "dca:" job that is
// not the cron job its plan records. It is wrapped by dcaJobNotPlanOwnedError,
// which carries the details; the dispatcher matches on this sentinel to tell the
// user (see notifyDCAJobNotPlanOwned).
var errDCAJobNotPlanOwned = errors.New("dca job is not the plan's own cron job")

type dcaJobNotPlanOwnedError struct {
	PlanID                                  int64
	PlanName, JobName, JobID, RecordedJobID string
}

func (e *dcaJobNotPlanOwnedError) Error() string {
	return fmt.Sprintf(
		"dca-gate: job %q (%s) is not the cron job recorded for DCA plan %d (recorded job id %q); "+
			"nothing was executed. Run update_dca_plan on the plan to re-link its schedule",
		e.JobName, e.JobID, e.PlanID, e.RecordedJobID)
}

func (e *dcaJobNotPlanOwnedError) Unwrap() error { return errDCAJobNotPlanOwned }

// dcaNotPlanOwnedNotified remembers the jobs already reported to their chat. It
// is package-level on purpose: setupCronTool, and so the dispatcher closure, is
// rebuilt on every config reload, and a reload must not repeat the message.
var dcaNotPlanOwnedNotified sync.Map // job ID -> struct{}

// dcaNoticePublishTimeout bounds the publish of the notice.
const dcaNoticePublishTimeout = 5 * time.Second

// notifyDCAJobNotPlanOwned tells the owner of a DCA job, once per process, that
// the plan is not running because its schedule is not linked to it. The log line
// and the recorded job error do not reach the chat, and a recurring buy that has
// stopped must not go unnoticed. A job with no delivery target is skipped, and a
// failed publish is retried on the next tick. copies may be nil.
func notifyDCAJobNotPlanOwned(pub ceilingNoticePublisher, copies *sentCopies, job *cron.CronJob, err error) {
	var owned *dcaJobNotPlanOwnedError
	if pub == nil || !errors.As(err, &owned) {
		return
	}
	if job.Payload.Channel == "" || job.Payload.To == "" {
		return
	}
	if _, already := dcaNotPlanOwnedNotified.LoadOrStore(job.ID, struct{}{}); already {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dcaNoticePublishTimeout)
	defer cancel()
	d := dcaGateDeps{pub: pub, copies: copies}
	if perr := d.publish(ctx, job, "", fmt.Sprintf(
		"DCA plan %d (%s) is not running: its schedule is not linked to the plan. "+
			"Ask me to update the plan's schedule (the same schedule is fine) to re-link it.",
		owned.PlanID, owned.PlanName)); perr != nil {
		dcaNotPlanOwnedNotified.Delete(job.ID)
		logger.WarnCF("dca-gate", "failed to publish the unlinked-plan notice; will retry", map[string]any{
			"plan_id": owned.PlanID, "job_id": job.ID, "error": perr.Error(),
		})
	}
}

// dcaGateDeps is what the gate needs to report on a plan, and to stop one with a
// total cap. Every field is optional.
type dcaGateDeps struct {
	jobs dcaJobs
	pub  ceilingNoticePublisher
	thai func() bool
	// silence is what tells the owner that no order is coming; nil never does.
	silence *dcaSilence
	// copies writes what was sent into the session of the chat it went to.
	copies *sentCopies
}

func thaiOwner(language func() string) func() bool {
	return func() bool { return language() == intent.LanguageThai }
}

// canTell reports whether report has somewhere to send to.
func (d dcaGateDeps) canTell(job *cron.CronJob) bool {
	return d.pub != nil && job.Payload.Channel != "" && job.Payload.To != ""
}

// publish sends text to the chat the job's results go to and, once it is sent, has it
// written into that chat's session. key names a message that may be sent again (see
// sentCopies.add), "" for one that is not.
func (d dcaGateDeps) publish(ctx context.Context, job *cron.CronJob, key, text string) error {
	channel, chatID := job.Payload.Channel, job.Payload.To
	if err := d.pub.PublishOutbound(ctx, bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: text}); err != nil {
		return err
	}
	d.copies.add(key, channel, chatID, text)
	return nil
}

// report tells the owner, from code, what a plan's runs did: the receipt of each
// order and, for a capped plan, that a run never finished or that refused orders
// turned the plan off. Each is marked told only once it was published, so a failed
// publish is retried on the next tick.
func (d dcaGateDeps) report(ctx context.Context, job *cron.CronJob, cfg *config.Config, store *dca.Store, planID int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dcaNoticePublishTimeout)
	defer cancel()
	if !d.canTell(job) {
		return
	}
	plan, err := store.GetPlan(ctx, planID)
	if err != nil {
		return
	}
	thai := d.thai != nil && d.thai()
	paper := cfg.TradingRisk.PaperTradingMode
	// tell sends a message and marks it told. The mark has its own budget: a slow
	// publish must not leave it unwritten, which would send the message again.
	tell := func(key, text string, mark func(context.Context) error) {
		if err := d.publish(ctx, job, key, text); err != nil {
			logger.WarnCF("dca-gate", "failed to publish a plan notice; will retry", map[string]any{
				"plan_id": planID, "error": err.Error(),
			})
			return
		}
		mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dcaNoticePublishTimeout)
		defer cancel()
		if err := mark(mctx); err != nil {
			logger.WarnCF("dca-gate", "Could not record a plan notice", map[string]any{"plan_id": planID, "error": err.Error()})
			return
		}
		d.copies.settled(key)
	}
	claims, err := store.UnfinishedClaims(ctx, planID, true)
	if err != nil {
		logger.WarnCF("dca-gate", "Could not look for unfinished runs", map[string]any{"plan_id": planID, "error": err.Error()})
	}
	for _, id := range claims {
		tell(fmt.Sprintf("claim:%d", id), dca.RunNotFinishedText(thai, paper, plan),
			func(c context.Context) error { return store.MarkClaimTold(c, id) })
	}
	receipts, err := store.PendingReceipts(ctx, planID)
	if err != nil {
		logger.WarnCF("dca-gate", "Could not look for unsent results", map[string]any{"plan_id": planID, "error": err.Error()})
	}
	for _, r := range receipts {
		tell(fmt.Sprintf("receipt:%d:%d", r.ClaimID, r.ExecID), dca.ReceiptText(thai, plan, r),
			func(c context.Context) error { return store.ClearReceipt(c, r) })
	}
	if plan.OffNotice != "" {
		tell(fmt.Sprintf("off:%d", planID), dca.OffAfterFailuresText(thai, paper, plan),
			func(c context.Context) error { return store.ClearOffNotice(c, planID) })
	}
}

// stopIfOver switches off the job of a capped plan that will not run again, once
// there is nothing left that only its next tick could tell the owner.
func (d dcaGateDeps) stopIfOver(ctx context.Context, job *cron.CronJob, store *dca.Store, planID int64) {
	if d.jobs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dcaNoticePublishTimeout)
	defer cancel()
	plan, err := store.GetPlan(ctx, planID)
	if err != nil || plan.Enabled || plan.OffNotice != "" || !(plan.Finished() || plan.FailStreak >= dca.FailedAttemptsLimit) {
		return
	}
	// A job with no chat to publish to has nobody to tell.
	if n, err := store.OwedMessages(ctx, planID); err != nil || (n != 0 && job.Payload.Channel != "" && job.Payload.To != "") {
		return
	}
	d.jobs.EnableJob(job.ID, false)
}

// handleDCAAutoJob is the cron dispatcher for DCA plans (job name prefix "dca:").
//
// It runs enabled/expiry/period-cap and indicator-trigger checks in pure Go before
// delegating to the LLM-driven cronTool.ExecuteJob. The LLM is only woken when all
// conditions pass, avoiding token waste on the common "RSI not oversold yet" case.
//
// The in-tool checks inside execute_dca_order are kept as defense-in-depth.
func handleDCAAutoJob(
	ctx context.Context,
	job *cron.CronJob,
	cfg *config.Config,
	dcaStore *dca.Store,
	cronTool *tools.CronTool,
	deps ...dcaGateDeps,
) (string, error) {
	var d dcaGateDeps
	if len(deps) > 0 {
		d = deps[0]
	}
	// Parse plan ID from "dca:<id>:<name>".
	parts := strings.SplitN(job.Name, ":", 3)
	if len(parts) < 2 {
		return "", fmt.Errorf("dca-gate: malformed job name %q", job.Name)
	}
	planID, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return "", fmt.Errorf("dca-gate: parse plan_id from %q: %w", job.Name, err)
	}

	plan, err := dcaStore.GetPlan(ctx, planID)
	if err != nil {
		logger.DebugCF("dca-gate", "Plan not found, skipping", map[string]any{
			"plan_id": planID, "job": job.Name, "error": err.Error(),
		})
		return "plan not found", nil
	}

	// The job's name says which plan it is for, and the turn gets that plan's
	// authority. Only the job the plan itself created may carry it: a job that
	// merely has a "dca:<id>:" name (a hand-made one, or a stale one) is not run.
	if plan.CronJobID == "" || plan.CronJobID != job.ID {
		logger.WarnCF("dca-gate", "Job is not the plan's own cron job, skipping", map[string]any{
			"plan_id": planID, "job": job.Name, "job_id": job.ID, "plan_job_id": plan.CronJobID,
		})
		// An error, not a quiet success: the scheduler records it as the job's
		// LastError, so a recurring buy that has stopped is visible rather than
		// looking like a run that went fine.
		return "", &dcaJobNotPlanOwnedError{
			PlanID: planID, PlanName: plan.Name, JobName: job.Name, JobID: job.ID, RecordedJobID: plan.CronJobID,
		}
	}

	// Before the checks below, which a plan that has turned itself off does not get
	// past.
	d.report(ctx, job, cfg, dcaStore, planID)
	if plan.MaxTotalExec > 0 {
		d.stopIfOver(ctx, job, dcaStore, planID)
		if plan.Finished() {
			logger.DebugCF("dca-gate", "Plan finished, skipping", map[string]any{"plan_id": planID})
			return "plan finished", nil
		}
	}

	// Any check but one whose condition could not be read ends a run of those.
	unchecked := false
	defer func() {
		if d.silence != nil && !unchecked {
			d.silence.checked(planID)
		}
	}()

	// A plan whose mandate took over (the sync switches this job off, and records it
	// first) is executed by the dca.execute workflow; this job must not also buy.
	if cfg.Proactive.Effective().Mandates {
		if _, promoted, _ := dcaStore.PromotedMandate(ctx, planID); promoted {
			logger.DebugCF("dca-gate", "Plan is executed by its mandate, skipping", map[string]any{"plan_id": planID})
			return "executed by the mandate path", nil
		}
	}

	if !plan.Enabled {
		logger.DebugCF("dca-gate", "Plan disabled, skipping", map[string]any{"plan_id": planID})
		return "plan disabled", nil
	}

	if plan.EndDate != nil && processNow().After(*plan.EndDate) {
		logger.DebugCF("dca-gate", "Plan expired, skipping", map[string]any{
			"plan_id": planID, "end_date": plan.EndDate.Format("2006-01-02"),
		})
		return "plan expired", nil
	}

	// Period-cap guardrail — mirrors dca_execute_order.go:74-85.
	if plan.ExecPeriod != "" && plan.MaxExecPerPeriod > 0 {
		count, err := dcaStore.CountExecutionsInPeriod(ctx, planID, plan.ExecPeriod)
		if err != nil {
			logger.WarnCF("dca-gate", "Period-cap check failed", map[string]any{
				"plan_id": planID, "error": err.Error(),
			})
			// Proceed to LLM on check failure; the tool will enforce the cap.
		} else if count >= plan.MaxExecPerPeriod {
			logger.DebugCF("dca-gate", "Period cap reached, skipping", map[string]any{
				"plan_id": planID, "count": count, "max": plan.MaxExecPerPeriod, "period": plan.ExecPeriod,
			})
			return "period cap reached", nil
		}
	}

	// Indicator trigger gate — mirrors dca_execute_order.go:98-109.
	if plan.Trigger != nil {
		p, err := broker.CreateProviderForAccount(plan.Provider, plan.Account, cfg)
		if err != nil {
			unchecked = true
			d.notChecked(ctx, job, cfg, dcaStore, plan, true)
			return "", fmt.Errorf("dca-gate: create provider %q: %w", plan.Provider, err)
		}
		md, ok := p.(broker.MarketDataProvider)
		if !ok {
			unchecked = true
			d.notChecked(ctx, job, cfg, dcaStore, plan, false)
			return "", fmt.Errorf("dca-gate: provider %q does not support market data", plan.Provider)
		}

		j, err := dca.EvaluatePlanTrigger(ctx, plan, md, processNow())
		if err != nil || !j.Judged && j.BarEnd.IsZero() {
			unchecked = true
			d.notChecked(ctx, job, cfg, dcaStore, plan, false)
		}
		if err != nil {
			return "", fmt.Errorf("dca-gate: trigger evaluation for plan %d: %w", planID, err)
		}
		if !j.Judged {
			logger.DebugCF("dca-gate", "No closed candle recent enough, not judged", map[string]any{"plan_id": planID})
			if !j.BarEnd.IsZero() {
				d.noNewCandles(ctx, job, cfg, dcaStore, plan, p.Category(), j.BarEnd)
			}
			return "condition not judged", nil
		}
		if j.BarMS > 0 {
			// The tool enforces this too; here it saves a model turn.
			if done, err := dcaStore.BarClaimed(ctx, planID, j.BarMS); err == nil && done {
				return "already acted on this candle", nil
			}
		}
		if !j.Met {
			logger.DebugCF("dca-gate", "Trigger condition not met, skipping LLM", map[string]any{
				"plan_id":    planID,
				"market":     plan.ConditionSymbol(),
				"expression": plan.Trigger.Expression,
				"snapshot":   j.Snapshot.FormatSnapshot(),
			})
			return "condition not met", nil
		}
		logger.DebugCF("dca-gate", "Trigger condition met, delegating to agent", map[string]any{
			"plan_id":    planID,
			"expression": plan.Trigger.Expression,
		})
	}

	if cronTool == nil {
		d.notPlaced(ctx, job, cfg, dcaStore, planID, dca.ToolOff)
		return "", fmt.Errorf("dca-gate: no cronTool configured for plan %d", planID)
	}
	// The turn may execute this plan and no other: execute_dca_order checks the
	// plan_id it is given against this scope.
	scope := tools.AutomationScope{JobName: job.Name, DCAPlanID: planID}
	var res string
	if d.canTell(job) {
		res, err = d.runReported(ctx, job, cfg, dcaStore, cronTool, plan)
	} else {
		res, err = cronTool.ExecuteJob(tools.WithAutomationScope(ctx, scope), job)
	}
	if plan.MaxTotalExec > 0 {
		d.stopIfOver(ctx, job, dcaStore, planID)
	}
	return res, err
}
