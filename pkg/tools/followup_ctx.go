package tools

import "context"

var ctxKeyFollowUp = &toolCtxKey{"followUp"}

// WithFollowUp tags ctx as the turn that goes on once a background tool (spawn,
// webull_reconnect) has ended. It goes on for the person who started the tool and
// carries their sender, but no message of theirs started it: what did is a tool's
// result, which can hold text a web page wrote.
//
// It is therefore a sub-turn for every rule that asks for the owner's own words
// (checkOwnerTurn with rootOnly: writes, plans, proposals, the profile), and the
// extra tag closes what an owner's sub-turn may still do: trade and move funds
// (followUpMayNotCall) and ask for an operator approval (checkApproval). The tag only
// ever restricts, and a sub-turn started from a follow-up must carry it over.
func WithFollowUp(ctx context.Context) context.Context {
	if IsFollowUp(ctx) {
		return ctx
	}
	return context.WithValue(WithSubTurn(ctx), ctxKeyFollowUp, true)
}

// IsFollowUp reports whether ctx belongs to a follow-up, or to a sub-turn of one.
func IsFollowUp(ctx context.Context) bool {
	v, _ := ctx.Value(ctxKeyFollowUp).(bool)
	return v
}

// ownerFollowUp reports whether ctx is a follow-up of a request the owner made. Such a
// turn may read what the owner may; its refusals ask for the request again instead of
// sending the owner to the owner.
func ownerFollowUp(ctx context.Context) bool {
	if !IsFollowUp(ctx) {
		return false
	}
	cfg := armedConfig.Load()
	if _, ok := ownerOf(cfg); !ok {
		return false
	}
	_, v := checkOwnerTurn(ctx, cfg, false)
	return v == ownerYes
}

// followUpMayNotCall is the follow-up's part of turnMayCall: while an owner is
// configured, no follow-up of a person's request trades or moves funds, exits included.
// Another person's is refused by nonOwnerMayNotCall already; this one adds the owner's.
func followUpMayNotCall(ctx context.Context, name string) bool {
	switch ClassOf(name) {
	case ClassTrade, ClassFunds:
		return ownerFollowUp(ctx)
	}
	return false
}

const sendAgain = "Tell the person in one sentence what to send again as a new message."

// followUpRefusal is the refusal an owner's follow-up gets for what only the owner's own
// message may do. what completes "this turn may not".
func followUpRefusal(tool, what string) *ToolResult {
	return policyRefusal(tool, "this turn may not "+what+": it goes on after a background task ended, and a "+
		"task's result is not the owner's word. Nothing was done. "+sendAgain)
}

// FollowUpNote is what the prompt of a follow-up says about the limits above, or "" for
// a turn whose refusals say it all (a person who is not the owner, no owner configured).
func FollowUpNote(ctx context.Context) string {
	if !ownerFollowUp(ctx) {
		return ""
	}
	return "This turn can read, but it cannot trade, move funds or change plans, alerts, scheduled jobs, snapshots, " +
		"memory, the profile or settings. If the request needs one of these, do not say it is done. " + sendAgain
}
