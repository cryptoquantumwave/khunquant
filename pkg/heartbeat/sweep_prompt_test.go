package heartbeat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const scanMarker = "Step 1 — Pull the live portfolio"

// The untouched default template: the sweep leaves the scan out, and the default
// task that refers to it ("run the full scan above") with it. Nothing of the owner's
// is left to say, so the prompt is the time alone.
func TestSweepContent_UntouchedTemplateHasNoScan(t *testing.T) {
	if !strings.Contains(TemplateV2(), scanMarker) {
		t.Fatal("the template no longer has the scan section this test looks for")
	}
	if got := SweepContent(TemplateV2()); got != "" {
		t.Fatalf("the untouched template left %q for the sweep", got)
	}
	p := SweepPrompt("12:00", TemplateV2())
	if strings.Contains(p, "list_portfolios") || strings.Contains(p, scanMarker) || strings.Contains(p, "take_snapshot") {
		t.Fatalf("the scan reached the sweep prompt:\n%s", p)
	}
	if !strings.Contains(p, "Current time: 12:00") {
		t.Fatalf("no time in %q", p)
	}
	if len(p) > 200 {
		t.Errorf("a sweep on the untouched template carries %d bytes of heartbeat prompt", len(p))
	}
}

// What the owner wrote below the tasks line stays, in their words.
func TestSweepContent_KeepsTheOwnersAdditions(t *testing.T) {
	mine := "- Tell me at once if PTT drops below 30.\n- Ignore US options.\n"
	for name, file := range map[string]string{
		"added below the default task": TemplateV2() + "\n" + mine,
		"replacing the default task":   idleTemplateV2() + "\n" + mine,
		"windows line endings":         strings.ReplaceAll(TemplateV2()+"\n"+mine, "\n", "\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			got := SweepContent(file)
			if !strings.Contains(got, "PTT drops below 30") || !strings.Contains(got, "Ignore US options") {
				t.Fatalf("the owner's tasks were lost: %q", got)
			}
			if strings.Contains(got, "full portfolio + market scan") || strings.Contains(got, scanMarker) {
				t.Fatalf("the default scan stayed: %q", got)
			}
			p := SweepPrompt("12:00", file)
			if !strings.Contains(p, "PTT drops below 30") || strings.Contains(p, "list_portfolios") {
				t.Fatalf("prompt:\n%s", p)
			}
		})
	}
}

// A file the owner changed is theirs: it goes whole, scan and all, and its cost is
// theirs. So does a file that is not the v2 template at all.
func TestSweepContent_EditedFileIsKeptWhole(t *testing.T) {
	edited := strings.Replace(TemplateV2(), "Most heartbeats should end in\nsilence.", "Most heartbeats should end in\nsilence, mostly.", 1)
	if edited == TemplateV2() {
		t.Fatal("the edit did not apply")
	}
	for name, file := range map[string]string{
		"edited body":              edited,
		"no marker line":           "Check BTC and tell me.\n",
		"v1 template":              "# Heartbeat\n\nHow delivery actually works\n\nAdd your heartbeat tasks below this line:\n- scan\n",
		"v2 marker, no tasks line": "<!-- khunquant:heartbeat-template v2 -->\nmy own rules\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := SweepContent(file); got != file {
				t.Fatalf("the owner's file was changed:\n%q", got)
			}
			if p := SweepPrompt("12:00", file); !strings.Contains(p, strings.TrimSpace(file)) {
				t.Fatalf("the file is not in the prompt:\n%s", p)
			}
		})
	}
}

// The service builds the sweep prompt only when asked; a governed heartbeat that is
// not a sweep, and a legacy one, are given exactly what they were.
func TestService_SweepPromptIsOptIn(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "HEARTBEAT.md"), []byte(TemplateV2()), 0o644); err != nil {
		t.Fatal(err)
	}
	build := func(configure func(*HeartbeatService)) string {
		hs := NewHeartbeatService(ws, 30, true, nil)
		configure(hs)
		return hs.buildPrompt()
	}

	governed := build(func(hs *HeartbeatService) { hs.SetContract(ContractGoverned) })
	if !strings.Contains(governed, scanMarker) || !strings.Contains(governed, "Review the following tasks") {
		t.Fatalf("a governed heartbeat is no longer given the whole template:\n%.300s", governed)
	}

	sweep := build(func(hs *HeartbeatService) {
		hs.SetContract(ContractGoverned)
		hs.SetRunWithoutTasks(true)
		hs.SetSweepPrompt(true)
	})
	if strings.Contains(sweep, scanMarker) || strings.Contains(sweep, "list_portfolios") || !strings.Contains(sweep, "Current time:") {
		t.Fatalf("sweep prompt:\n%s", sweep)
	}

	legacy := build(func(hs *HeartbeatService) { hs.SetSweepPrompt(true) }) // contract stays legacy
	if !strings.Contains(legacy, scanMarker) || !strings.Contains(legacy, "HEARTBEAT_OK") {
		t.Fatalf("a legacy heartbeat's prompt changed:\n%.300s", legacy)
	}
}
