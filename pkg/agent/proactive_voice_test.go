package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// voiceReq asks for the words of a message about two candidates that would be granted
// propose_order in a turn of another sort, and asks for every tool and grant there is.
func voiceReq() ProactiveTurnRequest {
	r := proactiveReq(trustedCand("c1"), trustedCand("c2"))
	r.Voice, r.DeliverNow = true, true
	r.Tools, r.ForcedSkills = []string{AllProactiveTools}, []string{"some-skill"}
	return r
}

func onScheduler(t *testing.T, al *AgentLoop, cfg config.CognitionConfig) {
	t.Helper()
	s, _ := startScheduler(t, cfg)
	al.sched.Store(&schedulerHolder{s: s})
}

// Words are never worth model calls the owner gave no budget for: with cognition off, and
// when only the wake kept for an explanation is left, the turn is skipped before any call.
func TestProactiveTurn_AVoiceTurnNeedsABudget(t *testing.T) {
	answer := respondResponse(map[string]any{"decision": "notify", "text": "Two things today."})
	prov := script(answer, answer, answer, answer, answer, answer)
	al := proactiveLoop(t, prov)
	if _, err := al.RunProactiveTurn(context.Background(), voiceReq()); !errors.Is(err, proactive.ErrTurnSkipped) || prov.callCount() != 0 {
		t.Fatalf("cognition off: err %v, %d model calls", err, prov.callCount())
	}
	cfg := cogCfg(1)
	cfg.WakesPerHour = 6
	onScheduler(t, al, cfg)
	for range 5 {
		mustRun(t, al, voiceReq())
	}
	if _, err := al.RunProactiveTurn(context.Background(), voiceReq()); !errors.Is(err, proactive.ErrTurnSkipped) || prov.callCount() != 5 {
		t.Fatalf("over budget: err %v, %d model calls", err, prov.callCount())
	}
}

// The turn is given the figures it may use, and a contract of its own: the one that says most
// wake-ups end silent and no figure is to be repeated is not for it.
func TestProactiveTurn_AVoiceTurnGetsTheFacts(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "Two things today."}))
	al := proactiveLoop(t, prov)
	onScheduler(t, al, cogCfg(1))
	req := voiceReq()
	req.Candidates[0].Facts = "SUI/THB · RSI(14) 15m 70.38 · line 70 · Bitkub"
	mustRun(t, al, req)
	msgs := prov.msgs[0]
	user := msgs[len(msgs)-1].Content
	if !strings.Contains(user, `"facts":"SUI/THB · RSI(14) 15m 70.38 · line 70 · Bitkub"`) || strings.Count(user, `"facts"`) != 1 {
		t.Errorf("no facts in:\n%s", user)
	}
	if !strings.Contains(user, "# A message to the owner") || strings.Contains(user, "end silent") {
		t.Errorf("contract:\n%s", user)
	}
}

// A voice turn is offered respond_proactive and nothing else, whatever its request asks for,
// and it is one model call: the decision ends the turn also when it cites one candidate only.
func TestProactiveTurn_AVoiceTurnIsOfferedOnlyRespondProactive(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "Two things today.", "candidate_ids": []any{"c1"}}))
	al := proactiveLoop(t, prov, withApprovals)
	onScheduler(t, al, cogCfg(1))
	readTool(al, tools.NameGetTicker, func(context.Context) *tools.ToolResult { return tools.SilentResult("tick") })
	res := mustRun(t, al, voiceReq())
	if got := defNames(prov.defs[0]); !slices.Equal(got, []string{tools.NameRespondProactive}) {
		t.Fatalf("offered %v", sortedDefNames(prov.defs[0]))
	}
	if prov.callCount() != 1 || len(res.Decisions) != 1 || res.Decisions[0].Text != "Two things today." {
		t.Fatalf("%d calls, decisions %+v", prov.callCount(), res.Decisions)
	}
	if strings.Contains(systemText(prov.msgs[0]), "Skills (loaded)") {
		t.Error("a skill is in the prompt")
	}
}

// A model that calls propose_order or a read tool anyway gets nothing done by it.
func TestProactiveTurn_AVoiceTurnCannotProposeOrRead(t *testing.T) {
	prov := script(callsResponse(
		providers.ToolCall{ID: "p1", Type: "function", Name: tools.NameProposeOrder, Arguments: proposeArgs()},
		providers.ToolCall{ID: "t1", Type: "function", Name: tools.NameGetTicker, Arguments: map[string]any{}},
	))
	al := proactiveLoop(t, prov, withApprovals)
	onScheduler(t, al, cogCfg(1))
	read := false
	readTool(al, tools.NameGetTicker, func(context.Context) *tools.ToolResult { read = true; return tools.SilentResult("tick") })
	rp := &recordingProposer{}
	tools.SetOrderProposer(rp)
	t.Cleanup(func() { tools.SetOrderProposer(nil) })
	res, err := al.RunProactiveTurn(context.Background(), voiceReq())
	if err == nil || len(res.Decisions) != 0 {
		t.Errorf("a turn that decided nothing = %+v, %v", res, err)
	}
	if rp.count() != 0 || read || prov.callCount() != 1 {
		t.Errorf("proposals %d, read %v, model calls %d", rp.count(), read, prov.callCount())
	}
	// The same request without Voice does propose: the grant is what a voice turn lacks.
	req := voiceReq()
	req.Voice, req.ForcedSkills = false, nil
	prov.mu.Lock()
	prov.calls = 0
	prov.mu.Unlock()
	if _, err := al.RunProactiveTurn(context.Background(), req); err != nil || rp.count() != 1 {
		t.Fatalf("control: %d proposals, %v", rp.count(), err)
	}
}

func TestProactiveTurn_AVoiceTurnIsOfTheProactiveKind(t *testing.T) {
	al := proactiveLoop(t, script())
	req := voiceReq()
	req.Kind = proactive.TurnHeartbeatLegacy
	if _, err := al.RunProactiveTurn(context.Background(), req); err == nil {
		t.Fatal("a heartbeat was taken for a voice turn")
	}
}

// The voice is the owner's own files: SOUL.md and a filled in USER.md are in the prompt.
func TestProactiveTurn_AVoiceTurnCarriesSoulAndUser(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "Two things today."}))
	al, _ := defaultWorkspaceLoopWith(t, prov, budgetFixture{seed: func(t *testing.T, ws string) {
		for name, text := range map[string]string{"SOUL.md": "# Soul\n\nSOUL-MARKER-81: dry and brief.\n", "USER.md": "# User\n\nUSER-MARKER-27\n"} {
			if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}})
	onScheduler(t, al, cogCfg(1))
	mustRun(t, al, voiceReq())
	sys := systemText(prov.msgs[0])
	for _, want := range []string{"SOUL-MARKER-81", "USER-MARKER-27"} {
		if !strings.Contains(sys, want) {
			t.Errorf("the system prompt lacks %s", want)
		}
	}
}

func systemText(msgs []providers.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if m.Role == "system" {
			b.WriteString(m.Content)
		}
	}
	return b.String()
}

// jobRecorder is a scheduler that keeps the jobs it is given and runs none.
type jobRecorder struct{ jobs []cognition.Job }

func (r *jobRecorder) Submit(_ context.Context, j cognition.Job) (<-chan cognition.Result, error) {
	r.jobs = append(r.jobs, j)
	ch := make(chan cognition.Result, 1)
	ch <- cognition.Result{Err: cognition.ErrQueueWait}
	return ch, nil
}

// On the scheduler a voice turn is one budgeted, optional job with a short wait; the note of an
// escalated alert stays what it was.
func TestProactiveTurn_AVoiceTurnIsAnOptionalJob(t *testing.T) {
	al := proactiveLoop(t, script())
	rec := &jobRecorder{}
	al.sched.Store(&schedulerHolder{s: rec})
	note := voiceReq()
	note.Voice = false
	for _, req := range []ProactiveTurnRequest{voiceReq(), note} {
		if _, err := al.RunProactiveTurn(context.Background(), req); err == nil {
			t.Fatal("no error from a job that was dropped")
		}
	}
	if len(rec.jobs) != 2 {
		t.Fatalf("%d jobs", len(rec.jobs))
	}
	if j := rec.jobs[0]; !j.Budgeted || !j.Optional || j.MaxQueueWait != proactive.VoiceQueueWait {
		t.Errorf("voice = budgeted %v, optional %v, wait %s", j.Budgeted, j.Optional, j.MaxQueueWait)
	}
	if j := rec.jobs[1]; !j.Budgeted || j.Optional || j.MaxQueueWait != proactive.ComposeQueueWait {
		t.Errorf("note = budgeted %v, optional %v, wait %s", j.Budgeted, j.Optional, j.MaxQueueWait)
	}
}

// What one notice in the agent's voice costs: the turn's only call, on the repo's default
// workspace. The Proactive page shows config.VoiceTokensPerNotice, so the two are held
// together here, at the four bytes a token the other first-call sizes are judged by.
func TestProactiveTurn_AVoiceTurnCostsWhatThePageSays(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "SUI has just gone past the line you set."}))
	al, _ := defaultWorkspaceLoop(t, prov)
	onScheduler(t, al, cogCfg(1))
	req := voiceReq()
	req.Candidates = req.Candidates[:1]
	req.Candidates[0].Facts = "SUI/THB · RSI(14) 15m 70.38 · line 70 · Bitkub"
	req.Prompt = strings.Repeat("the task as the composer words it. ", 30) // about the size of engine.voicePrompt
	mustRun(t, al, req)
	fc := measureFirstCall(t, prov)
	t.Logf("%d bytes, about %d tokens (messages %d, tools %d; system %v, user %v)", fc.total, fc.total/4, fc.messages, fc.defs, fc.system, fc.user)
	const answer = 150 // tokens of three sentences and the call around them
	if got := fc.total/4 + answer; config.VoiceTokensPerNotice < got || config.VoiceTokensPerNotice > got*5/4 {
		t.Errorf("a notice costs about %d tokens and the page says %d", got, config.VoiceTokensPerNotice)
	}
}

// A message that may wait (the digest) has its own limits, held to what the digest may
// have, and is still optional.
func TestProactiveTurn_AMessageThatMayWait(t *testing.T) {
	al := proactiveLoop(t, script())
	rec := &jobRecorder{}
	al.sched.Store(&schedulerHolder{s: rec})
	req := voiceReq()
	req.QueueWait, req.Deadline = time.Hour, time.Hour
	if _, err := al.RunProactiveTurn(context.Background(), req); err == nil {
		t.Fatal("no error from a job that was dropped")
	}
	if j := rec.jobs[0]; !j.Optional || j.MaxQueueWait != proactive.DigestQueueWait || j.Deadline != proactive.DigestTurnDeadline {
		t.Errorf("job = optional %v, wait %s, deadline %s", j.Optional, j.MaxQueueWait, j.Deadline)
	}
}

// With the model's one slot taken, an ordinary message gives up its wait and the digest
// stays in the queue until the slot is free.
func TestProactiveTurn_TheDigestOutwaitsATakenSlot(t *testing.T) {
	prev := proactiveQueueWait
	proactiveQueueWait = 20 * time.Millisecond
	t.Cleanup(func() { proactiveQueueWait = prev })

	al := proactiveLoop(t, script(respondResponse(map[string]any{"decision": "notify", "text": "Here it is."})))
	s, _ := startScheduler(t, config.CognitionConfig{MaxConcurrentLLM: 1, TokensPerDay: 1_000_000, WakesPerHour: 100})
	al.sched.Store(&schedulerHolder{s: s})
	taken, release := make(chan struct{}), make(chan struct{})
	held, err := s.Submit(context.Background(), cognition.Job{
		Kind: proactive.TurnCronLegacy, Priority: cognition.PriScheduled,
		Run: func(context.Context) (cognition.Usage, error) {
			close(taken)
			<-release
			return cognition.Usage{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-taken

	if _, err := al.RunProactiveTurn(context.Background(), voiceReq()); !errors.Is(err, proactive.ErrModelBusy) {
		t.Fatalf("an ordinary message: %v", err)
	}
	req := voiceReq()
	req.QueueWait, req.Deadline = proactive.DigestQueueWait, proactive.DigestTurnDeadline
	done := make(chan error, 1)
	var res ProactiveTurnResult
	go func() {
		var err error
		res, err = al.RunProactiveTurn(context.Background(), req)
		done <- err
	}()
	// Longer than the ordinary message waited.
	select {
	case err := <-done:
		t.Fatalf("the digest did not wait: %v", err)
	case <-time.After(5 * proactiveQueueWait):
	}
	close(release)
	<-held
	if err := <-done; err != nil || len(res.Decisions) != 1 {
		t.Fatalf("%v, %+v", err, res)
	}
}
