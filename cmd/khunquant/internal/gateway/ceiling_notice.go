package gateway

import (
	"context"
	"fmt"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// ceilingNoticePublisher is the part of the message bus the notice needs.
type ceilingNoticePublisher interface {
	PublishOutbound(ctx context.Context, msg bus.OutboundMessage) error
}

// ceilingNoticeStore is the part of the cron service the notice needs.
type ceilingNoticeStore interface {
	ListJobs(includeDisabled bool) []cron.CronJob
	MarkCeilingNotified(jobID string) error
}

// ceilingNoticeMessage is the one message a generic scheduled agent job gets when the
// autonomous tool ceiling takes effect. Its text says what the owner can do, so all of it
// stays under the agent's words. The name of the job is what somebody typed.
func ceilingNoticeMessage(thai bool, jobName string) wording.Message {
	m := wording.Message{
		Text: fmt.Sprintf(
			"Scheduled task '%s' now runs with read-and-notify tools only: it can no longer trade, "+
				"change plans or schedules, run commands or use MCP tools. "+
				"For recurring buys, create a DCA plan (ask me \"create a DCA plan\").",
			jobName),
		Facts: "a scheduled task now runs with read-and-notify tools only · it can no longer trade, change plans or schedules, " +
			"run commands or use MCP tools · a DCA plan does recurring buys",
		Outside: []wording.Field{{Text: jobName}},
		Whole:   true,
		Say:     [][]string{{"no longer", "can't", "cannot", "can only", "only", "won't", "ไม่ได้", "เท่านั้น", "เฉพาะ", "แค่"}},
		Per:     "the tool ceiling",
	}
	if thai {
		m.Text = fmt.Sprintf("งานที่ตั้งเวลาไว้ '%s' ตอนนี้ใช้ได้เฉพาะเครื่องมืออ่านข้อมูลและแจ้งเตือน จะเทรด แก้แผนหรือตารางเวลา รันคำสั่ง หรือใช้เครื่องมือ MCP ไม่ได้แล้วครับ "+
			"ถ้าต้องการซื้อเป็นประจำ ให้สร้างแผน DCA (บอกผมว่า \"สร้างแผน DCA\")", jobName)
		m.Facts = "งานที่ตั้งเวลาไว้ใช้ได้เฉพาะเครื่องมืออ่านข้อมูลและแจ้งเตือน · เทรด แก้แผนหรือตารางเวลา รันคำสั่ง หรือใช้เครื่องมือ MCP ไม่ได้แล้ว · ซื้อเป็นประจำใช้แผน DCA ได้"
	}
	return m
}

// isGenericAgentJob reports whether a job is an ordinary scheduled agent turn:
// one that runs through the model (the same test CronTool.ExecuteJob applies:
// no command, and either not deliver-only or a directive) and that no code-driven
// handler owns. Alerts, DCA and delta-neutral jobs are dispatched by name and
// are not affected by what the ceiling takes away.
func isGenericAgentJob(job cron.CronJob) bool {
	for _, prefix := range tools.ReservedJobNamePrefixes {
		if strings.HasPrefix(job.Name, prefix) {
			return false
		}
	}
	if job.Payload.Command != "" {
		return false
	}
	return !job.Payload.Deliver || job.Payload.Type == "directive"
}

// sendCeilingNotices tells the owner of each enabled generic scheduled agent job,
// once, that the job now runs under the autonomous tool ceiling. The send is
// recorded in the job's persisted state, so it is never repeated; a failed
// publish (or a failed save of the record) leaves the job unmarked and the
// notice is retried on the next start. Jobs with no delivery target cannot be
// told anything and are left for a later start.
//
// It is the cron.SetOnStarted callback, so the gateway does not wait for it. Once ctx ends no
// further job is told: the next start does it.
func (n *systemNotices) sendCeilingNotices(ctx context.Context, store ceilingNoticeStore) {
	if n.pub == nil || store == nil {
		return
	}
	for _, job := range store.ListJobs(false) {
		if job.State.NotifiedCeilingV1 || !isGenericAgentJob(job) {
			continue
		}
		if job.Payload.Channel == "" || job.Payload.To == "" {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if err := n.send(ctx, job, ceilingNoticeMessage(n.isThai(), job.Name)); err != nil {
			logger.WarnCF("cron", "failed to publish tool-ceiling notice; will retry on next start", map[string]any{
				"job_id": job.ID, "error": err.Error(),
			})
			continue
		}
		if err := store.MarkCeilingNotified(job.ID); err != nil {
			logger.WarnCF("cron", "failed to record tool-ceiling notice", map[string]any{
				"job_id": job.ID, "error": err.Error(),
			})
		}
	}
}
