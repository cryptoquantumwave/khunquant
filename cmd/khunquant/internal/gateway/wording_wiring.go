package gateway

import (
	"slices"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/engine"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// buildDesk is who writes the messages of this generation: the owner's setting (agentic, read
// from this generation's config, so a reload changes it), the agent as a writer, and the
// count of the day and the bound on messages about one thing, which outlive a reload. Everything that gives a message to the agent
// shares the one composer in it, so one message is written at a time.
func buildDesk(d assemblyDeps) *wording.Desk {
	desk := &wording.Desk{
		By:        d.Cfg.WhoWrites,
		OwnerChat: d.Cfg.IsOwnerChat,
		Blocked: func() wording.Reason {
			switch {
			case !d.Cfg.Proactive.Effective().CanDeliver():
				return wording.ReasonNoOwner
			case d.Cognition == nil:
				return wording.ReasonOff
			}
			return ""
		},
	}
	if d.Shared != nil {
		tally, zone, now := &d.Shared.wording, profileZone(d), d.nowFn()
		today := func() string {
			at := now()
			if zone != nil {
				at = at.In(zone())
			}
			return at.Format("2006-01-02")
		}
		desk.Count = func(why wording.Reason, kinds ...wording.Kind) { tally.Add(today(), why, kinds...) }
		desk.Room = func(k wording.Kind, per string) bool { return tally.Take(today(), k, per) }
	}
	if d.AgentLoop != nil {
		lang := ownerLanguage(d)
		comp := engine.NewComposer(agentTurnRunner{run: d.AgentLoop})
		comp.Thai = func() bool { return lang() == intent.LanguageThai }
		desk.Agent = comp
	}
	return desk
}

// anyByAgent reports whether the agent writes any kind of message that can be written
// either way, of those but leaves. Where it writes none, nothing may be able to ask a model.
func anyByAgent(cfg *config.Config, but ...wording.Kind) bool {
	return slices.ContainsFunc(wording.Kinds(), func(s wording.Spec) bool {
		return s.Choice == wording.Switchable && !slices.Contains(but, s.Kind) && cfg.WhoWrites(s.Kind) == wording.ByAgent
	})
}

// agentWritesNotices reports whether the agent may be asked for the words of a notice under
// cfg, so that a share of the budget is kept for them (cognition.Scheduler.ReserveForNotices):
// with live triggers for any kind, without them for what the scheduled tasks and the workflows
// send, and for the digest while attention is live. The background check is a turn of its own and
// needs no words after it.
func agentWritesNotices(cfg *config.Config) bool {
	eff := cfg.Proactive.Effective()
	switch {
	case !eff.CanDeliver():
		return false
	case eff.AttentionMode == config.ProactiveModeLive && eff.TriggersMode == config.ProactiveModeLive:
		return anyByAgent(cfg, wording.BackgroundCheck)
	case eff.AttentionMode == config.ProactiveModeLive && cfg.WhoWrites(wording.Digest) == wording.ByAgent:
		return true
	}
	return slices.ContainsFunc([]wording.Kind{wording.Alerts, wording.DCA, wording.DeltaNeutral, wording.System}, func(k wording.Kind) bool {
		return cfg.WhoWrites(k) == wording.ByAgent
	})
}
