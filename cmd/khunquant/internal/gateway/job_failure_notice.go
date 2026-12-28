package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/constants"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/utils"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// The owner's job names are often the whole prompt.
const jobNameRunes = 60

// failureNoticeStore is the part of the cron service the notice needs.
type failureNoticeStore interface {
	ListJobs(includeDisabled bool) []cron.CronJob
	MarkFailureTold(jobID string) error
	Stopping() bool
}

// jobFailed tells the owner that a scheduled agent job brought no result: once for a
// streak of failures, which a run that works ends. job is as it was before this run.
// Code writes it, because the model is usually what failed. Jobs with a handler of their
// own (alerts, DCA, delta-neutral) have their own receipts.
func (n *systemNotices) jobFailed(ctx context.Context, store failureNoticeStore, job *cron.CronJob, err error) {
	channel, chatID := job.Payload.Channel, job.Payload.To
	if err == nil || n.pub == nil || job.State.FailureTold || !isGenericAgentJob(*job) ||
		chatID == "" || channel == "" || constants.IsInternalChannel(channel) {
		return
	}
	// Ended by a reload, a shutdown or the owner's /stop: not a failure.
	if store.Stopping() || errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) ||
		errors.Is(err, cognition.ErrStopped) || errors.Is(err, cognition.ErrCancelled) {
		return
	}
	if tools.ResultSent(err) {
		return // the turn had sent to this chat already
	}

	// Read again: a long run may have skipped the slot that was next when it started.
	var next time.Time
	for _, j := range store.ListJobs(true) {
		if j.ID == job.ID && j.Enabled && j.Schedule.Kind != "at" && j.State.NextRunAtMS != nil {
			next = time.UnixMilli(*j.State.NextRunAtMS)
		}
	}
	m := wording.Message{
		Kind: wording.ModelFailure, Channel: channel, ChatID: chatID,
		Text: jobFailedText(n.isThai(), *job, err, next, processNow()),
	}
	// The job's own time may be what ran out.
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), systemNoticePublishTimeout)
	defer cancel()
	if perr := n.pub.PublishOutbound(pubCtx, bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: m.Text}); perr != nil {
		logger.WarnCF("cron", "failed to tell of a failed job; the next failure tries again",
			map[string]any{"job_id": job.ID, "error": perr.Error()})
		return
	}
	n.copies.sent(m, wording.Written{Text: m.Text}) // so that "run it now" is understood
	if serr := store.MarkFailureTold(job.ID); serr != nil {
		logger.WarnCF("cron", "failed to record that a job failure was told of",
			map[string]any{"job_id": job.ID, "error": serr.Error()})
	}
}

// jobFailedText is the notice. next is zero when the job has no further run.
func jobFailedText(thai bool, job cron.CronJob, err error, next, now time.Time) string {
	name := utils.Truncate(strings.Join(strings.Fields(job.Name), " "), jobNameRunes)
	when := ""
	if next.After(now) {
		loc := time.Local
		if job.Schedule.TZ != "" {
			if l, lerr := time.LoadLocation(job.Schedule.TZ); lerr == nil {
				loc = l
			}
		}
		when = triggers.When(thai, next.In(loc), now)
	}
	why := jobFailureReason(thai, err)
	if thai {
		text := fmt.Sprintf("งาน '%s' รอบนี้ยังไม่ได้ผลลัพธ์ครับ เพราะ%s\n", name, why)
		if when != "" {
			text += "รอบถัดไป " + when + " "
		}
		return text + "ถ้าอยากได้ตอนนี้เลย พิมพ์บอกผมได้ครับ"
	}
	text := fmt.Sprintf("The scheduled task '%s' did not get its result this time, because %s.\n", name, why)
	if when != "" {
		text += "The next run is " + when + ". "
	}
	return text + "If you want it now, just ask me."
}

// jobFailureReason says in plain words why the run failed. The error itself is never shown:
// it is in the job's record and the log.
func jobFailureReason(thai bool, err error) string {
	say := func(en, th string) string {
		if thai {
			return th
		}
		return en
	}
	// The job's error carries the friendly text; what it wraps says what happened.
	if cause := errors.Unwrap(err); cause != nil {
		err = cause
	}
	reason, spent := providers.Diagnose(err)
	switch {
	case spent:
		return say("the AI model's usage quota is used up until it resets", "โควตาใช้งานโมเดล AI หมดแล้ว ต้องรอให้โควตารีเซ็ต")
	case reason == providers.FailoverOverloaded || reason == providers.FailoverRateLimit:
		return say("the AI model was too busy", "โมเดล AI มีคนใช้งานเยอะจนตอบไม่ทัน")
	case reason == providers.FailoverTimeout:
		return say("the AI model took too long to answer", "โมเดล AI ใช้เวลาตอบนานเกินไป")
	case reason == providers.FailoverNetwork:
		return say("the AI model could not be reached over the network", "เชื่อมต่อกับโมเดล AI ไม่ได้")
	case reason == providers.FailoverAuth:
		return say("the sign-in to the AI model no longer works and needs to be done again",
			"การเข้าสู่ระบบของโมเดล AI ใช้ไม่ได้แล้ว ต้องล็อกอินใหม่")
	case reason == providers.FailoverBilling:
		return say("the AI model's account is out of credit", "บัญชีโมเดล AI เครดิตหมดหรือมีปัญหาการชำระเงิน")
	case reason == providers.FailoverContextOverflow:
		return say("there was more to read than the AI model can take", "ข้อมูลยาวเกินกว่าที่โมเดล AI รับได้")
	}
	return say("something went wrong while it ran", "มีข้อผิดพลาดระหว่างทำงาน")
}
