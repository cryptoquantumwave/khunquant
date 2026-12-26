package wording

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sendNames are the ways a message leaves for a person: the bus, the channel manager and the
// owner's notifier. pkg/channels is what carries a message, so only what it puts on the bus
// itself is looked at there.
var sendNames = map[string]bool{
	"PublishOutbound": true, "PublishOutboundMedia": true, "SendMessage": true, "SendMedia": true, "SendAndReport": true,
}

// A sender is a function that sends, how many places in it do, and what it sends: a kind of
// the registry, or why the message has none.
type sender struct {
	n    int
	kind Kind
	why  string
}

const (
	door    = "hands on a message that its caller wrote"
	working = "part of a running turn and not a message of its own: a file, a transcript, reasoning, a progress line"
)

const gw = "cmd/khunquant/internal/gateway/"

var senders = map[string]sender{
	// The doors the messages below go through.
	"pkg/attention/outbox.go:Outbox.deliver":              {1, "", door + " (Outbox.flushWith, by the kinds in it, and the digest)"},
	gw + "attention_wiring.go:attentionDeliverer.Deliver": {1, "", door + " (the outbox)"},
	"pkg/notify/notify.go:Service.Deliver":                {1, "", door},
	"pkg/heartbeat/service.go:HeartbeatService.sendResponse": {1, BackgroundCheck, ""},
	"pkg/proactive/sweep/runner.go:Runner.Run":               {1, BackgroundCheck, ""},

	// Follow the setting.
	gw + "alert_handlers.go:alertSender.send": {1, Alerts, ""},

	// Switchable, and written by code until their features are wired.
	gw + "dca_handler.go:dcaGateDeps.publish":                          {1, DCA, ""},
	gw + "dca_mandate_wiring.go:dcaTeller":                             {1, DCA, ""},
	gw + "delta_neutral_handler.go:handleDeltaNeutralMonitorJob":       {1, DeltaNeutral, ""},
	gw + "dn_workflows_wiring.go:buildDNFlow":                          {1, DeltaNeutral, ""},
	gw + "cron_wiring.go:missedJobNotifier":                            {1, System, ""},
	gw + "ceiling_notice.go:sendCeilingNotices":                        {1, System, ""},
	gw + "notify_wiring.go:deviceNotifier.NotifyInfo":                  {1, System, ""},
	"pkg/devices/service.go:Service.sendNotification":                  {1, System, ""},

	// Written by code whatever the setting.
	"pkg/approval/service.go:Service.deliverCard":         {1, Orders, ""},
	"pkg/approval/execute.go:Service.notifyOutcome":       {1, Orders, ""},
	"pkg/tools/dca_oneshot.go:dcaPreviewSender.ask":       {1, Orders, ""},
	"pkg/agent/loop.go:approvalNotifier":                  {1, Orders, ""},
	"pkg/channels/control.go:BaseChannel.sendControlReply": {1, Commands, ""},
	gw + "control_wiring.go:controlRuntime.attachStop":    {1, Commands, ""},
	"pkg/tools/cron.go:CronTool.ExecuteJob":               {3, Commands, ""},
	"pkg/agent/cognition.go:AgentLoop.inboundSpec":        {2, ModelFailure, ""},

	// Written by the agent whatever the setting.
	"pkg/agent/loop.go:registerSharedTools":                 {1, Conversation, ""}, // the message tool
	"pkg/agent/loop.go:AgentLoop.handleInbound":             {1, Conversation, ""},
	"pkg/agent/loop.go:AgentLoop.PublishResponseIfNeeded":   {1, Conversation, ""},
	"pkg/agent/loop.go:AgentLoop.deliverAsyncToolResult":    {1, Conversation, ""},
	"pkg/agent/loop.go:AgentLoop.runAgentLoop":              {1, Conversation, ""},
	"pkg/agent/loop.go:AgentLoop.runLLMIteration":           {6, "", working},
	"pkg/agent/loop.go:AgentLoop.sendTranscriptionFeedback": {1, "", working},
	"pkg/agent/loop.go:AgentLoop.handleReasoning":           {1, "", working},
	"pkg/agent/loop_pico.go:AgentLoop.publishPicoReasoning": {1, "", working},
	"pkg/agent/loop_pico.go:AgentLoop.publishPicoToolCalls": {1, "", working},
}

type goFile struct {
	path string // from the repo root, with slashes
	ast  *ast.File
}

// goFiles is every Go file of the program that is not a test.
func goFiles(t *testing.T) []goFile {
	t.Helper()
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		if filepath.Dir(root) == root {
			t.Fatal("no go.mod above the test")
		}
		root = filepath.Dir(root)
	}
	var out []goFile
	fset := token.NewFileSet()
	for _, top := range []string{"pkg", "cmd", "web/backend"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")):
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			out = append(out, goFile{filepath.ToSlash(rel), f})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(out) < 100 {
		t.Fatalf("only %d files: the walk is broken", len(out))
	}
	return out
}

// declName is "Type.Method", "function", or the first name of another declaration.
func declName(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil || len(d.Recv.List) == 0 {
			return d.Name.Name
		}
		typ := d.Recv.List[0].Type
		if s, ok := typ.(*ast.StarExpr); ok {
			typ = s.X
		}
		if g, ok := typ.(*ast.IndexExpr); ok {
			typ = g.X
		}
		return fmt.Sprint(typ) + "." + d.Name.Name
	case *ast.GenDecl:
		for _, s := range d.Specs {
			if v, ok := s.(*ast.ValueSpec); ok {
				return "var " + v.Names[0].Name
			}
		}
	}
	return "?"
}

// TestEverySenderIsKnown lists every place that sends a message to a person, with the kind of
// message it is or why it has none. A new place, also in a function that is listed, fails: give
// its message a kind (wording.Kinds) and have wording.Desk write it, or say here why code or a
// model writes it whatever the owner chose.
func TestEverySenderIsKnown(t *testing.T) {
	found := map[string]int{}
	for _, f := range goFiles(t) {
		carrier := strings.HasPrefix(f.path, "pkg/channels/")
		for _, d := range f.ast.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				// Every mention counts and not only a call: a method handed on is a sender too.
				// Deliver is also the name of a flag of the cron jobs, so there it is the calls.
				if s, ok := n.(*ast.SelectorExpr); ok && sendNames[s.Sel.Name] && (!carrier || strings.HasPrefix(s.Sel.Name, "PublishOutbound")) {
					found[f.path+":"+declName(d)]++
				}
				if c, ok := n.(*ast.CallExpr); ok && !carrier {
					if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Deliver" {
						found[f.path+":"+declName(d)]++
					}
				}
				return true
			})
		}
	}
	for at, n := range found {
		s, ok := senders[at]
		if !ok {
			t.Errorf("%s sends a message (%d places) and is not listed", at, n)
			continue
		}
		if s.n != n {
			t.Errorf("%s sends in %d places, %d are listed", at, n, s.n)
		}
		if _, declared := Of(s.kind); declared == (s.why != "") {
			t.Errorf("%s: one of a declared kind and a reason, not %q and %q", at, s.kind, s.why)
		}
	}
	for at := range senders {
		if found[at] == 0 {
			t.Errorf("%s sends nothing any more: take it off the list", at)
		}
	}
}

// The code a kind names as its template exists.
func TestEveryTemplateExists(t *testing.T) {
	have := map[string]bool{}
	for _, f := range goFiles(t) {
		for _, d := range f.ast.Decls {
			have[f.path+":"+declName(d)] = true
		}
	}
	for _, s := range Kinds() {
		if !have[s.Template] {
			t.Errorf("%s: no %s", s.Kind, s.Template)
		}
	}
}
