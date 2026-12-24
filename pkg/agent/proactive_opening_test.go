package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// openingReq asks for the opening of a message about two candidates that would be granted
// propose_order in a turn of another sort, and asks for every tool and grant there is.
func openingReq() ProactiveTurnRequest {
	r := proactiveReq(trustedCand("c1"), trustedCand("c2"))
	r.Opening, r.DeliverNow = true, true
	r.Tools, r.ForcedSkills = []string{AllProactiveTools}, []string{"some-skill"}
	return r
}

// An opening is offered respond_proactive and nothing else, whatever its request asks for,
// and it is one model call: the decision ends the turn also when it cites one candidate only.
func TestProactiveTurn_AnOpeningIsOfferedOnlyRespondProactive(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "Two things today.", "candidate_ids": []any{"c1"}}))
	al := proactiveLoop(t, prov, withApprovals)
	readTool(al, tools.NameGetTicker, func(context.Context) *tools.ToolResult { return tools.SilentResult("tick") })
	res := mustRun(t, al, openingReq())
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
func TestProactiveTurn_AnOpeningCannotProposeOrRead(t *testing.T) {
	prov := script(callsResponse(
		providers.ToolCall{ID: "p1", Type: "function", Name: tools.NameProposeOrder, Arguments: proposeArgs()},
		providers.ToolCall{ID: "t1", Type: "function", Name: tools.NameGetTicker, Arguments: map[string]any{}},
	))
	al := proactiveLoop(t, prov, withApprovals)
	read := false
	readTool(al, tools.NameGetTicker, func(context.Context) *tools.ToolResult { read = true; return tools.SilentResult("tick") })
	rp := &recordingProposer{}
	tools.SetOrderProposer(rp)
	t.Cleanup(func() { tools.SetOrderProposer(nil) })
	res, err := al.RunProactiveTurn(context.Background(), openingReq())
	if err == nil || len(res.Decisions) != 0 {
		t.Errorf("a turn that decided nothing = %+v, %v", res, err)
	}
	if rp.count() != 0 || read || prov.callCount() != 1 {
		t.Errorf("proposals %d, read %v, model calls %d", rp.count(), read, prov.callCount())
	}
	// The same request without Opening does propose: the grant is what the opening lacks.
	req := openingReq()
	req.Opening, req.ForcedSkills = false, nil
	prov.mu.Lock()
	prov.calls = 0
	prov.mu.Unlock()
	if _, err := al.RunProactiveTurn(context.Background(), req); err != nil || rp.count() != 1 {
		t.Fatalf("control: %d proposals, %v", rp.count(), err)
	}
}

func TestProactiveTurn_AnOpeningIsOfTheProactiveKind(t *testing.T) {
	al := proactiveLoop(t, script())
	req := openingReq()
	req.Kind = proactive.TurnHeartbeatLegacy
	if _, err := al.RunProactiveTurn(context.Background(), req); err == nil {
		t.Fatal("a heartbeat was taken for an opening")
	}
}

// The voice is the owner's own files: SOUL.md and a filled in USER.md are in the prompt.
func TestProactiveTurn_AnOpeningCarriesSoulAndUser(t *testing.T) {
	prov := script(respondResponse(map[string]any{"decision": "notify", "text": "Two things today."}))
	al, _ := defaultWorkspaceLoopWith(t, prov, budgetFixture{seed: func(t *testing.T, ws string) {
		for name, text := range map[string]string{"SOUL.md": "# Soul\n\nSOUL-MARKER-81: dry and brief.\n", "USER.md": "# User\n\nUSER-MARKER-27\n"} {
			if err := os.WriteFile(filepath.Join(ws, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}})
	mustRun(t, al, openingReq())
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

// On the scheduler an opening is one budgeted, optional job with a short wait; the note of an
// alert stays what it was.
func TestProactiveTurn_AnOpeningIsAnOptionalJob(t *testing.T) {
	al := proactiveLoop(t, script())
	rec := &jobRecorder{}
	al.sched.Store(&schedulerHolder{s: rec})
	note := openingReq()
	note.Opening = false
	for _, req := range []ProactiveTurnRequest{openingReq(), note} {
		if _, err := al.RunProactiveTurn(context.Background(), req); err == nil {
			t.Fatal("no error from a job that was dropped")
		}
	}
	if len(rec.jobs) != 2 {
		t.Fatalf("%d jobs", len(rec.jobs))
	}
	if j := rec.jobs[0]; !j.Budgeted || !j.Optional || j.MaxQueueWait != proactive.OpeningQueueWait {
		t.Errorf("opening = budgeted %v, optional %v, wait %s", j.Budgeted, j.Optional, j.MaxQueueWait)
	}
	if j := rec.jobs[1]; !j.Budgeted || j.Optional || j.MaxQueueWait != proactive.ComposeQueueWait {
		t.Errorf("note = budgeted %v, optional %v, wait %s", j.Budgeted, j.Optional, j.MaxQueueWait)
	}
}
