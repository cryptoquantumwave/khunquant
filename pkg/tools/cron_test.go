package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
)

type stubJobExecutor struct {
	response        string
	err             error
	alreadySent     bool // simulate message tool having already sent in this round
	lastPrompt      string
	lastKey         string
	lastChan        string
	lastChatID      string
	lastOrigin      string // tool-call origin carried on the context
	lastScope       AutomationScope
	lastScopeOK     bool
	lastNoHistory   bool
	publishedResp   string
	publishedChan   string
	publishedChatID string
	publishedKey    string
}

func (s *stubJobExecutor) ProcessDirectWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
	noHistory bool,
) (string, error) {
	s.lastNoHistory = noHistory
	s.lastPrompt = content
	s.lastKey = sessionKey
	s.lastChan = channel
	s.lastChatID = chatID
	s.lastOrigin = ToolOrigin(ctx)
	s.lastScope, s.lastScopeOK = AutomationScopeFrom(ctx)
	return s.response, s.err
}

func (s *stubJobExecutor) PublishResponseIfNeeded(
	_ context.Context,
	channel, chatID, sessionKey, response string,
) {
	if s.alreadySent {
		return
	}
	s.publishedResp = response
	s.publishedChan = channel
	s.publishedChatID = chatID
	s.publishedKey = sessionKey
}

func newTestCronToolWithExecutorAndConfig(t *testing.T, executor JobExecutor, cfg *config.Config) *CronTool {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "cron.json")
	cronService := cron.NewCronService(storePath, nil)
	msgBus := bus.NewMessageBus()
	tool, err := NewCronTool(cronService, executor, msgBus, t.TempDir(), true, 0, cfg)
	if err != nil {
		t.Fatalf("NewCronTool() error: %v", err)
	}
	return tool
}

func newTestCronToolWithConfig(t *testing.T, cfg *config.Config) *CronTool {
	t.Helper()
	return newTestCronToolWithExecutorAndConfig(t, nil, cfg)
}

func newTestCronTool(t *testing.T) *CronTool {
	t.Helper()
	return newTestCronToolWithConfig(t, config.DefaultConfig())
}

// TestCronTool_CommandBlockedFromRemoteChannel verifies command scheduling is restricted to internal channels
func TestCronTool_CommandBlockedFromRemoteChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if !result.IsError {
		t.Fatal("expected command scheduling to be blocked from remote channel")
	}
	if !strings.Contains(result.ForLLM, "restricted to internal channels") {
		t.Errorf("expected 'restricted to internal channels', got: %s", result.ForLLM)
	}
}

// TestCronTool_CommandRequiresConfirm verifies command_confirm=true is required
func TestCronTool_CommandRequiresConfirm(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected error when command_confirm is missing")
	}
	if !strings.Contains(result.ForLLM, "command_confirm=true") {
		t.Errorf("expected 'command_confirm=true' message, got: %s", result.ForLLM)
	}
}

// TestCronTool_CommandAllowedFromInternalChannel verifies command scheduling works from internal channels
func TestCronTool_CommandAllowedFromInternalChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if result.IsError {
		t.Fatalf("expected command scheduling to succeed from internal channel, got: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "Cron job added") {
		t.Errorf("expected 'Cron job added', got: %s", result.ForLLM)
	}
}

// TestCronTool_AddJobRequiresSessionContext verifies fail-closed when channel/chatID missing
func TestCronTool_AddJobRequiresSessionContext(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action":     "add",
		"message":    "reminder",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected error when session context is missing")
	}
	if !strings.Contains(result.ForLLM, "no session context") {
		t.Errorf("expected 'no session context' message, got: %s", result.ForLLM)
	}
}

// TestCronTool_NonCommandJobAllowedFromRemoteChannel verifies regular reminders work from any channel
func TestCronTool_NonCommandJobAllowedFromRemoteChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "time to stretch",
		"at_seconds": float64(600),
	})

	if result.IsError {
		t.Fatalf("expected non-command reminder to succeed from remote channel, got: %s", result.ForLLM)
	}
}

func TestCronTool_NonCommandJobDefaultsDeliverToFalse(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "send me a poem",
		"at_seconds": float64(600),
	})

	if result.IsError {
		t.Fatalf("expected non-command reminder to succeed, got: %s", result.ForLLM)
	}

	jobs := tool.cronService.ListJobs(false)
	if len(jobs) != 1 {
		t.Fatalf("expected 1 job, got %d", len(jobs))
	}
	if jobs[0].Payload.Deliver {
		t.Fatal("expected deliver=false by default for non-command jobs")
	}
}

func TestCronTool_ExecuteJobPublishesErrorWhenExecDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Exec.Enabled = false

	tool := newTestCronToolWithConfig(t, cfg)
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "df -h"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var msg bus.OutboundMessage
	select {
	case msg = <-tool.msgBus.OutboundChan():
		// got message
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
	}
	if !strings.Contains(msg.Content, "command execution is disabled") {
		t.Fatalf("expected exec disabled message, got: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobPublishesAgentResponse(t *testing.T) {
	executor := &stubJobExecutor{response: "generated reply"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-1"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "send me a poem"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	// Cron turns run in an isolated, job-scoped session; the "agent:" prefix is
	// what makes the agent loop honour the key.
	if executor.lastKey != "agent:main:cron:job-1" {
		t.Fatalf("sessionKey = %q, want agent:main:cron:job-1", executor.lastKey)
	}
	if !executor.lastNoHistory {
		t.Fatal("cron turns must not load session history")
	}
	if executor.lastChan != "telegram" || executor.lastChatID != "chat-1" {
		t.Fatalf("executor target = %s/%s, want telegram/chat-1", executor.lastChan, executor.lastChatID)
	}
	if executor.lastPrompt != "send me a poem" {
		t.Fatalf("prompt = %q, want original message", executor.lastPrompt)
	}
	if executor.publishedResp != "generated reply" {
		t.Fatalf("published response = %q, want generated reply", executor.publishedResp)
	}
	if executor.publishedKey != executor.lastKey {
		t.Fatalf("published sessionKey = %q, want %q", executor.publishedKey, executor.lastKey)
	}
	if executor.publishedChan != "telegram" || executor.publishedChatID != "chat-1" {
		t.Fatalf("published target = %s/%s, want telegram/chat-1", executor.publishedChan, executor.publishedChatID)
	}
}

// TestCronTool_ExecuteJobTagsOriginCron pins the tagging that gates financial
// tools on scheduled jobs. Without it nothing fails if the tag is deleted: the
// agent still runs the job, just unattended and ungated.
//
// The job's channel is deliberately "telegram" - a remote channel. This stub
// stands in for the agent loop, so the assertion is that cron tags the context
// *before* handing off, independently of the loop's own channel-derived tag.
// Which tag wins when both apply is pinned separately by
// TestWithToolOrigin_SetOnceKeepsCron.
func TestCronTool_ExecuteJobTagsOriginCron(t *testing.T) {
	executor := &stubJobExecutor{response: "generated reply"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-origin"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "run the scheduled task"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	if executor.lastOrigin == "" {
		t.Fatal("the agent saw no tool-call origin: cron's tagging was lost or removed")
	}
	if executor.lastOrigin != OriginCron {
		t.Fatalf("origin = %q, want %q", executor.lastOrigin, OriginCron)
	}
}

func TestCronTool_ExecuteJobSkipsEmptyAgentResponse(t *testing.T) {
	executor := &stubJobExecutor{}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-empty"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "say nothing"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	if executor.publishedResp != "" {
		t.Fatalf("unexpected published response: %q", executor.publishedResp)
	}
}

func TestCronTool_ExecuteJobSkipsWhenMessageToolAlreadySent(t *testing.T) {
	executor := &stubJobExecutor{response: "Sent.", alreadySent: true}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-msg-sent"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "send weather"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	if executor.publishedResp != "" {
		t.Fatalf("expected no published response when message tool already sent, got: %q", executor.publishedResp)
	}
}

func TestCronTool_ExecuteJobDirectiveAddsPromptPrefix(t *testing.T) {
	executor := &stubJobExecutor{response: "directive result"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	originalMsg := "check the weather and summarize"
	job := &cron.CronJob{ID: "job-dir-1"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = originalMsg
	job.Payload.Type = "directive"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	wantPrompt := "Please execute the following directive and provide the result:\n\n" + originalMsg
	if executor.lastPrompt != wantPrompt {
		t.Fatalf("prompt = %q, want exact %q", executor.lastPrompt, wantPrompt)
	}
	if executor.publishedResp != "directive result" {
		t.Fatalf("published response = %q, want %q", executor.publishedResp, "directive result")
	}
}

func TestCronTool_ExecuteJobDirectiveWithDeliverRoutesToAgent(t *testing.T) {
	executor := &stubJobExecutor{response: "agent processed"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-dir-deliver"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "generate daily report"
	job.Payload.Type = "directive"
	job.Payload.Deliver = true

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	if executor.lastPrompt == "" {
		t.Fatal("expected agent to be called for directive+deliver, but ProcessDirectWithChannel was not invoked")
	}
	if executor.publishedResp != "agent processed" {
		t.Fatalf("published response = %q, want %q", executor.publishedResp, "agent processed")
	}

	// Verify no direct publish happened on the bus (agent path, not direct path)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	select {
	case msg := <-tool.msgBus.OutboundChan():
		t.Fatalf("unexpected direct bus message: %+v", msg)
	case <-ctx.Done():
		// expected: no direct bus message
	}
}

func TestCronTool_ExecuteJobDeliverMessageDirectlyToBus(t *testing.T) {
	executor := &stubJobExecutor{response: "should not be called"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-deliver"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "hello world"
	job.Payload.Deliver = true

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	if executor.lastPrompt != "" {
		t.Fatal("expected agent NOT to be invoked for deliver=true message type")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	select {
	case msg := <-tool.msgBus.OutboundChan():
		if msg.Content != "hello world" {
			t.Fatalf("bus content = %q, want %q", msg.Content, "hello world")
		}
	case <-ctx.Done():
		t.Fatal("timeout waiting for direct bus message")
	}
}

func TestCronTool_ExecuteJobRunsCommand(t *testing.T) {
	tool := newTestCronToolWithConfig(t, config.DefaultConfig())
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "echo cron-test-ok"

	if got, err := tool.ExecuteJob(context.Background(), job); err != nil || got != "ok" {
		t.Fatalf("ExecuteJob() = %q, %v, want ok", got, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var msg bus.OutboundMessage
	select {
	case msg = <-tool.msgBus.OutboundChan():
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
	}
	if !strings.Contains(msg.Content, "cron-test-ok") {
		t.Fatalf("expected command output containing 'cron-test-ok', got: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobReturnsErrorWithoutPublish(t *testing.T) {
	executor := &stubJobExecutor{
		response: "this response must not be published",
		err:      fmt.Errorf("agent failure"),
	}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-err"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "do something"

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil || !strings.Contains(err.Error(), "agent failure") {
		t.Fatalf("ExecuteJob() = %q, %v, want an error carrying the agent failure", got, err)
	}
	if !errors.Is(err, executor.err) {
		t.Fatalf("the returned error must unwrap to the agent error, got %v", err)
	}

	if executor.publishedResp != "" {
		t.Fatalf("unexpected publish on error path: %q", executor.publishedResp)
	}
}

func TestCronTool_AddJobRejectsInvalidType(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "test",
		"at_seconds": float64(60),
		"type":       "invalid_type",
	})

	if !result.IsError {
		t.Fatal("expected error for invalid type parameter")
	}
	if !strings.Contains(result.ForLLM, "invalid type") {
		t.Errorf("expected 'invalid type' error, got: %s", result.ForLLM)
	}
}

func TestCronTool_AddJobAcceptsValidTypes(t *testing.T) {
	for _, msgType := range []string{"", "message", "directive"} {
		t.Run("type="+msgType, func(t *testing.T) {
			tool := newTestCronTool(t)
			ctx := WithToolContext(context.Background(), "cli", "direct")
			args := map[string]any{
				"action":     "add",
				"message":    "test",
				"at_seconds": float64(60),
			}
			if msgType != "" {
				args["type"] = msgType
			}

			result := tool.Execute(ctx, args)
			if result.IsError {
				t.Fatalf("expected valid type %q to succeed, got: %s", msgType, result.ForLLM)
			}
		})
	}
}

func TestCronTool_Name(t *testing.T) {
	tool := newTestCronTool(t)
	if tool.Name() != NameCron {
		t.Errorf("Name() = %q, want %q", tool.Name(), NameCron)
	}
}

func TestCronTool_Description(t *testing.T) {
	tool := newTestCronTool(t)
	desc := tool.Description()
	if desc == "" {
		t.Fatal("Description() should not be empty")
	}
	if !strings.Contains(desc, "Schedule") {
		t.Errorf("Description should mention scheduling, got: %s", desc)
	}
}

func TestCronTool_Parameters(t *testing.T) {
	tool := newTestCronTool(t)
	params := tool.Parameters()

	if params == nil {
		t.Fatal("Parameters() should not return nil")
	}
	if params["type"] != "object" {
		t.Errorf("type should be 'object', got %q", params["type"])
	}

	props, ok := params["properties"].(map[string]any)
	if !ok {
		t.Fatal("expected properties to be a map")
	}

	expectedProps := []string{"action", "message", "command", "at_seconds", "every_seconds", "cron_expr", "job_id"}
	for _, prop := range expectedProps {
		if _, ok := props[prop]; !ok {
			t.Errorf("expected property %q in Parameters", prop)
		}
	}

	required, ok := params["required"].([]string)
	if !ok {
		t.Fatal("required should be a slice")
	}
	if len(required) == 0 || required[0] != "action" {
		t.Errorf("action should be required, got %v", required)
	}
}

func TestCronTool_ListJobs_Empty(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "list",
	})

	if result.IsError {
		t.Fatalf("unexpected error: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "No scheduled jobs") {
		t.Errorf("expected 'No scheduled jobs', got: %s", result.ForLLM)
	}
}

func TestCronTool_ListJobs_WithJobs(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")

	// Add a job
	addResult := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "test reminder",
		"at_seconds": float64(60),
	})
	if addResult.IsError {
		t.Fatalf("failed to add job: %s", addResult.ForLLM)
	}

	// List jobs with the same context used to create them
	listResult := tool.Execute(ctx, map[string]any{
		"action": "list",
	})

	if listResult.IsError {
		t.Fatalf("unexpected error: %s", listResult.ForLLM)
	}
	if !strings.Contains(listResult.ForLLM, "Scheduled jobs") {
		t.Errorf("expected 'Scheduled jobs' in list, got: %s", listResult.ForLLM)
	}
	if !strings.Contains(listResult.ForLLM, "test reminder") {
		t.Errorf("expected job name in list, got: %s", listResult.ForLLM)
	}
}

func TestCronTool_ListJobs_ShowsScheduleInfo(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")

	// Add a recurring job
	addResult := tool.Execute(ctx, map[string]any{
		"action":       "add",
		"message":      "recurring task",
		"every_seconds": float64(3600),
	})
	if addResult.IsError {
		t.Fatalf("failed to add job: %s", addResult.ForLLM)
	}

	// List jobs with the same context
	listResult := tool.Execute(ctx, map[string]any{
		"action": "list",
	})

	if listResult.IsError {
		t.Fatalf("unexpected error: %s", listResult.ForLLM)
	}
	// Should show schedule info like "every 3600s" or "every 1h"
	if !strings.Contains(listResult.ForLLM, "recurring task") {
		t.Errorf("expected job name in output, got: %s", listResult.ForLLM)
	}
}

func TestCronTool_RemoveJob_Missing(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "remove",
	})

	if !result.IsError {
		t.Fatal("expected error when job_id is missing")
	}
	if !strings.Contains(result.ForLLM, "job_id is required") {
		t.Errorf("expected 'job_id is required', got: %s", result.ForLLM)
	}
}

func TestCronTool_RemoveJob_Empty(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "remove",
		"job_id": "",
	})

	if !result.IsError {
		t.Fatal("expected error when job_id is empty")
	}
}

func TestCronTool_RemoveJob_NotFound(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "remove",
		"job_id": "nonexistent-job-id",
	})

	if !result.IsError {
		t.Fatal("expected error for non-existent job")
	}
	if !strings.Contains(result.ForLLM, "not found") {
		t.Errorf("expected 'not found' message, got: %s", result.ForLLM)
	}
}

func TestCronTool_RemoveJob_Success(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")

	// Add a job
	addResult := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "job to remove",
		"at_seconds": float64(60),
	})
	if addResult.IsError {
		t.Fatalf("failed to add job: %s", addResult.ForLLM)
	}

	// Extract job ID from result
	jobs := tool.cronService.ListJobs(false)
	if len(jobs) == 0 {
		t.Fatal("expected job to be created")
	}
	jobID := jobs[0].ID

	// Remove the job with the same context
	removeResult := tool.Execute(ctx, map[string]any{
		"action": "remove",
		"job_id": jobID,
	})

	if removeResult.IsError {
		t.Fatalf("unexpected error: %s", removeResult.ForLLM)
	}
	if !strings.Contains(removeResult.ForLLM, "removed") {
		t.Errorf("expected 'removed' message, got: %s", removeResult.ForLLM)
	}

	// Verify job is gone
	jobs = tool.cronService.ListJobs(false)
	for _, j := range jobs {
		if j.ID == jobID {
			t.Fatal("job was not removed")
		}
	}
}

func TestCronTool_EnableJob_Missing(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "enable",
	})

	if !result.IsError {
		t.Fatal("expected error when job_id is missing")
	}
	if !strings.Contains(result.ForLLM, "job_id is required") {
		t.Errorf("expected 'job_id is required', got: %s", result.ForLLM)
	}
}

func TestCronTool_EnableJob_NotFound(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action": "enable",
		"job_id": "nonexistent-job-id",
	})

	if !result.IsError {
		t.Fatal("expected error for non-existent job")
	}
	if !strings.Contains(result.ForLLM, "not found") {
		t.Errorf("expected 'not found' message, got: %s", result.ForLLM)
	}
}

func TestCronTool_EnableJob_Success(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")

	// Add a job
	addResult := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "job to enable",
		"at_seconds": float64(60),
	})
	if addResult.IsError {
		t.Fatalf("failed to add job: %s", addResult.ForLLM)
	}

	// Get the job ID
	jobs := tool.cronService.ListJobs(false)
	if len(jobs) == 0 {
		t.Fatal("expected job to be created")
	}
	jobID := jobs[0].ID

	// Enable the job with the same context
	enableResult := tool.Execute(ctx, map[string]any{
		"action": "enable",
		"job_id": jobID,
	})

	if enableResult.IsError {
		t.Fatalf("unexpected error: %s", enableResult.ForLLM)
	}
	if !strings.Contains(enableResult.ForLLM, "enabled") {
		t.Errorf("expected 'enabled' message, got: %s", enableResult.ForLLM)
	}
}

func TestCronTool_DisableJob_Success(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := WithToolContext(context.Background(), "cli", "direct")

	// Add a job
	addResult := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "job to disable",
		"at_seconds": float64(60),
	})
	if addResult.IsError {
		t.Fatalf("failed to add job: %s", addResult.ForLLM)
	}

	// Get the job ID
	jobs := tool.cronService.ListJobs(false)
	if len(jobs) == 0 {
		t.Fatal("expected job to be created")
	}
	jobID := jobs[0].ID

	// Disable the job with the same context
	disableResult := tool.Execute(ctx, map[string]any{
		"action": "disable",
		"job_id": jobID,
	})

	if disableResult.IsError {
		t.Fatalf("unexpected error: %s", disableResult.ForLLM)
	}
	if !strings.Contains(disableResult.ForLLM, "disabled") {
		t.Errorf("expected 'disabled' message, got: %s", disableResult.ForLLM)
	}
}

// Test helper for creating cron jobs
func addTestCronJob(t *testing.T, tool *CronTool, name, channel, chatID, command string) *cron.CronJob {
	t.Helper()
	everyMS := int64(60_000)
	job, err := tool.cronService.AddJob(
		name,
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		name+" message",
		false, // deliver
		channel,
		chatID,
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	if command != "" {
		job.Payload.Command = command
		if err := tool.cronService.UpdateJob(job); err != nil {
			t.Fatalf("UpdateJob() error: %v", err)
		}
	}
	return job
}

// Helper to parse JSON result into CronJob
func parseCronJobResult(t *testing.T, result *ToolResult) *cron.CronJob {
	t.Helper()
	var job *cron.CronJob
	err := json.Unmarshal([]byte(result.ForLLM), &job)
	if err != nil {
		t.Fatalf("failed to parse job JSON: %v\nResult: %s", err, result.ForLLM)
	}
	return job
}

// Test case: allowlisted remote can access own command job
func TestCronTool_AllowlistedRemoteCanAccessOwnCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-1"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to include own command job, got: %+v", listResult)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected get to access own command job, got: %s", getResult.ForLLM)
	}
	got := parseCronJobResult(t, getResult)
	if got.ID != job.ID || got.Payload.Command != "df -h" {
		t.Fatalf("get returned wrong command job: %+v", got)
	}

	updateResult := tool.Execute(ctx, map[string]any{
		"action":  "update",
		"job_id":  job.ID,
		"message": "updated command description",
	})
	if updateResult.IsError {
		t.Fatalf("expected update to access own command job, got: %s", updateResult.ForLLM)
	}
	updated := tool.cronService.GetJob(job.ID)
	if updated.Payload.Message != "updated command description" || updated.Payload.Command != "df -h" {
		t.Fatalf("update returned wrong command payload: %+v", updated.Payload)
	}
}

// Test case: allowlisted remote cannot access other chat command job
func TestCronTool_AllowlistedRemoteCannotAccessOtherChatCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-2", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to hide other chat command job, got: %+v", listResult)
	}

	for _, action := range []string{"get", "update"} {
		args := map[string]any{"action": action, "job_id": job.ID}
		if action == "update" {
			args["message"] = "changed"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
			t.Fatalf("expected %s to reject other chat command job, got: %+v", action, result)
		}
	}
}

// Test case: non-allowlisted remote cannot access own command job
func TestCronTool_NonAllowlistedRemoteCannotAccessOwnCommandJob(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to hide non-allowlisted command job, got: %+v", listResult)
	}

	for _, action := range []string{"get", "update"} {
		args := map[string]any{"action": action, "job_id": job.ID}
		if action == "update" {
			args["message"] = "changed"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
			t.Fatalf("expected %s to reject non-allowlisted command job, got: %+v", action, result)
		}
	}
}

// Test case: wildcard remote can access own command job
func TestCronTool_WildcardRemoteCanAccessOwnCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"*"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	other := addTestCronJob(t, tool, "other", "telegram", "chat-2", "uptime")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected wildcard list to include own command job, got: %+v", listResult)
	}
	if strings.Contains(listResult.ForLLM, other.ID) {
		t.Fatalf("wildcard list should still hide other chat job, got: %s", listResult.ForLLM)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected wildcard get to access own command job, got: %s", getResult.ForLLM)
	}
}

// Test case: internal channel can access non-command jobs
func TestCronTool_InternalChannelCanAccessNonCommandJob(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "reminder", "cli", "direct", "")
	ctx := WithToolContext(context.Background(), "cli", "direct")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to include non-command job, got: %+v", listResult)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected get to access non-command job, got: %s", getResult.ForLLM)
	}
}

// Test case: remove job with access control
func TestCronTool_RemoveJobWithAccessControl(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-1"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	removeResult := tool.Execute(ctx, map[string]any{"action": "remove", "job_id": job.ID})
	if removeResult.IsError {
		t.Fatalf("expected remove to succeed, got: %s", removeResult.ForLLM)
	}

	// Verify job is deleted
	deleted := tool.cronService.GetJob(job.ID)
	if deleted != nil {
		t.Fatalf("expected job to be deleted")
	}
}

// Test case: cannot remove job from different channel
func TestCronTool_CannotRemoveJobFromDifferentChannel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-2"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-2", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	removeResult := tool.Execute(ctx, map[string]any{"action": "remove", "job_id": job.ID})
	if !removeResult.IsError || !strings.Contains(removeResult.ForLLM, "not accessible") {
		t.Fatalf("expected remove to be blocked, got: %+v", removeResult)
	}

	// Verify job still exists
	stillExists := tool.cronService.GetJob(job.ID)
	if stillExists == nil {
		t.Fatalf("expected job to still exist")
	}
}

// Test case: enable/disable with access control
func TestCronTool_EnableDisableWithAccessControl(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-1"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	// Test enable
	enableResult := tool.Execute(ctx, map[string]any{"action": "enable", "job_id": job.ID})
	if enableResult.IsError {
		t.Fatalf("expected enable to succeed, got: %s", enableResult.ForLLM)
	}

	// Test disable
	disableResult := tool.Execute(ctx, map[string]any{"action": "disable", "job_id": job.ID})
	if disableResult.IsError {
		t.Fatalf("expected disable to succeed, got: %s", disableResult.ForLLM)
	}
}

// Test case: cannot enable/disable job from different channel
func TestCronTool_CannotEnableDisableFromDifferentChannel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-2"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-2", "df -h")
	ctx := WithToolContext(context.Background(), "telegram", "chat-1")

	// Test disable
	disableResult := tool.Execute(ctx, map[string]any{"action": "disable", "job_id": job.ID})
	if !disableResult.IsError || !strings.Contains(disableResult.ForLLM, "not accessible") {
		t.Fatalf("expected disable to be blocked, got: %+v", disableResult)
	}
}

// Regression test: empty context must be denied access to command jobs
func TestCronTool_EmptyContextDeniedForCommandJob(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "command", "cli", "direct", "df -h")

	// Empty context (no channel/chatID) should deny access, even though the job exists
	emptyCtx := context.Background()

	// Test get with empty context
	getResult := tool.Execute(emptyCtx, map[string]any{"action": "get", "job_id": job.ID})
	if !getResult.IsError || !strings.Contains(getResult.ForLLM, "not accessible") {
		t.Fatalf("expected get with empty context to be denied for command job, got: %+v", getResult)
	}

	// Test list with empty context (should hide command job)
	listResult := tool.Execute(emptyCtx, map[string]any{"action": "list"})
	if listResult.IsError {
		t.Fatalf("unexpected error on list: %s", listResult.ForLLM)
	}
	if strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list with empty context to hide command job, got: %s", listResult.ForLLM)
	}

	// Test remove with empty context
	removeResult := tool.Execute(emptyCtx, map[string]any{"action": "remove", "job_id": job.ID})
	if !removeResult.IsError || !strings.Contains(removeResult.ForLLM, "not accessible") {
		t.Fatalf("expected remove with empty context to be denied, got: %+v", removeResult)
	}
}

// A turn that ended without an answer is told in words the owner can act on, in
// their language, and not in the agent loop's own.
func TestCronTool_NoAnswerIsToldInTheOwnersLanguage(t *testing.T) {
	for _, tc := range []struct{ job, reply, en, th string }{
		{"morning news", EmptyReply, "Scheduled task 'morning news' ran, but the AI model gave no answer", "งานตามเวลา 'morning news' ทำงานแล้ว แต่โมเดล AI ไม่ได้ให้คำตอบ"},
		{"morning news", ToolLimitReply, "Scheduled task 'morning news' stopped before it had an answer", "งานตามเวลา 'morning news' หยุดก่อนได้คำตอบ"},
		{"dca:3:weekly: btc", EmptyReply, "DCA plan 'weekly: btc' ended without a summary. An order may have been placed", "แผน DCA 'weekly: btc' จบโดยไม่มีสรุปผล อาจมีคำสั่งถูกส่งไปแล้ว"},
		{"dn:4:sui", ToolLimitReply, "no explanation for the alert of delta-neutral plan 'sui'", "ไม่ได้อธิบายการแจ้งเตือนของแผน delta-neutral 'sui'"},
	} {
		for _, thai := range []bool{false, true} {
			executor := &stubJobExecutor{response: tc.reply}
			tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())
			want := tc.en
			if thai {
				want = tc.th
				tool.WithThai(func() bool { return true })
			}
			job := &cron.CronJob{ID: "j", Name: tc.job}
			job.Payload.Channel, job.Payload.To, job.Payload.Message = "telegram", "chat-1", "go"
			if _, err := tool.ExecuteJob(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			if got := executor.publishedResp; !strings.Contains(got, want) || strings.Contains(got, tc.reply) {
				t.Errorf("%s, thai %v: %s", tc.job, thai, got)
			}
		}
	}
}

// Nothing the model says about a run that code reports on is sent.
func TestCronTool_QuietJobPublishesNoAnswer(t *testing.T) {
	for _, reply := range []string{"SOLD, done.", EmptyReply, ToolLimitReply, ""} {
		for _, quiet := range []bool{true, false} {
			executor := &stubJobExecutor{response: reply}
			tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())
			job := &cron.CronJob{ID: "j", Name: "dca:1:once"}
			job.Payload.Message = "go"
			ctx := WithAutomationScope(context.Background(), AutomationScope{JobName: job.Name, DCAPlanID: 1, Quiet: quiet})
			if got, err := tool.ExecuteJob(ctx, job); err != nil || got != "ok" {
				t.Fatalf("ExecuteJob() = %q, %v", got, err)
			}
			if sent := executor.publishedResp != ""; sent != (!quiet && reply != "") {
				t.Errorf("%q, quiet %v: sent %q", reply, quiet, executor.publishedResp)
			}
		}
	}
}

// The turn of a run that code reports on cannot message the owner itself.
func TestMessageTool_QuietRunSendsNothing(t *testing.T) {
	sent := 0
	tool := NewMessageTool()
	tool.SetSendCallback(func(string, string, string) error { sent++; return nil })
	for _, quiet := range []bool{true, false} {
		sent = 0
		ctx := WithToolContext(WithToolOrigin(context.Background(), OriginCron), "telegram", "chat-1")
		ctx = WithAutomationScope(ctx, AutomationScope{JobName: "dca:1:once", DCAPlanID: 1, Quiet: quiet})
		res := tool.Execute(ctx, map[string]any{"content": "SOLD"})
		if (sent == 0) != quiet || res.IsError != quiet {
			t.Errorf("quiet %v: sent %d, %s", quiet, sent, res.ForLLM)
		}
	}
}
