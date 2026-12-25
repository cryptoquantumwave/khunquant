package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// followUpStarters are the turns a background tool can be started in, and that a follow-up
// can go on for.
func followUpStarters() map[string]context.Context {
	owner := remoteTurn(proposeOwner, "telegram")
	return map[string]context.Context{
		"owner":                    owner,
		"web owner":                webTurn(true),
		"web, not authenticated":   webTurn(false),
		"another sender":           remoteTurn("telegram:999", "telegram"),
		"sub-turn of the owner":    WithSubTurn(owner),
		"sub-turn of another":      WithSubTurn(remoteTurn("telegram:999", "telegram")),
		"cron":                     WithToolContext(WithToolOrigin(context.Background(), OriginCron), "telegram", "1001"),
		"heartbeat":                WithToolContext(WithToolOrigin(context.Background(), OriginHeartbeat), "telegram", "1001"),
		"proactive":                WithToolContext(WithProactiveTurn(context.Background(), proactive.TurnProactive), "telegram", "1001"),
		"untagged, as in embedders": context.Background(),
	}
}

// Whoever started the tool, and for every classified tool and an MCP one, the follow-up may
// not call what the starting turn could not; and with an owner configured it may call no
// trade or funds tool, whoever that was.
func TestFollowUp_NeverMoreThanItsStarter(t *testing.T) {
	armPolicy(t, false, nil)
	armWebGate(t, true)
	names := append(ClassifiedNames(), "mcp_github_create_issue")
	for _, owner := range []bool{true, false} {
		armOwner(t, owner)
		for who, starter := range followUpStarters() {
			followUp := WithFollowUp(starter)
			for _, name := range names {
				before, after := TurnMayCall(starter, name), TurnMayCall(followUp, name)
				if after && !before {
					t.Errorf("owner=%v, %s: the follow-up may call %s and its starter may not", owner, who, name)
				}
				if class := ClassOf(name); owner && after && who != "untagged, as in embedders" && (class == ClassTrade || class == ClassFunds) {
					t.Errorf("%s: the follow-up may call %s", who, name)
				}
			}
			if owner && !ownerOnlyApplies(followUp) {
				t.Errorf("%s: the follow-up passes the owner-only write rule", who)
			}
			if owner && TurnMayCall(followUp, NameProposeOrder) {
				t.Errorf("%s: the follow-up may propose an order", who)
			}
		}
	}
}

// The owner's follow-up reads what the owner's turn reads; another person's does not.
func TestFollowUp_OwnerKeepsReads(t *testing.T) {
	armWebGate(t, true)
	armOwner(t, true)
	starters := followUpStarters()
	for who, want := range map[string]bool{"owner": true, "web owner": true, "another sender": false, "web, not authenticated": false} {
		if got := TurnMayCall(WithFollowUp(starters[who]), NameGetAssetsList); got != want {
			t.Errorf("%s: get_assets_list allowed = %v, want %v", who, got, want)
		}
	}
	// The web route is asked again when the tool runs.
	armWebGate(t, false)
	if TurnMayCall(WithFollowUp(starters["web owner"]), NameGetAssetsList) {
		t.Error("the follow-up of the web chat reads the accounts although the launcher's authentication is gone")
	}
}

// A refusal in the owner's own follow-up asks for the request again. It does not send the
// owner to the owner, which is what another person is told.
func TestFollowUp_RefusalSaysWhatToRepeat(t *testing.T) {
	armOwner(t, true)
	starters := followUpStarters()
	refusals := map[string]func(ctx context.Context) *ToolResult{
		NameTakeSnapshot: func(ctx context.Context) *ToolResult {
			return NewTakeSnapshotTool(config.DefaultConfig(), newTestSnapshotStore(t)).Execute(ctx, map[string]any{"label": "x"})
		},
		NameWebullReconnect: func(ctx context.Context) *ToolResult {
			return NewWebullReconnectTool(config.DefaultConfig()).Execute(ctx, map[string]any{})
		},
		NameExecuteDCAOrder: func(ctx context.Context) *ToolResult {
			return refuseNonOwnerExecution(ctx, NameExecuteDCAOrder, "run a DCA plan")
		},
		NameCreateOrder: func(ctx context.Context) *ToolResult {
			return enforceToolPolicy(ctx, NameCreateOrder, map[string]any{}, false)
		},
		NameWriteFile: func(ctx context.Context) *ToolResult {
			_, res := guardAutonomousWrite(ctx, NameWriteFile, t.TempDir(), true, "USER.md")
			return res
		},
	}
	for name, call := range refusals {
		res := call(WithFollowUp(starters["owner"]))
		if res == nil || !res.IsError || !strings.Contains(res.ForLLM, "what to send again") || strings.Contains(res.ForLLM, "ask the owner") {
			t.Errorf("%s in the owner's follow-up: %+v", name, res)
		}
		res = call(WithFollowUp(starters["another sender"]))
		if res == nil || !res.IsError || strings.Contains(res.ForLLM, "what to send again") {
			t.Errorf("%s in another person's follow-up: %+v", name, res)
		}
	}
	if FollowUpNote(WithFollowUp(starters["another sender"])) != "" || !strings.Contains(FollowUpNote(WithFollowUp(starters["owner"])), sendAgain) {
		t.Error("only the owner's follow-up is told to ask for the request again")
	}
}

// A follow-up neither asks for an operator approval nor uses up one the person gave.
func TestFollowUp_NoOperatorApproval(t *testing.T) {
	store := NewApprovalStore(DefaultApprovalTTL)
	prev := SetApprovalStore(store)
	asked := 0
	prevNotify := SetApprovalNotifier(func(context.Context, string, string, string) error { asked++; return nil })
	t.Cleanup(func() { SetApprovalStore(prev); SetApprovalNotifier(prevNotify) })

	person := remoteTurn("telegram:999", "telegram")
	args := map[string]any{"command": "ls"}
	hash, err := ApprovalArgsHash(args)
	if err != nil {
		t.Fatal(err)
	}
	key := ApprovalKey{Channel: "telegram", ChatID: "chat", SenderID: "telegram:999", Tool: NameExec, ArgsHash: hash}
	code, err := store.Request(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(code, "telegram", "chat", "telegram:999"); err != nil {
		t.Fatal(err)
	}
	if res := checkApproval(WithFollowUp(person), NameExec, args, false); res == nil || !res.IsError || asked != 0 {
		t.Fatalf("the follow-up ran a held call or asked for an approval (asked %d): %+v", asked, res)
	}
	if res := checkApproval(person, NameExec, args, false); res != nil {
		t.Errorf("the approval was used up by the follow-up: %+v", res)
	}
}
