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
	why, last := jobFailureWords(thai, err)
	if next.After(now) {
		loc := time.Local
		if job.Schedule.TZ != "" {
			if l, lerr := time.LoadLocation(job.Schedule.TZ); lerr == nil {
				loc = l
			}
		}
		when := nextRunText(thai, next.In(loc), now, time.Local)
		if thai {
			last = "รอบถัดไป " + when + " " + last
		} else {
			last = "The next run is " + when + ". " + last
		}
	}
	if thai {
		return fmt.Sprintf("งาน '%s' รอบนี้ยังไม่ได้ผลลัพธ์ครับ เพราะ%s\n%s", name, why, last)
	}
	return fmt.Sprintf("The scheduled task '%s' did not get its result this time, because %s.\n%s", name, why, last)
}

var thaiShortMonths = [...]string{
	"ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค.",
}

// nextRunText says when t is, as a person says it at now, in t's zone. The zone is named
// only when its clock differs from that of the machine.
func nextRunText(thai bool, t, now time.Time, machine *time.Location) string {
	now = now.In(t.Location())
	clock := t.Format("15:04")
	sameDay := func(d time.Time) bool { return t.Year() == d.Year() && t.YearDay() == d.YearDay() }
	day := t.Format("2 Jan")
	if thai {
		day = fmt.Sprintf("%d %s", t.Day(), thaiShortMonths[t.Month()-1])
	}
	if t.Year() != now.Year() {
		day += t.Format(" 2006")
	}
	var out string
	switch {
	case thai:
		out = clock + " น."
		if sameDay(now.AddDate(0, 0, 1)) {
			out = "พรุ่งนี้ " + out
		} else if !sameDay(now) {
			out = day + " " + out
		}
	case sameDay(now):
		out = "at " + clock
	case sameDay(now.AddDate(0, 0, 1)):
		out = "tomorrow at " + clock
	default:
		out = "on " + day + " at " + clock
	}
	_, there := t.Zone()
	if _, here := t.In(machine).Zone(); there != here {
		out += " " + t.Format("MST")
	}
	return out
}

// jobFailureWords says in plain words why the run failed, and what the owner can do now.
// The error itself is never shown: it is in the job's record and the log.
func jobFailureWords(thai bool, err error) (why, then string) {
	say := func(en, th string) string {
		if thai {
			return th
		}
		return en
	}
	// Asking again is no use until somebody, or the quota's reset, has put it right.
	stuck := func(en, th string) string {
		return say("Until "+en+" I cannot answer. If you need it sooner, you can pick another model in the settings.",
			"ระหว่างนี้ผมจะยังตอบอะไรไม่ได้จนกว่า"+th+" ถ้ารีบใช้ เปลี่ยนโมเดลในหน้าตั้งค่าได้ครับ")
	}
	ask := say("If you want it now, just ask me.", "ถ้าอยากได้ตอนนี้เลย พิมพ์บอกผมได้ครับ")
	// The job's error carries the friendly text; what it wraps says what happened.
	if cause := errors.Unwrap(err); cause != nil {
		err = cause
	}
	reason, spent := providers.Diagnose(err)
	switch {
	case spent:
		return say("the AI model's usage quota is used up", "โควตาใช้งานโมเดล AI หมดแล้ว"),
			stuck("the quota resets", "โควตาจะรีเซ็ต")
	case reason == providers.FailoverOverloaded || reason == providers.FailoverRateLimit:
		return say("the AI model was too busy", "โมเดล AI มีคนใช้งานเยอะจนตอบไม่ทัน"), ask
	case reason == providers.FailoverTimeout:
		return say("the AI model took too long to answer", "โมเดล AI ใช้เวลาตอบนานเกินไป"), ask
	case reason == providers.FailoverNetwork:
		return say("the AI model could not be reached over the network", "เชื่อมต่อกับโมเดล AI ไม่ได้"), ask
	case reason == providers.FailoverAuth:
		return say("the sign-in to the AI model no longer works", "การเข้าสู่ระบบของโมเดล AI ใช้ไม่ได้แล้ว"),
			stuck("it is signed in again", "จะล็อกอินใหม่")
	case reason == providers.FailoverBilling:
		return say("the AI model's account is out of credit", "บัญชีโมเดล AI เครดิตหมดหรือมีปัญหาการชำระเงิน"),
			stuck("the credit or payment is sorted out", "จะแก้เรื่องเครดิตหรือการชำระเงิน")
	case reason == providers.FailoverContextOverflow:
		return say("there was more to read than the AI model can take", "ข้อมูลยาวเกินกว่าที่โมเดล AI รับได้"),
			say("Asking now would fail the same way; try splitting the task into smaller ones.",
				"ถ้าสั่งตอนนี้ก็จะไม่ผ่านเหมือนกัน ลองแบ่งงานนี้เป็นงานย่อย ๆ ได้ครับ")
	}
	return say("something went wrong while it ran", "มีข้อผิดพลาดระหว่างทำงาน"), ask
}
