package gateway

import (
	"context"
	"fmt"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// systemNoticePublishTimeout bounds the publish of each notice of the scheduler.
const systemNoticePublishTimeout = 5 * time.Second

// cronOptionsFromConfig maps tools.cron.* onto the scheduler options.
func cronOptionsFromConfig(cfg *config.Config) cron.Options {
	c := cfg.Tools.Cron
	opts := cron.DefaultOptions()
	if c.Workers > 0 {
		opts.Workers = c.Workers
	}
	opts.MisfireGrace = time.Duration(max(c.MisfireGraceMinutes, 0)) * time.Minute
	opts.JobTimeout = time.Duration(max(c.JobTimeoutMinutes, 0)) * time.Minute
	return opts
}

// systemNotices sends what the scheduler itself has to say when it starts, to the chat each
// job names. pub is nil when there is no bus; the rest is optional.
//
// A start can have many of a kind at once, and a model would say the same of each. So the
// agent writes the first of a kind that goes to the owner, and code the others.
type systemNotices struct {
	pub    ceilingNoticePublisher
	desk   *wording.Desk // who writes; nil is code
	thai   func() bool
	copies *sentCopies // the session of the chat it goes to

	asked map[string]bool // kinds of notice (Message.Per) a model was asked for
}

func (n *systemNotices) isThai() bool { return n.thai != nil && n.thai() }

// send has m written, sends it to the job's chat and, once it is sent, has it written into
// that chat's session. The words are waited for on ctx, the send has a time of its own.
func (n *systemNotices) send(ctx context.Context, job cron.CronJob, m wording.Message) error {
	m.Kind, m.Channel, m.ChatID = wording.System, job.Payload.Channel, job.Payload.To
	m.AtOnce = m.AtOnce || n.asked[m.Per]
	w, err := n.desk.Write(ctx, m)
	if err != nil {
		return err
	}
	if w.Words != "" || w.Why != "" && w.Why != wording.ReasonOtherChat {
		if n.asked == nil {
			n.asked = map[string]bool{}
		}
		n.asked[m.Per] = true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), systemNoticePublishTimeout)
	defer cancel()
	if err := n.pub.PublishOutbound(ctx, bus.OutboundMessage{Channel: m.Channel, ChatID: m.ChatID, Content: w.Text}); err != nil {
		return err
	}
	n.desk.Sent(w, m.Kind)
	n.copies.sent(m, w)
	return nil
}

// missed is the cron.SetOnMissed callback: one message to the job's own channel and chat.
// Jobs without a delivery target are only logged. again says that an earlier start could not
// send it: then code writes it.
func (n *systemNotices) missed(ctx context.Context, job cron.CronJob, again bool) error {
	logger.WarnCF("cron", "scheduled task missed while offline", map[string]any{
		"job_id": job.ID, "name": job.Name,
	})
	if n.pub == nil || job.Payload.Channel == "" || job.Payload.To == "" {
		return nil
	}
	m := missedJobMessage(n.isThai(), job, processNow())
	m.AtOnce = again
	if err := n.send(ctx, job, m); err != nil {
		logger.WarnCF("cron", "failed to publish missed-task notice; will retry on next start", map[string]any{
			"job_id": job.ID, "error": err.Error(),
		})
		return err
	}
	return nil
}

// missedJobMessage is the notice for a one-shot job that was due while the assistant was
// offline and is now disabled. The name of the job is what somebody typed.
func missedJobMessage(thai bool, job cron.CronJob, now time.Time) wording.Message {
	due, dueFact := "unknown time", "at an unknown time"
	if thai {
		due, dueFact = "ไม่ทราบเวลา", "ไม่ทราบเวลา"
	}
	if job.Schedule.AtMS != nil {
		loc := time.Local
		if job.Schedule.TZ != "" {
			if l, err := time.LoadLocation(job.Schedule.TZ); err == nil {
				loc = l
			}
		}
		at := time.UnixMilli(*job.Schedule.AtMS).In(loc)
		dueFact = triggers.When(thai, at, now)
		if due = at.Format("2006-01-02 15:04 MST"); thai {
			due = dueFact
		}
	}
	m := wording.Message{
		Text: fmt.Sprintf(
			"Scheduled task '%s' was missed while the assistant was offline (due %s) and has been disabled.",
			job.Name, due,
		),
		Facts:   "a scheduled task was missed because the assistant was offline · due " + dueFact + " · switched off now",
		Outside: []wording.Field{{Label: "Task:", Text: job.Name}},
		Say: [][]string{{
			"missed", "missing", "not run", "didn't run", "did not run", "not go off", "didn't go off", "not happen", "didn't happen", "skipped",
			"ไม่ได้ทำ", "ไม่ได้รัน", "ไม่ทำงาน", "ไม่ได้เริ่ม", "ไม่ได้เตือน", "พลาด",
		}},
		Per: "missed tasks",
	}
	if thai {
		m.Text = fmt.Sprintf("งานที่ตั้งเวลาไว้ '%s' ไม่ได้ทำงาน เพราะผู้ช่วยออฟไลน์อยู่ตอนถึงเวลา (ครบกำหนด %s) และถูกปิดไปแล้วครับ", job.Name, due)
		m.Facts = "งานที่ตั้งเวลาไว้ไม่ได้ทำงาน เพราะผู้ช่วยออฟไลน์ · ครบกำหนด " + dueFact + " · ปิดไปแล้ว"
		m.Outside[0].Label = "งาน:"
	}
	return m
}
