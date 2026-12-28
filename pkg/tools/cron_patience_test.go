package tools

import (
	"context"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

type patienceExecutor struct {
	stubJobExecutor
	patient bool
}

func (e *patienceExecutor) ProcessDirectWithChannel(ctx context.Context, _, _, _, _ string, _ bool) (string, error) {
	e.patient = providers.Patient(ctx)
	return "", nil
}

func TestCronTool_ExecuteJobIsPatient(t *testing.T) {
	exec := &patienceExecutor{}
	tool := &CronTool{executor: exec}
	job := &cron.CronJob{ID: "p1", Payload: cron.CronPayload{Message: "report", Channel: "telegram", To: "chat-1"}}
	if _, err := tool.ExecuteJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if !exec.patient {
		t.Error("the job's turn is not patient")
	}
}
