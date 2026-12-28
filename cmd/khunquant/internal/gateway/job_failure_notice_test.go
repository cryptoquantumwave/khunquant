package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

var errDayQuota = errors.New(`API request failed:
  Status: 429
  Body:   {"error":{"message":"Rate limit exceeded: free-models-per-day. Add 10 credits to unlock 1000 free model requests per day","code":429}}`)

// jobModel fails with errDayQuota while broken, and blocks until the turn ends while stuck.
// With reports set it first sends the report itself, through the message tool.
type jobModel struct {
	broken, stuck, reports atomic.Bool
	entered                chan struct{}
}

func (m *jobModel) Chat(ctx context.Context, _ []providers.Message, _ []providers.ToolDefinition, _ string, _ map[string]any) (*providers.LLMResponse, error) {
	if m.stuck.Load() {
		m.entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if m.reports.CompareAndSwap(true, false) {
		return &providers.LLMResponse{ToolCalls: []providers.ToolCall{{
			ID: "t1", Type: "function", Name: "message", Arguments: map[string]any{"content": "the report"},
		}}, FinishReason: "tool_calls"}, nil
	}
	if m.broken.Load() {
		return nil, errDayQuota
	}
	return &providers.LLMResponse{Content: "report"}, nil
}

func (m *jobModel) GetDefaultModel() string { return "noop" }

type jobGateway struct {
	t         *testing.T
	workspace string
	model     *jobModel
	bus       *bus.MessageBus
	al        *agent.AgentLoop
	svc       *cron.CronService
}

// start builds the gateway's scheduler on the workspace's job store, as a (re)start does.
func (g *jobGateway) start() {
	g.t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = g.workspace
	g.bus = bus.NewMessageBus()
	g.al = agent.NewAgentLoop(cfg, g.bus, g.model)
	g.svc, _ = setupCronTool(g.al, g.bus, g.workspace, true, 0, cfg, cronHooks{Thai: func() bool { return true }})
	g.svc.SetOptions(cron.Options{Workers: 1, MisfireGrace: time.Minute, StopTimeout: 100 * time.Millisecond})
	if err := g.svc.Start(); err != nil {
		g.t.Fatal(err)
	}
}

func (g *jobGateway) stop() {
	g.svc.Stop()
	g.al.Close()
	g.bus.Close()
}

// run runs the job now and returns what was sent to its chat.
func (g *jobGateway) run(id string) []string {
	g.t.Helper()
	before := g.job(id).State.LastRunAtMS
	time.Sleep(2 * time.Millisecond) // a later LastRunAtMS tells the run is recorded
	if err := g.svc.RunJobNow(id); err != nil {
		g.t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s := g.job(id).State
		if !s.Running && s.LastRunAtMS != nil && (before == nil || *s.LastRunAtMS != *before) {
			return g.sent()
		}
		if time.Now().After(deadline) {
			g.t.Fatal("the job did not finish")
		}
	}
}

func (g *jobGateway) sent() (out []string) {
	for {
		select {
		case m := <-g.bus.OutboundChan():
			if m.Channel != "telegram" || m.ChatID != "chat-1" {
				g.t.Fatalf("sent to %s/%s", m.Channel, m.ChatID)
			}
			out = append(out, m.Content)
		default:
			return out
		}
	}
}

func (g *jobGateway) job(id string) cron.CronJob {
	for _, j := range g.svc.ListJobs(true) {
		if j.ID == id {
			return j
		}
	}
	g.t.Fatalf("no job %s", id)
	return cron.CronJob{}
}

func newJobGateway(t *testing.T, names ...string) (*jobGateway, []string) {
	t.Helper()
	g := &jobGateway{t: t, workspace: t.TempDir(), model: &jobModel{entered: make(chan struct{}, 1)}}
	seed := cron.NewCronService(filepath.Join(g.workspace, "cron", "jobs.json"), nil)
	var ids []string
	for _, name := range names {
		j, err := seed.AddJob(name, cron.CronSchedule{Kind: "cron", Expr: "0 */4 * * *", TZ: "Asia/Bangkok"},
			"report", false, "telegram", "chat-1")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, j.ID)
		if err := seed.MarkCeilingNotified(j.ID); err != nil {
			t.Fatal(err)
		}
	}
	return g, ids
}

// missSlot makes the stored job's next run one that passed long ago.
func missSlot(t *testing.T, workspace string) {
	t.Helper()
	path := filepath.Join(workspace, "cron", "jobs.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var store cron.CronStore
	if err := json.Unmarshal(raw, &store); err != nil || len(store.Jobs) == 0 {
		t.Fatalf("store: %v", err)
	}
	past := time.Now().Add(-5 * time.Hour).UnixMilli()
	store.Jobs[0].State.NextRunAtMS = &past
	raw, _ = json.Marshal(store)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledJobFailure_ToldOncePerStreak(t *testing.T) {
	g, ids := newJobGateway(t, "สรุปพอร์ตทุก 4 ชั่วโมง")
	g.model.broken.Store(true)
	g.start()

	first := g.run(ids[0])
	g.stop()
	missSlot(t, g.workspace) // the restart finds a slot it missed, between failures 1 and 2
	g.start()
	if s := g.job(ids[0]).State.LastStatus; s != cron.StatusMissed {
		t.Fatalf("status after the restart = %q", s)
	}
	second, third := g.run(ids[0]), g.run(ids[0])
	g.model.broken.Store(false)
	ok := g.run(ids[0])
	g.model.broken.Store(true)
	again := g.run(ids[0])
	defer g.stop()

	if len(first) != 1 || len(second)+len(third) != 0 || len(again) != 1 {
		t.Fatalf("sent: %q, %q, %q, then %q", first, second, third, again)
	}
	if len(ok) != 1 || ok[0] != "report" {
		t.Errorf("the good run sent %q", ok)
	}
	next := time.UnixMilli(*g.job(ids[0]).State.NextRunAtMS)
	t.Logf("notice:\n%s", again[0])
	for _, want := range []string{"สรุปพอร์ตทุก 4 ชั่วโมง", "โควตา", "รอบถัดไป", "เปลี่ยนโมเดล", next.In(mustZone(t, "Asia/Bangkok")).Format("15:04")} {
		if !strings.Contains(again[0], want) {
			t.Errorf("the notice lacks %q: %s", want, again[0])
		}
	}
	for _, bad := range []string{"429", "free-models", "API", ids[0]} {
		if strings.Contains(again[0], bad) {
			t.Errorf("the notice shows %q: %s", bad, again[0])
		}
	}
	if e := g.job(ids[0]).State.LastError; e == "" {
		t.Error("the job keeps no error for `cron list`")
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestScheduledJobFailure_HandledJobsAndReloadSayNothingMore(t *testing.T) {
	g, ids := newJobGateway(t, "dca:99:x", "dn:99:x", "morning brief")
	g.model.broken.Store(true)
	g.start()
	for _, id := range ids[:2] {
		for _, m := range g.run(id) {
			if strings.Contains(m, "โควตา") {
				t.Errorf("a handled job got the generic notice: %s", m)
			}
		}
	}

	// A run cut off by the gateway stopping is no failure.
	g.model.stuck.Store(true)
	if err := g.svc.RunJobNow(ids[2]); err != nil {
		t.Fatal(err)
	}
	select {
	case <-g.model.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not reach the model")
	}
	g.svc.Stop()
	time.Sleep(200 * time.Millisecond)
	if got := g.sent(); len(got) != 0 {
		t.Errorf("a stopped run sent %q", got)
	}
	g.al.Close()
	g.bus.Close()
}

// A turn that sent its report and failed afterwards is not told of as one with no result.
func TestScheduledJobFailure_AfterTheReportWasSent(t *testing.T) {
	g, ids := newJobGateway(t, "morning brief")
	g.model.broken.Store(true)
	g.model.reports.Store(true)
	g.start()
	defer g.stop()

	if got := g.run(ids[0]); len(got) != 1 || got[0] != "the report" {
		t.Fatalf("sent %q, want the report alone", got)
	}
	// The streak was not told of, so the next run with nothing to show is.
	if got := g.run(ids[0]); len(got) != 1 || !strings.Contains(got[0], "morning brief") {
		t.Errorf("sent %q, want the notice", got)
	}
}

func TestJobFailed_WhoIsToldAndWhat(t *testing.T) {
	bangkok := mustZone(t, "Asia/Bangkok")
	now := time.Date(2026, 3, 5, 16, 0, 0, 0, bangkok)
	next := time.Date(2026, 3, 5, 20, 0, 0, 0, bangkok)
	job := cron.CronJob{
		ID: "j1", Name: "Summarise my whole portfolio with every\naccount and what moved since the last report, then advise",
		Enabled: true, Schedule: cron.CronSchedule{Kind: "cron", TZ: "Asia/Bangkok"},
		Payload: cron.CronPayload{Channel: "telegram", To: "chat-1"},
	}
	const ask = "ถ้าอยากได้ตอนนี้เลย พิมพ์บอกผมได้ครับ"
	const askEn = "If you want it now, just ask me."
	const picks = " ถ้ารีบใช้ เปลี่ยนโมเดลในหน้าตั้งค่าได้ครับ"
	const picksEn = " If you need it sooner, you can pick another model in the settings."
	for name, tc := range map[string]struct {
		err    error
		th, en [2]string // the reason and the last sentence
	}{
		"busy": {
			errors.New("antigravity API error (UNAVAILABLE): No capacity available for model x"),
			[2]string{"เยอะ", ask}, [2]string{"too busy", askEn},
		},
		"timeout": {context.DeadlineExceeded, [2]string{"นานเกินไป", ask}, [2]string{"too long", askEn}},
		"other":   {errors.New("secret-token-123 broke"), [2]string{"ข้อผิดพลาด", ask}, [2]string{"went wrong", askEn}},
		"spent": {
			errDayQuota,
			[2]string{"โควตา", "ระหว่างนี้ผมจะยังตอบอะไรไม่ได้จนกว่าโควตาจะรีเซ็ต" + picks},
			[2]string{"quota", "Until the quota resets I cannot answer." + picksEn},
		},
		"sign-in": {
			errors.New("authentication failed (401): check your API key"),
			[2]string{"เข้าสู่ระบบ", "ระหว่างนี้ผมจะยังตอบอะไรไม่ได้จนกว่าจะล็อกอินใหม่" + picks},
			[2]string{"sign-in", "Until it is signed in again I cannot answer." + picksEn},
		},
		"billing": {
			errors.New("Status: 402 insufficient credits"),
			[2]string{"เครดิต", "ระหว่างนี้ผมจะยังตอบอะไรไม่ได้จนกว่าจะแก้เรื่องเครดิตหรือการชำระเงิน" + picks},
			[2]string{"credit", "Until the credit or payment is sorted out I cannot answer." + picksEn},
		},
		"too long": {
			errors.New("context_length_exceeded"),
			[2]string{"ยาวเกิน", "ถ้าสั่งตอนนี้ก็จะไม่ผ่านเหมือนกัน ลองแบ่งงานนี้เป็นงานย่อย ๆ ได้ครับ"},
			[2]string{"more to read", "Asking now would fail the same way; try splitting the task into smaller ones."},
		},
	} {
		for _, thai := range []bool{true, false} {
			text := jobFailedText(thai, job, tc.err, next, now)
			t.Logf("%s:\n%s", name, text)
			want := tc.en
			if thai {
				want = tc.th
			}
			if !strings.Contains(text, want[0]) || !strings.HasSuffix(text, want[1]) ||
				!strings.Contains(text, "20:00") || !strings.Contains(text, "...'") {
				t.Errorf("%s, thai %v: %s", name, thai, text)
			}
			for _, bad := range []string{"secret", "429", "401", "API", "advise", "⚠"} {
				if strings.Contains(text, bad) {
					t.Errorf("%s shows %q: %s", name, bad, text)
				}
			}
		}
	}
	once := jobFailedText(true, job, errDayQuota, time.Time{}, now)
	if strings.Contains(once, "รอบถัดไป") {
		t.Errorf("no further run, yet: %s", once)
	}

	failed := errors.New("provider down")
	with := func(change func(*cron.CronJob)) cron.CronJob { j := job; change(&j); return j }
	for name, tc := range map[string]struct {
		job  cron.CronJob
		err  error
		told int
	}{
		"a failure":       {job, failed, 1},
		"a success":       {job, nil, 0},
		"already told":    {with(func(j *cron.CronJob) { j.State.FailureTold = true }), failed, 0},
		"price alert":     {with(func(j *cron.CronJob) { j.Name = "price_alert:x" }), failed, 0},
		"indicator alert": {with(func(j *cron.CronJob) { j.Name = "indicator_alert:x" }), failed, 0},
		"dca":             {with(func(j *cron.CronJob) { j.Name = "dca:1:x" }), failed, 0},
		"dn":              {with(func(j *cron.CronJob) { j.Name = "dn:1:x" }), failed, 0},
		"command":         {with(func(j *cron.CronJob) { j.Payload.Command = "ls" }), failed, 0},
		"no chat":         {with(func(j *cron.CronJob) { j.Payload.To = "" }), failed, 0},
		"cli":             {with(func(j *cron.CronJob) { j.Payload.Channel = "cli" }), failed, 0},
		"cancelled":       {job, context.Canceled, 0},
		"owner's /stop":   {job, cognition.ErrCancelled, 0},
		"reload":          {job, cognition.ErrStopped, 0},
	} {
		pub, store := &recordingPublisher{}, &noticeStore{}
		(&systemNotices{pub: pub}).jobFailed(context.Background(), store, &tc.job, tc.err)
		if len(pub.messages()) != tc.told || store.marked != tc.told {
			t.Errorf("%s: %d message(s), marked %d, want %d", name, len(pub.messages()), store.marked, tc.told)
		}
	}
	store := &noticeStore{}
	(&systemNotices{pub: &recordingPublisher{err: errors.New("bus is full")}}).jobFailed(context.Background(), store, &job, failed)
	if store.marked != 0 {
		t.Error("marked as told though nothing was sent")
	}
}

type noticeStore struct{ marked int }

func (s *noticeStore) ListJobs(bool) []cron.CronJob { return nil }
func (s *noticeStore) MarkFailureTold(string) error  { s.marked++; return nil }
func (s *noticeStore) Stopping() bool               { return false }

func TestNextRunText_AsAPersonSaysIt(t *testing.T) {
	bangkok, tokyo := mustZone(t, "Asia/Bangkok"), mustZone(t, "Asia/Tokyo")
	now := time.Date(2026, 3, 5, 16, 0, 0, 0, bangkok)
	for _, tc := range []struct {
		next    time.Time
		machine *time.Location
		th, en  string
	}{
		{time.Date(2026, 3, 5, 20, 0, 0, 0, bangkok), bangkok, "20:00 น.", "at 20:00"},
		{time.Date(2026, 3, 6, 0, 0, 0, 0, bangkok), bangkok, "พรุ่งนี้ 00:00 น.", "tomorrow at 00:00"},
		{time.Date(2026, 3, 9, 20, 0, 0, 0, bangkok), bangkok, "9 มี.ค. 20:00 น.", "on 9 Mar at 20:00"},
		{time.Date(2027, 1, 1, 8, 0, 0, 0, bangkok), bangkok, "1 ม.ค. 2027 08:00 น.", "on 1 Jan 2027 at 08:00"},
		{time.Date(2026, 3, 5, 20, 0, 0, 0, bangkok), tokyo, "20:00 น. +07", "at 20:00 +07"},
	} {
		for thai, want := range map[bool]string{true: tc.th, false: tc.en} {
			if got := nextRunText(thai, tc.next, now, tc.machine); got != want {
				t.Errorf("%v, thai %v: %q, want %q", tc.next, thai, got, want)
			}
		}
	}
}
