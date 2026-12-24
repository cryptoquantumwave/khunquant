package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
)

type noticeSink struct {
	texts []string
	fail  bool
}

func (s *noticeSink) PublishOutbound(_ context.Context, m bus.OutboundMessage) error {
	if s.fail {
		return errors.New("channel down")
	}
	s.texts = append(s.texts, m.Content)
	return nil
}

// A run that dies between taking an execution and recording its order leaves the
// plan off. After a restart nothing is run, and the owner is told once.
func TestDCAGate_UnfinishedRunAfterRestart(t *testing.T) {
	ws := t.TempDir()
	ctx := context.Background()
	now := time.Now().UTC()
	open := func() (*dca.Store, *cron.CronService) {
		s, err := dca.NewStore(ws)
		if err != nil {
			t.Fatal(err)
		}
		s.SetClock(func() time.Time { return now })
		return s, cron.NewCronService(filepath.Join(ws, "jobs.json"), nil)
	}
	store, jobs := open()
	plan := &dca.Plan{Name: "once", Provider: "x", Symbol: "SUI/THB", Side: "sell", AmountPerOrder: 300,
		FrequencyExpr: "1 * * * *", Timezone: "UTC", Enabled: true, MaxTotalExec: 1, StartDate: now, CreatedAt: now, UpdatedAt: now}
	id, err := store.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	job, err := jobs.AddJob("dca:1:once", cron.CronSchedule{Kind: "cron", Expr: "1 * * * *", TZ: "UTC"}, "run", false, "telegram", "owner")
	if err != nil {
		t.Fatal(err)
	}
	plan.CronJobID = job.ID
	if err := store.UpdatePlan(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if claim, err := store.Claim(ctx, id, 0); err != nil || claim == 0 {
		t.Fatalf("claim = %d, %v", claim, err)
	}
	store.Close() // the process dies here

	store, jobs = open()
	t.Cleanup(func() { store.Close() })
	sink := &noticeSink{}
	tick := func() string {
		t.Helper()
		// A nil cron tool: reaching the model turn would be an error.
		out, err := handleDCAAutoJob(ctx, job, config.DefaultConfig(), store, nil, dcaGateDeps{jobs: jobs, pub: sink})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if tick(); len(sink.texts) != 0 || !jobs.GetJob(job.ID).Enabled {
		t.Fatalf("a claim this young may be running: %v", sink.texts)
	}
	now = now.Add(dca.ClaimStaleAfter)
	sink.fail = true
	if tick(); !jobs.GetJob(job.ID).Enabled {
		t.Fatal("the job stopped before the owner was told")
	}
	sink.fail = false
	if out := tick(); out != "plan finished" {
		t.Fatalf("tick = %q", out)
	}
	tick()
	if len(sink.texts) != 1 || !strings.Contains(sink.texts[0], "did not finish") || !strings.Contains(sink.texts[0], "1 of 1") {
		t.Fatalf("notices = %v", sink.texts)
	}
	if jobs.GetJob(job.ID).Enabled {
		t.Error("the job is still on")
	}
}

// A plan given a total cap is never moved to a mandate, whose workflow buys by a
// path that takes no claim.
func TestMandateSync_LeavesACappedPlanOnItsJob(t *testing.T) {
	r := newMandateRig(t)
	r.approve(r.ask())
	p, err := r.store.GetPlan(context.Background(), r.plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxTotalExec = 2
	if err := r.store.UpdatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if !r.jobs.enabled("job1") || r.sync.shared.promotedMandate(r.plan.ID) != "" {
		t.Fatal("a capped plan was promoted")
	}
}

// Three refused orders turn a plan off: the gate tells the owner why, once, in
// their language, and stops the job.
func TestDCAGate_TurnedOffAfterFailures(t *testing.T) {
	ctx := context.Background()
	store, err := dca.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	jobs := cron.NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	job, err := jobs.AddJob("dca:1:once", cron.CronSchedule{Kind: "cron", Expr: "1 * * * *", TZ: "UTC"}, "run", false, "telegram", "owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	id, err := store.SavePlan(ctx, &dca.Plan{Name: "once", Provider: "x", Symbol: "SUI/THB", Side: "sell", AmountPerOrder: 300,
		FrequencyExpr: "1 * * * *", Timezone: "UTC", CronJobID: job.ID, Enabled: true, MaxTotalExec: 1,
		StartDate: now, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	for range dca.FailedAttemptsLimit {
		claim, err := store.Claim(ctx, id, 0)
		if err != nil || claim == 0 {
			t.Fatalf("claim = %d, %v", claim, err)
		}
		if _, err := store.SaveExecutionTx(ctx, &dca.Execution{PlanID: id, ExecutedAt: now, Symbol: "SUI/THB", Provider: "x",
			Status: "failed", CreatedAt: now, ClaimID: claim, ReleaseClaim: true, ClaimFailure: "InsufficientFunds"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	sink := &noticeSink{}
	for range 2 {
		out, err := handleDCAAutoJob(ctx, job, config.DefaultConfig(), store, nil,
			dcaGateDeps{jobs: jobs, pub: sink, thai: func() bool { return true }})
		if err != nil || out != "plan disabled" {
			t.Fatalf("tick = %q, %v", out, err)
		}
	}
	want := "แผน DCA 1 (ขาย SUI/THB) ปิดตัวเองแล้ว หลังส่งคำสั่งไม่สำเร็จติดกัน 3 ครั้ง สาเหตุล่าสุด: ยอดคงเหลือไม่พอ (InsufficientFunds) " +
		"จะไม่มีการส่งคำสั่งอีก กรุณาตรวจบัญชี แล้วบอกฉันให้เปิดแผนอีกครั้ง"
	if len(sink.texts) != 1 || sink.texts[0] != want {
		t.Fatalf("notices = %q", sink.texts)
	}
	if jobs.GetJob(job.ID).Enabled {
		t.Error("the job is still on")
	}
}
