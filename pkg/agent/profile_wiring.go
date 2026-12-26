package agent

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/dashboard"
	"github.com/cryptoquantumwave/khunquant/pkg/intent"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
)

// profileOpenTimeout bounds opening the database and migrating it at startup.
const profileOpenTimeout = 15 * time.Second

// processClock is the clock the agent's profile and intent store reads: nil (time.Now)
// until the gateway binds its shared clock. A store reads it on every call, so a store
// opened before the bind, or by a reload, follows it.
var processClock atomic.Pointer[func() time.Time]

// SetProcessClock makes the agent's profile and intent store read now instead of the
// wall clock. It is process-wide and bound once by the gateway at start-up, next to the
// other process clocks (a locked gateway passes its sim clock); nil restores time.Now.
func SetProcessClock(now func() time.Time) {
	if now == nil {
		processClock.Store(nil)
		return
	}
	processClock.Store(&now)
}

// ProcessNow is the time the agent's profile and intent store reads.
func ProcessNow() time.Time {
	if now := processClock.Load(); now != nil {
		return (*now)()
	}
	//simclock:wall the default when no clock is bound
	return time.Now()
}

// DefaultAgentWorkspace is the workspace of the default ("main") agent: the one
// the shared proactive database lives under and the profile belongs to. It is
// derived from config alone, so every place that needs it (the tools, the
// prompt contributor, the gateway's database helper) agrees without a registry.
func DefaultAgentWorkspace(cfg *config.Config) string {
	defaults := &cfg.Agents.Defaults
	list := cfg.Agents.List
	if len(list) == 0 {
		return resolveAgentWorkspace(nil, defaults)
	}
	// Mirror AgentRegistry.GetDefaultAgent: "main" wins; otherwise the agent
	// marked default, otherwise the first listed.
	pick := &list[0]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Default {
			pick = &list[i]
		}
	}
	for i := range list {
		if routing.NormalizeAgentID(list[i].ID) == "main" {
			pick = &list[i]
			break
		}
	}
	return resolveAgentWorkspace(pick, defaults)
}

// openProfileStore opens the profile store on the default agent's workspace
// through the shared database handle, runs the intent migrations and, on the
// first run only, seeds the profile from USER.md. A store that cannot be opened
// is logged at ERROR and returned as nil: the profile tools are then left out,
// and the agent starts regardless.
//
// It is called from registerSharedTools, which both the CLI agent and the
// gateway reach through NewAgentLoop and which a config reload runs again; the
// shared handle makes that cheap and the migrations and the import are
// idempotent. Closing the handle is the caller's job (the gateway registers
// sqlitex.CloseShared as a shared resource).
func openProfileStore(cfg *config.Config) *intent.Store {
	workspace := DefaultAgentWorkspace(cfg)
	if workspace == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), profileOpenTimeout)
	defer cancel()

	db, err := sqlitex.Shared(workspace)
	if err != nil {
		logger.ErrorCF("agent", "Profile store unavailable: could not open the shared database; profile tools are disabled",
			map[string]any{"workspace": workspace, "error": err.Error()})
		return nil
	}
	store, err := intent.NewStore(ctx, db)
	if err != nil {
		logger.ErrorCF("agent", "Profile store unavailable: migration failed; profile tools are disabled",
			map[string]any{"error": err.Error()})
		return nil
	}
	// The same ledger the gateway's stores write on its shared clock: a store on the wall
	// clock would expire, by today's date, intents a locked instance dated in sim time.
	store.SetClock(ProcessNow)
	if _, err := store.ImportIfEmpty(ctx, filepath.Join(workspace, "USER.md")); err != nil {
		// The store works; only the seed failed. Keep the tools.
		logger.WarnCF("agent", "Could not seed the profile from USER.md",
			map[string]any{"error": err.Error()})
	}
	return store
}

// intentsEnabled reports whether the intent ledger is effectively on: both
// proactive.enabled and proactive.intents.enabled. It is the one switch for the
// intent tools and the intents digest, so they exist together or not at all.
func intentsEnabled(cfg *config.Config) bool {
	return cfg != nil && cfg.Proactive.Effective().Intents
}

// intentTools builds the enabled intent tools over store: none unless the intent
// ledger is on, or when the store is missing. create_intent is registered like any
// tool, and is kept out of autonomous turns by its class (propose), not by being
// absent here.
func intentTools(cfg *config.Config, store *intent.Store, comp tools.IntentCompilerFunc) []tools.Tool {
	if store == nil || !intentsEnabled(cfg) {
		return nil
	}
	var out []tools.Tool
	if cfg.Tools.IsToolEnabled(tools.NameCreateIntent) {
		out = append(out, tools.NewCreateIntentTool(store, cfg).WithCompiler(comp))
	}
	if cfg.Tools.IsToolEnabled(tools.NameListIntents) {
		out = append(out, tools.NewListIntentsTool(store, cfg).WithCompiler(comp))
	}
	if cfg.Tools.IsToolEnabled(tools.NameUpdateIntent) {
		out = append(out, tools.NewUpdateIntentTool(store, cfg).WithCompiler(comp))
	}
	return out
}

// intentCompilerBox holds the compiler behind an atomic pointer (an interface cannot
// be stored in one directly).
type intentCompilerBox struct{ c tools.IntentCompiler }

// SetIntentCompiler gives the intent tools the compiler of the running gateway
// generation, late: the tools are built before the trigger registry exists and
// outlive a generation. The gateway sets it when it builds the compiler and clears
// it (nil) when it stops it. A CLI agent never sets one, and the tools then say that
// nothing watches an intent.
func (al *AgentLoop) SetIntentCompiler(c tools.IntentCompiler) {
	if c == nil {
		al.intentCompiler.Store(nil)
		return
	}
	al.intentCompiler.Store(&intentCompilerBox{c: c})
}

// intentCompilerRoute is what the intent tools call to find the compiler now.
func (al *AgentLoop) intentCompilerRoute() tools.IntentCompiler {
	if b := al.intentCompiler.Load(); b != nil {
		return b.c
	}
	return nil
}

// withIntentsContributor adds the intents digest to the financial context when
// the ledger is on and its store opened. With the default config it returns
// contributors untouched, so every prompt is byte-identical to one built before
// the ledger existed.
func withIntentsContributor(cfg *config.Config, contributors []FinancialContributor, store *intent.Store) []FinancialContributor {
	if store == nil || !intentsEnabled(cfg) {
		return contributors
	}
	return append(contributors, &intentsContributor{store: store})
}

// profileTools builds the enabled profile tools over store, or none when the
// store is missing.
func profileTools(cfg *config.Config, store *intent.Store) []tools.Tool {
	if store == nil {
		return nil
	}
	var out []tools.Tool
	if cfg.Tools.IsToolEnabled(tools.NameGetProfile) {
		out = append(out, tools.NewGetProfileTool(store))
	}
	if cfg.Tools.IsToolEnabled(tools.NameUpdateProfile) {
		out = append(out, tools.NewUpdateProfileTool(store, cfg))
	}
	return out
}

// proposalTools builds propose_order, or nothing while approvals are off (the
// tool does not exist then) or the operator disabled the tool. The tool is
// registered like any other; which turns may call it is decided by
// tools.TurnMayCall, and the approval service it proposes through is attached by
// the gateway.
func proposalTools(cfg *config.Config) []tools.Tool {
	if cfg == nil || !cfg.Proactive.Effective().Approvals || !cfg.Tools.IsToolEnabled(tools.NameProposeOrder) {
		return nil
	}
	return []tools.Tool{tools.NewProposeOrderTool(cfg)}
}

// noticeTools builds list_recent_notices, or nothing while proactive is off: then no
// notice is raised, and what an earlier time recorded is not worth a tool on every turn.
func noticeTools(cfg *config.Config, profiles *intent.Store) []tools.Tool {
	if profiles == nil || !cfg.Proactive.Effective().Enabled || !cfg.Tools.IsToolEnabled(tools.NameListRecentNotices) {
		return nil
	}
	db, err := sqlitex.Shared(DefaultAgentWorkspace(cfg))
	if err != nil {
		logger.ErrorCF("agent", "The record of notices is unavailable; its tool is disabled", map[string]any{"error": err.Error()})
		return nil
	}
	reader := &dashboard.Reader{DB: db, Now: ProcessNow, Zone: func(ctx context.Context) *time.Location {
		prof, err := profiles.Profile(ctx)
		if err != nil {
			prof = intent.DefaultProfile()
		}
		loc, _ := prof.Location()
		return loc
	}}
	return []tools.Tool{tools.NewListRecentNoticesTool(reader, cfg)}
}
