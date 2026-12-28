// KhunQuant - Ultra-lightweight personal AI agent
// Inspired by and based on nanobot: https://github.com/HKUDS/nanobot
// License: MIT
//
// Copyright (c) 2026 KhunQuant contributors

package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/channels"
	"github.com/cryptoquantumwave/khunquant/pkg/cognition"
	"github.com/cryptoquantumwave/khunquant/pkg/commands"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/constants"
	"github.com/cryptoquantumwave/khunquant/pkg/debugtap"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/media"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
	"github.com/cryptoquantumwave/khunquant/pkg/skills"
	"github.com/cryptoquantumwave/khunquant/pkg/state"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/utils"
	"github.com/cryptoquantumwave/khunquant/pkg/voice"
)

type AgentLoop struct {
	bus              *bus.MessageBus
	cfg              *config.Config
	registry         *AgentRegistry
	state            *state.Manager
	running          atomic.Bool
	contextManager   ContextManager
	fallback         *providers.FallbackChain
	channelManager   *channels.Manager
	mediaStore       media.MediaStore
	intentCompiler   atomic.Pointer[intentCompilerBox]
	transcriber      voice.Transcriber
	cmdRegistry      *commands.Registry
	mcp              mcpRuntime
	steering         *steeringQueue
	activeTurnStates turnRegistry // Root turns running or waiting for their session lock, by turn ID
	sessionLocks     sessionLocks // One holder per session key; see sessionlock.go
	handling         atomic.Int32 // inbound messages Run has taken and not yet handed on or answered, for Idle
	subTurnCounter   atomic.Int64 // Counter for generating unique SubTurn IDs
	modelSearches    modelSearches // What is remembered of web searches by the model (model_search.go)
	mu               sync.RWMutex
	// Track active requests for safe provider cleanup
	activeRequests sync.WaitGroup
	debugTap       *debugtap.Store // nil when dev-mcp is disabled; set via SetDebugTap

	// eventSink is where sub-turn lifecycle events go; nil means nowhere. It is
	// per loop, never package state. See eventsink.go and SetEventBus.
	eventSink atomic.Pointer[sinkHolder]

	// background is the section background turns carry (see background_sections.go).
	// It is created with the loop and handed to the context builder of every agent
	// whenever a registry is installed, so a reload keeps it.
	background *backgroundSections

	// clock is the time the prompts show (SetClock); nil is the wall clock. It is applied
	// to every agent's context builder whenever a registry is installed, so a reload keeps it.
	clock atomic.Pointer[func() time.Time]

	// sched is the cognition scheduler, nil without cognition (see cognition.go).
	sched atomic.Pointer[schedulerHolder]
	reload reloadHold // messages of turns a settings reload cut

	// waitToRetry waits before a failed model call is made again, or until the turn's
	// context is done. Only a test replaces it.
	waitToRetry func(ctx context.Context, d time.Duration) error
}

// errTurnCancelled is the error of a turn that was cancelled around a model call.
var errTurnCancelled = errors.New("the turn was cancelled")

// processOptions configures how a message is processed
type processOptions struct {
	SessionKey              string              // Session identifier for history/context
	Channel                 string              // Target channel for tool execution
	ChatID                  string              // Target chat ID for tool execution
	MessageID               string              // Current inbound platform message ID
	ReplyToMessageID        string              // Current inbound reply target message ID
	SenderID                string              // Current sender ID for dynamic context
	SenderDisplayName       string              // Current sender display name for dynamic context
	WebAuthenticated        bool                // The message came over a pico connection authenticated with the pico token (never set for a sub-turn; a follow-up has its starter's)
	UserMessage             string              // User message content (may include prefix)
	ForcedSkills            []string            // Skills to carry in full in a light prompt (PromptFull already has them all)
	PromptMode              PromptMode          // PromptFull (default: user turns), PromptLight (background turns) or PromptProactive
	SystemPromptOverride    string              // Override the default system prompt (Used by SubTurns)
	Media                   []string            // media:// refs from inbound message
	InitialSteeringMessages []providers.Message // Steering messages from refactor/agent
	DefaultResponse         string              // Response when LLM returns empty
	EnableSummary           bool                // Whether to trigger summarization
	SendResponse            bool                // Whether to send response via bus
	AllowInterimPicoPublish bool                // Whether pico tool-call interim text can be published when SendResponse is false
	SuppressToolFeedback    bool                // Whether to suppress inline tool feedback messages
	NoHistory               bool                // If true, don't load session history (for heartbeat)
	SkipInitialSteeringPoll bool                // If true, skip the steering poll at loop start (used by Continue)
	SkipAddUserMessage      bool                // If true, skip adding UserMessage to session history
	SessionMessage          string              // What the session keeps in place of UserMessage, when set
	FollowUpOf              *asyncStart         // The turn this one goes on with, for the follow-up of a background tool

	// The fields below are set by RunProactiveTurn only, but for NoOutbound; their
	// zero values are the behaviour of every other turn.

	// ExtraTools are registered for this turn only, on a clone of the agent's
	// registry. Every registry use of the turn goes through the clone.
	ExtraTools []tools.Tool
	// ToolFilter, when set, limits the turn's registry clone to the tools it
	// returns true for, applied before ExtraTools are added. A tool it rejects
	// is absent from the turn, not just from its definitions: calling it by
	// name is "tool not found". It narrows only; the turn's origin policy is
	// checked as for any turn. nil means every tool of the agent.
	ToolFilter func(name string) bool
	// OfferLoadSkill is BuildOptions.OfferLoadSkill for a PromptProactive turn.
	OfferLoadSkill bool
	// NoBackgroundSections is BuildOptions.NoBackgroundSections.
	NoBackgroundSections bool
	// LeanPrompt is BuildOptions.Lean for a PromptProactive turn.
	LeanPrompt bool
	// MaxIterations, when positive and below the agent's own limit, is the limit of
	// this turn's model calls. Zero keeps the agent's.
	MaxIterations int
	// EndTurnWhen, when set, is asked after every iteration that ran tools, once their
	// results are in the transcript: true ends the turn there, with no further model
	// call. It is for a turn whose answer is a recorded decision, so that the model is
	// not called once more only to write a reply nobody reads.
	EndTurnWhen func() bool
	// ModelOverride pins the model tier for every iteration of the turn,
	// instead of letting the router score the message.
	ModelOverride modelOverride
	// NoOutbound makes the turn publish nothing: no tool output, media,
	// reasoning, interim text, retry notice or async-task result reaches the
	// bus, whatever a tool returns, and the turn does not record its channel as
	// the last active one. The turn's caller decides what, if anything, is said.
	NoOutbound bool
	// NoModelRetry ends the turn at the first model call that fails, for a caller with
	// something else to send at once.
	NoModelRetry bool
	// Report, when set, receives the provider usage and the model of the turn.
	Report *turnReport
	// UsageSink, when set, is called once as the turn finishes (also when it
	// fails) with the provider usage summed over every LLM call of the turn and
	// of the sub-turns that ran inside it. A sub-turn that outlives the turn is
	// not counted. nil = nothing is collected.
	UsageSink func(providers.UsageInfo)
}

// modelOverride selects the model tier of a turn.
type modelOverride int

const (
	modelRouted  modelOverride = iota // default: the router decides (user turns)
	modelPrimary                      // the agent's normal model, whatever the router would say
	modelLight                        // the light model when the agent has one, else the normal model
)

// promptBuildOptions is the system prompt selection for a turn. Every
// BuildMessages call of the turn, the context-usage estimate and the budget
// check must use the same value, or an estimate based on one prompt would be
// compared against a request built with another.
func (o processOptions) promptBuildOptions() BuildOptions {
	return BuildOptions{
		Mode: o.PromptMode, ForcedSkills: o.ForcedSkills, OfferLoadSkill: o.OfferLoadSkill,
		NoBackgroundSections: o.NoBackgroundSections, Lean: o.LeanPrompt,
	}
}

// iterationLimit is the number of model calls the turn may make: the agent's limit,
// or the turn's own when that is lower.
func (o processOptions) iterationLimit(agent *AgentInstance) int {
	limit := agent.MaxIterations
	if o.MaxIterations > 0 && (limit <= 0 || o.MaxIterations < limit) {
		limit = o.MaxIterations
	}
	return limit
}

type continuationTarget struct {
	SessionKey string
	Channel    string
	ChatID     string
}

// errMalformedModelOutput marks a turn that ended with the model's own
// tool-call or chat-template markup where a tool call or an answer belonged.
var errMalformedModelOutput = errors.New("model reply was tool-call markup, not a tool call or an answer")

const (
	defaultResponse           = tools.EmptyReply
	toolLimitResponse         = tools.ToolLimitReply
	sessionKeyAgentPrefix     = "agent:"
	metadataKeyAccountID      = "account_id"
	metadataKeyGuildID        = "guild_id"
	metadataKeyTeamID         = "team_id"
	metadataKeyParentPeerKind = "parent_peer_kind"
	metadataKeyParentPeerID   = "parent_peer_id"
	metadataKeyReplyToMessage = "reply_to_message_id"
)

func NewAgentLoop(
	cfg *config.Config,
	msgBus *bus.MessageBus,
	provider providers.LLMProvider,
) *AgentLoop {
	registry := NewAgentRegistry(cfg, provider)

	// Set up shared fallback chain
	cooldown := providers.NewCooldownTracker()
	fallbackChain := providers.NewFallbackChain(cooldown)

	// Create state manager using default agent's workspace for channel recording
	defaultAgent := registry.GetDefaultAgent()
	var stateManager *state.Manager
	if defaultAgent != nil {
		stateManager = state.NewManager(defaultAgent.Workspace)
	}

	// C-4: give the daily loss limit somewhere to survive a restart. Every mode
	// that runs trading tools (agent, gateway, cron, launcher) builds an
	// AgentLoop, so wiring it here covers all of them; left unset, the limit
	// silently resets to zero on every restart.
	if defaultAgent != nil && defaultAgent.Workspace != "" {
		broker.GlobalLossTracker.SetStorePath(broker.LossStatePath(defaultAgent.Workspace))
	}

	armToolPolicy(cfg, msgBus)

	al := &AgentLoop{
		bus:         msgBus,
		cfg:         cfg,
		registry:    registry,
		state:       stateManager,
		fallback:    fallbackChain,
		cmdRegistry: commands.NewRegistry(commands.BuiltinDefinitions()),
		steering:    newSteeringQueue(SteeringOneAtATime),
		background:  &backgroundSections{},
		waitToRetry: providers.WaitToRetry,
	}

	// Register shared tools to all agents (needs al for SubTurnSpawner)
	registerSharedTools(al, cfg, msgBus, registry, provider)

	// Initialize context manager (must be done after registry is set up)
	al.contextManager = al.resolveContextManager()

	return al
}

// resolveContextManager constructs the ContextManager for this AgentLoop from config.
// Falls back to "legacy" if no context_manager is configured or the named one fails.
func (al *AgentLoop) resolveContextManager() ContextManager {
	name := al.cfg.Agents.Defaults.ContextManager
	if name == "" {
		name = "seahorse"
	}

	factory, ok := lookupContextManager(name)
	if !ok {
		logger.WarnCF("agent", "Unknown context manager, falling back to legacy",
			map[string]any{"name": name})
		factory, _ = lookupContextManager("legacy")
	}

	cfg := al.cfg.Agents.Defaults.ContextManagerConfig
	cm, err := factory(cfg, al)
	if err != nil {
		logger.WarnCF("agent", "Failed to initialize context manager, falling back to legacy",
			map[string]any{"name": name, "error": err.Error()})
		legacyFactory, _ := lookupContextManager("legacy")
		cm, _ = legacyFactory(nil, al)
	}
	return cm
}

// registerSharedTools registers tools that are shared across all agents (web, message, spawn).
func registerSharedTools(
	al *AgentLoop,
	cfg *config.Config,
	msgBus *bus.MessageBus,
	registry *AgentRegistry,
	provider providers.LLMProvider,
) {
	al.attachBackgroundSections(registry)

	allowReadPaths := buildAllowReadPatterns(cfg)

	// The profile tools share one store (the user has one profile) and are
	// built once here, so they reach both the CLI agent and the gateway and are
	// rebuilt with the new config on every reload. See profile_wiring.go.
	profileStore := openProfileStore(cfg)
	profile := profileTools(cfg, profileStore)
	// The intent tools share that store and exist only while the intent ledger is
	// on (proactive.enabled and proactive.intents.enabled); a reload builds them
	// afresh, so switching it on or off takes effect without a restart.
	profile = append(profile, intentTools(cfg, profileStore, al.intentCompilerRoute)...)
	// propose_order exists only while approvals are on (proactive.enabled and
	// proactive.approvals.enabled); a reload builds it afresh.
	profile = append(profile, proposalTools(cfg)...)
	profile = append(profile, noticeTools(cfg, profileStore)...)

	for _, agentID := range registry.ListAgentIDs() {
		agent, ok := registry.GetAgent(agentID)
		if !ok {
			continue
		}

		for _, pt := range profile {
			agent.Tools.Register(pt)
		}

		if cfg.Tools.IsToolEnabled("web") {
			agent.Tools.AllowWebSearch()
			searchTool, err := tools.NewWebSearchTool(tools.WebSearchToolOptions{
				BraveAPIKeys:         config.MergeAPIKeys(cfg.Tools.Web.Brave.APIKey, cfg.Tools.Web.Brave.APIKeys),
				BraveMaxResults:      cfg.Tools.Web.Brave.MaxResults,
				BraveEnabled:         cfg.Tools.Web.Brave.Enabled,
				TavilyAPIKeys:        config.MergeAPIKeys(cfg.Tools.Web.Tavily.APIKey, cfg.Tools.Web.Tavily.APIKeys),
				TavilyBaseURL:        cfg.Tools.Web.Tavily.BaseURL,
				TavilyMaxResults:     cfg.Tools.Web.Tavily.MaxResults,
				TavilyEnabled:        cfg.Tools.Web.Tavily.Enabled,
				DuckDuckGoMaxResults: cfg.Tools.Web.DuckDuckGo.MaxResults,
				DuckDuckGoEnabled:    cfg.Tools.Web.DuckDuckGo.Enabled,
				PerplexityAPIKeys: config.MergeAPIKeys(
					cfg.Tools.Web.Perplexity.APIKey,
					cfg.Tools.Web.Perplexity.APIKeys,
				),
				PerplexityMaxResults: cfg.Tools.Web.Perplexity.MaxResults,
				PerplexityEnabled:    cfg.Tools.Web.Perplexity.Enabled,
				SearXNGBaseURL:       cfg.Tools.Web.SearXNG.BaseURL,
				SearXNGMaxResults:    cfg.Tools.Web.SearXNG.MaxResults,
				SearXNGEnabled:       cfg.Tools.Web.SearXNG.Enabled,
				GLMSearchAPIKey:      cfg.Tools.Web.GLMSearch.APIKey,
				GLMSearchBaseURL:     cfg.Tools.Web.GLMSearch.BaseURL,
				GLMSearchEngine:      cfg.Tools.Web.GLMSearch.SearchEngine,
				GLMSearchMaxResults:  cfg.Tools.Web.GLMSearch.MaxResults,
				GLMSearchEnabled:     cfg.Tools.Web.GLMSearch.Enabled,
				Proxy:                cfg.Tools.Web.Proxy,
			})
			if err != nil {
				logger.ErrorCF("agent", "Failed to create web search tool", map[string]any{"error": err.Error()})
			} else {
				agent.Tools.Register(tools.WebSearchWithModel(searchTool, agentModelSearch{al, agent}))
			}
		}
		if cfg.Tools.IsToolEnabled("web_fetch") {
			fetchTool, err := tools.NewWebFetchToolWithProxy(50000, cfg.Tools.Web.Proxy, cfg.Tools.Web.FetchLimitBytes)
			if err != nil {
				logger.ErrorCF("agent", "Failed to create web fetch tool", map[string]any{"error": err.Error()})
			} else {
				agent.Tools.Register(fetchTool)
			}
		}

		// Hardware tools (I2C, SPI) - Linux only, returns error on other platforms
		if cfg.Tools.IsToolEnabled("i2c") {
			agent.Tools.Register(tools.NewI2CTool())
		}
		if cfg.Tools.IsToolEnabled("spi") {
			agent.Tools.Register(tools.NewSPITool())
		}
		// Serial port tool - cross-platform (Linux/macOS/Windows), opt-in
		if cfg.Tools.IsToolEnabled("serial") {
			agent.Tools.Register(tools.NewSerialTool())
		}

		// Message tool
		if cfg.Tools.IsToolEnabled("message") {
			messageTool := tools.NewMessageTool()
			messageTool.SetSendCallback(func(channel, chatID, content string) error {
				pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer pubCancel()
				return msgBus.PublishOutbound(pubCtx, bus.OutboundMessage{
					Channel: channel,
					ChatID:  chatID,
					Content: content,
				})
			})
			agent.Tools.Register(messageTool)
		}

		// Send file tool (outbound media via MediaStore — store injected later by SetMediaStore)
		if cfg.Tools.IsToolEnabled("send_file") {
			sendFileTool := tools.NewSendFileTool(
				agent.Workspace,
				cfg.Agents.Defaults.RestrictToWorkspace,
				cfg.Agents.Defaults.GetMaxMediaSize(),
				nil,
				allowReadPaths,
			)
			agent.Tools.Register(sendFileTool)
		}

		// Skill discovery and installation tools
		skills_enabled := cfg.Tools.IsToolEnabled("skills")
		find_skills_enable := cfg.Tools.IsToolEnabled("find_skills")
		install_skills_enable := cfg.Tools.IsToolEnabled("install_skill")
		if skills_enabled && (find_skills_enable || install_skills_enable) {
			registryMgr := skills.NewRegistryManagerFromConfig(skills.RegistryConfig{
				MaxConcurrentSearches: cfg.Tools.Skills.MaxConcurrentSearches,
				ClawHub:               skills.ClawHubConfig(cfg.Tools.Skills.Registries.ClawHub),
			})

			if find_skills_enable {
				searchCache := skills.NewSearchCache(
					cfg.Tools.Skills.SearchCache.MaxSize,
					time.Duration(cfg.Tools.Skills.SearchCache.TTLSeconds)*time.Second,
				)
				agent.Tools.Register(tools.NewFindSkillsTool(registryMgr, searchCache))
			}

			if install_skills_enable {
				agent.Tools.Register(tools.NewInstallSkillTool(registryMgr, agent.Workspace))
			}
		}

		// load_skill reads an installed skill through the loader the system
		// prompt lists skills from. It does not need the skill registries, so
		// it is not gated on the "skills" master switch: a light prompt names
		// skills the model can only read through this tool.
		if cfg.Tools.IsToolEnabled("load_skill") && agent.ContextBuilder != nil {
			agent.Tools.Register(tools.NewLoadSkillTool(agent.ContextBuilder.SkillsLoader()))
		}

		// Spawn and spawn_status tools share a SubagentManager.
		// Construct it when either tool is enabled (both require subagent).
		spawnEnabled := cfg.Tools.IsToolEnabled("spawn")
		spawnStatusEnabled := cfg.Tools.IsToolEnabled("spawn_status")
		if (spawnEnabled || spawnStatusEnabled) && cfg.Tools.IsToolEnabled("subagent") {
			subagentManager := tools.NewSubagentManager(provider, agent.Model, agent.Workspace)
			subagentManager.SetLLMOptions(agent.MaxTokens, agent.Temperature)
			// Clone the parent's tool registry so subagents can use all
			// tools registered so far (file, web, etc.) but NOT spawn/
			// spawn_status which are added below — preventing recursive
			// subagent spawning.
			subagentManager.SetTools(agent.Tools.Clone())
			if spawnEnabled {
				spawnTool := tools.NewSpawnTool(subagentManager)
				currentAgentID := agentID
				spawnTool.SetAllowlistChecker(func(targetAgentID string) bool {
					return registry.CanSpawnSubagent(currentAgentID, targetAgentID)
				})

				// Set SubTurnSpawner for direct sub-turn execution
				spawner := NewSubTurnSpawner(al, currentAgentID)
				spawnTool.SetSpawner(spawner)

				agent.Tools.Register(spawnTool)

				// Also register the synchronous subagent tool
				subagentTool := tools.NewSubagentTool(subagentManager)
				subagentTool.SetSpawner(spawner)
				agent.Tools.Register(subagentTool)

				// Also register the delegate tool for cross-agent task handoff
				delegateTool := tools.NewDelegateTool()
				delegateTool.SetSpawner(spawner)
				delegateTool.SetAllowlistChecker(func(targetAgentID string) bool {
					return registry.CanSpawnSubagent(currentAgentID, targetAgentID)
				})
				delegateTool.SetSelfAgentID(currentAgentID)
				agent.Tools.Register(delegateTool)
			}
		}
	}
}

func (al *AgentLoop) Run(ctx context.Context) error {
	al.running.Store(true)

	if err := al.ensureMCPInitialized(ctx); err != nil {
		return err
	}

	idleTicker := time.NewTicker(100 * time.Millisecond)
	defer idleTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-idleTicker.C:
			if !al.running.Load() {
				return nil
			}
		case msg, ok := <-al.bus.InboundChan():
			if !ok {
				return nil
			}
			// With cognition on, the message becomes a job (its route and session
			// are resolved first) and Run goes on reading; otherwise it is handled
			// right here, as it always was.
			al.handling.Add(1)
			if !al.dispatchInbound(ctx, msg) {
				al.handleInbound(ctx, msg)
			}
			al.handling.Add(-1)
		}
	}
}

// handleInbound runs one inbound message to its reply: the turn, then the
// publish of what it answered unless the message tool already did. It returns
// the turn's error (the reply to it has been published). Run calls it for each
// message, or the scheduler does from a job.
func (al *AgentLoop) handleInbound(ctx context.Context, msg bus.InboundMessage) error {
	// Process message
	// TODO: Re-enable media cleanup after inbound media is properly consumed by the agent.
	// Currently disabled because files are deleted before the LLM can access their content.
	// defer func() {
	// 	if al.mediaStore != nil && msg.MediaScope != "" {
	// 		if releaseErr := al.mediaStore.ReleaseAll(msg.MediaScope); releaseErr != nil {
	// 			logger.WarnCF("agent", "Failed to release media", map[string]any{
	// 				"scope": msg.MediaScope,
	// 				"error": releaseErr.Error(),
	// 			})
	// 		}
	// 	}
	// }()

	// Name the turn before it starts, so that afterwards we can ask what
	// the message tool did during this turn and no other. Heartbeat
	// and cron turns run concurrently with this one on the same tool
	// instances; without a turn of its own to ask about, a message a
	// heartbeat sends would make this turn's reply look already sent.
	turnID := tools.NewTurnID()
	response, err := al.processMessage(tools.WithTurnID(ctx, turnID), msg)
	procErr := err
	// Only a person's turn is told about: a follow-up on "system" has nobody waiting.
	cut := msg.Channel != "system" && cutByReload(ctx, err)
	if err != nil {
		if cut {
			logger.InfoCF("agent", "Turn stopped by a settings reload",
				map[string]any{"channel": msg.Channel, "chat_id": msg.ChatID})
			channel, chatID := replyTarget(msg)
			al.sendAfterReload(bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: al.reloadNotice(msg)})
		} else if errors.Is(err, errTurnCancelled) && msg.Channel != "system" {
			// Whoever ended the turn (/stop) has answered for it.
			logger.InfoCF("agent", "Turn cancelled, nothing sent", map[string]any{"channel": msg.Channel, "chat_id": msg.ChatID})
		} else if msg.Channel == "system" {
			// A failed follow-up of a turn the assistant started tells nobody, so it is said here.
			logger.WarnCF("agent", "The follow-up of a background task failed",
				map[string]any{"sender_id": msg.SenderID, "chat_id": msg.ChatID, "error": err.Error()})
			response = followUpFailure(msg, err)
		} else {
			response = providers.FriendlyError(err)
		}
	}
	channel, chatID := replyTarget(msg)

	if response != "" {
		// Check if the message tool already sent to this chat during
		// this turn. If so, skip publishing to avoid duplicate
		// messages to the user.
		alreadySent := al.messageSentInTurn(turnID, channel, chatID)

		if !alreadySent && cut {
			// The answer was ready as the reload cut the turn: its context can no longer publish.
			al.sendAfterReload(bus.OutboundMessage{Channel: channel, ChatID: chatID, Content: response})
		} else if !alreadySent {
			al.bus.PublishOutbound(ctx, bus.OutboundMessage{
				Channel: channel,
				ChatID:  chatID,
				Content: response,
			})
			logger.InfoCF("agent", "Published outbound response",
				map[string]any{
					"channel":     channel,
					"chat_id":     chatID,
					"content_len": len(response),
				})
		} else {
			logger.DebugCF(
				"agent",
				"Skipped outbound (message tool already sent)",
				map[string]any{"channel": channel},
			)
		}
	}

	// This loop named the turn, so it clears the turn's state.
	al.clearTurnMessageState(turnID)
	return procErr
}

// messageSentInTurn reports whether the message tool sent to channel+chatID
// during the turn.
//
// Every agent has its own MessageTool, and the one that sent need not belong
// to the agent the message was routed to: a delegated sub-turn runs with the
// target agent's tools while sharing the parent's turn ID. Turn IDs are unique
// across agents, so asking all of them is exact, and saves resolving the route
// a second time.
func (al *AgentLoop) messageSentInTurn(turnID, channel, chatID string) bool {
	if turnID == "" {
		return false
	}
	sent := false
	al.forEachMessageTool(func(mt *tools.MessageTool) {
		if mt.HasSentToInTurn(turnID, channel, chatID) {
			sent = true
		}
	})
	return sent
}

// clearTurnMessageState drops what the message tools remember about the turn.
// It is called by whoever created the turn ID, once the turn's outcome has
// been decided.
func (al *AgentLoop) clearTurnMessageState(turnID string) {
	if turnID == "" {
		return
	}
	al.forEachMessageTool(func(mt *tools.MessageTool) {
		mt.ClearTurn(turnID)
	})
}

func (al *AgentLoop) forEachMessageTool(fn func(*tools.MessageTool)) {
	registry := al.GetRegistry()
	if registry == nil {
		return
	}
	for _, agentID := range registry.ListAgentIDs() {
		agent, ok := registry.GetAgent(agentID)
		if !ok {
			continue
		}
		if tool, ok := agent.Tools.Get(tools.NameMessage); ok {
			if mt, ok := tool.(*tools.MessageTool); ok {
				fn(mt)
			}
		}
	}
}

// drainBusToSteering consumes inbound messages and redirects messages from the
// active scope into the steering queue. Messages from other scopes are requeued
// so they can be processed normally after the active turn. It drains all
// immediately available messages, blocking for the first one until ctx is done.
//
// DEAD CODE: nothing calls this. It is kept, unwired, for the scheduler work
// that will route inbound messages while a turn is running. Do not wire it up
// as it stands: it competes with Run for the inbound channel, and a message it
// requeues goes to the back of the queue, behind anything that arrived since.
func (al *AgentLoop) drainBusToSteering(ctx context.Context, activeScope, activeAgentID string) {
	blocking := true
	for {
		var msg bus.InboundMessage

		if blocking {
			// Block waiting for the first available message or ctx cancellation.
			select {
			case <-ctx.Done():
				return
			case m, ok := <-al.bus.InboundChan():
				if !ok {
					return
				}
				msg = m
			}
		} else {
			// Non-blocking: drain any remaining queued messages, return when empty.
			select {
			case m, ok := <-al.bus.InboundChan():
				if !ok {
					return
				}
				msg = m
			default:
				return
			}
		}
		blocking = false

		msgScope, _, scopeOK := al.resolveSteeringTarget(msg)
		if !scopeOK || msgScope != activeScope {
			if err := al.requeueInboundMessage(msg); err != nil {
				logger.WarnCF("agent", "Failed to requeue non-steering inbound message", map[string]any{
					"error":     err.Error(),
					"channel":   msg.Channel,
					"sender_id": msg.SenderID,
				})
			}
			continue
		}

		// Transcribe audio if needed before steering, so the agent sees text.
		msg, _ = al.transcribeAudioInMessage(ctx, msg)

		logger.InfoCF("agent", "Redirecting inbound message to steering queue",
			map[string]any{
				"channel":     msg.Channel,
				"sender_id":   msg.SenderID,
				"content_len": len(msg.Content),
				"scope":       activeScope,
			})

		if err := al.enqueueSteeringMessage(activeScope, activeAgentID, providers.Message{
			Role:    "user",
			Content: msg.Content,
			Media:   append([]string(nil), msg.Media...),
		}); err != nil {
			logger.WarnCF("agent", "Failed to steer message, will be lost",
				map[string]any{
					"error":   err.Error(),
					"channel": msg.Channel,
				})
		}
	}
}
func (al *AgentLoop) Stop() {
	al.running.Store(false)
}

// SentInTurn reports whether the message tool sent to the chat during the turn of ctx, for
// a caller that will publish nothing for it, and forgets the turn.
func (al *AgentLoop) SentInTurn(ctx context.Context, channel, chatID string) bool {
	turnID := tools.TurnID(ctx)
	defer al.clearTurnMessageState(turnID)
	return al.messageSentInTurn(turnID, channel, chatID)
}

// PublishResponseIfNeeded publishes a turn's final response unless the message
// tool already sent to the same chat during that turn.
//
// "That turn" is the turn ID carried in ctx. The caller runs the turn first
// and calls this afterwards, so it must have put the ID in ctx itself, before
// the turn (tools.WithTurnID): an ID the agent loop mints on its own is cleared
// when the turn returns, and with no ID there is nothing to ask about and the
// response is always published. Because the caller owns the ID, this is also
// where the turn's message state is released - nothing asks about it again.
func (al *AgentLoop) PublishResponseIfNeeded(ctx context.Context, channel, chatID, sessionKey, response string) {
	turnID := tools.TurnID(ctx)
	defer al.clearTurnMessageState(turnID)

	if response == "" {
		return
	}

	alreadySentToSameChat := al.messageSentInTurn(turnID, channel, chatID)

	if alreadySentToSameChat {
		logger.DebugCF(
			"agent",
			"Skipped outbound (message tool already sent to same chat)",
			map[string]any{"channel": channel, "chat_id": chatID},
		)
		return
	}

	al.bus.PublishOutbound(ctx, bus.OutboundMessage{
		Channel: channel,
		ChatID:  chatID,
		Content: response,
	})
	logger.InfoCF("agent", "Published outbound response",
		map[string]any{
			"channel":     channel,
			"chat_id":     chatID,
			"content_len": len(response),
		})
}

func (al *AgentLoop) buildContinuationTarget(msg bus.InboundMessage) (*continuationTarget, error) {
	if msg.Channel == "system" {
		return nil, nil
	}

	route, _, err := al.resolveMessageRoute(msg)
	if err != nil {
		return nil, err
	}

	return &continuationTarget{
		SessionKey: resolveScopeKey(route, msg.SessionKey),
		Channel:    msg.Channel,
		ChatID:     msg.ChatID,
	}, nil
}

// Close releases resources held by agent session stores. Call after Stop.
func (al *AgentLoop) Close() {
	mcpManager := al.mcp.takeManager()

	if mcpManager != nil {
		if err := mcpManager.Close(); err != nil {
			logger.ErrorCF("agent", "Failed to close MCP manager",
				map[string]any{
					"error": err.Error(),
				})
		}
	}

	al.GetRegistry().Close()
}

func (al *AgentLoop) RegisterTool(tool tools.Tool) {
	registry := al.GetRegistry()
	for _, agentID := range registry.ListAgentIDs() {
		if agent, ok := registry.GetAgent(agentID); ok {
			agent.Tools.Register(tool)
		}
	}
}

func (al *AgentLoop) SetChannelManager(cm *channels.Manager) {
	al.channelManager = cm
}

// ReloadProviderAndConfig atomically swaps the provider and config with proper synchronization.
// It uses a context to allow timeout control from the caller.
// Returns an error if the reload fails or context is canceled.
func (al *AgentLoop) ReloadProviderAndConfig(
	ctx context.Context,
	provider providers.LLMProvider,
	cfg *config.Config,
) error {
	// Validate inputs
	if provider == nil {
		return fmt.Errorf("provider cannot be nil")
	}
	if cfg == nil {
		return fmt.Errorf("config cannot be nil")
	}

	// Create new registry with updated config and provider
	// Wrap in defer/recover to handle any panics gracefully
	var registry *AgentRegistry
	var panicErr error
	done := make(chan struct{}, 1)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				panicErr = fmt.Errorf("panic during registry creation: %v", r)
				logger.ErrorCF("agent", "Panic during registry creation",
					map[string]any{"panic": r})
			}
			close(done)
		}()

		registry = NewAgentRegistry(cfg, provider)
	}()

	// Wait for completion or context cancellation
	select {
	case <-done:
		if registry == nil {
			if panicErr != nil {
				return fmt.Errorf("registry creation failed: %w", panicErr)
			}
			return fmt.Errorf("registry creation failed (nil result)")
		}
	case <-ctx.Done():
		return fmt.Errorf("context canceled during registry creation: %w", ctx.Err())
	}

	// Check context again before proceeding
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("context canceled after registry creation: %w", err)
	}

	// Ensure shared tools are re-registered on the new registry
	registerSharedTools(al, cfg, al.bus, registry, provider)

	// Re-arm policy before the swap. Either order leaves a brief window in
	// which old tools meet new policy or vice versa; this order means turning
	// paper mode on starts refusing unsimulated tools no later than the new
	// tools start simulating.
	armToolPolicy(cfg, al.bus)

	// Atomically swap the config and registry under write lock
	// This ensures readers see a consistent pair
	al.mu.Lock()
	oldRegistry := al.registry

	// Store new values
	al.cfg = cfg
	al.registry = registry

	// Also update fallback chain with new config
	al.fallback = providers.NewFallbackChain(providers.NewCooldownTracker())

	al.mu.Unlock()

	// Close old provider after releasing the lock
	// This prevents blocking readers while closing
	if oldProvider, ok := extractProvider(oldRegistry); ok {
		if stateful, ok := oldProvider.(providers.StatefulProvider); ok {
			// Give in-flight requests a moment to complete
			// Use a reasonable timeout that balances cleanup vs resource usage
			select {
			case <-time.After(100 * time.Millisecond):
				stateful.Close()
			case <-ctx.Done():
				// Context canceled, close immediately but log warning
				logger.WarnCF("agent", "Context canceled during provider cleanup, forcing close",
					map[string]any{"error": ctx.Err()})
				stateful.Close()
			}
		}
	}

	logger.InfoCF("agent", "Provider and config reloaded successfully",
		map[string]any{
			"model": cfg.Agents.Defaults.GetModelName(),
		})

	return nil
}

// GetRegistry returns the current registry (thread-safe)
func (al *AgentLoop) GetRegistry() *AgentRegistry {
	al.mu.RLock()
	defer al.mu.RUnlock()
	return al.registry
}

// GetConfig returns the current config (thread-safe)
func (al *AgentLoop) GetConfig() *config.Config {
	al.mu.RLock()
	defer al.mu.RUnlock()
	return al.cfg
}

// SetMediaStore injects a MediaStore for media lifecycle management.
func (al *AgentLoop) SetMediaStore(s media.MediaStore) {
	al.mediaStore = s

	// Propagate store to all registered tools that can emit media.
	registry := al.GetRegistry()
	for _, agentID := range registry.ListAgentIDs() {
		if agent, ok := registry.GetAgent(agentID); ok {
			agent.Tools.SetMediaStore(s)
		}
	}
}

// SetTranscriber injects a voice transcriber for agent-level audio transcription.
func (al *AgentLoop) SetTranscriber(t voice.Transcriber) {
	al.transcriber = t
}

var audioAnnotationRe = regexp.MustCompile(`\[(voice|audio)(?::[^\]]*)?\]`)

// transcribeAudioInMessage resolves audio media refs, transcribes them, and
// replaces audio annotations in msg.Content with the transcribed text.
// Returns the (possibly modified) message and true if audio was transcribed.
func (al *AgentLoop) transcribeAudioInMessage(ctx context.Context, msg bus.InboundMessage) (bus.InboundMessage, bool) {
	if al.transcriber == nil || al.mediaStore == nil || len(msg.Media) == 0 {
		return msg, false
	}

	// Transcribe each audio media ref in order.
	var transcriptions []string
	for _, ref := range msg.Media {
		path, meta, err := al.mediaStore.ResolveWithMeta(ref)
		if err != nil {
			logger.WarnCF("voice", "Failed to resolve media ref", map[string]any{"ref": ref, "error": err})
			continue
		}
		if !utils.IsAudioFile(meta.Filename, meta.ContentType) {
			continue
		}
		result, err := al.transcriber.Transcribe(ctx, path)
		if err != nil {
			logger.WarnCF("voice", "Transcription failed", map[string]any{"ref": ref, "error": err})
			transcriptions = append(transcriptions, "")
			continue
		}
		transcriptions = append(transcriptions, result.Text)
	}

	if len(transcriptions) == 0 {
		return msg, false
	}

	al.sendTranscriptionFeedback(ctx, msg.Channel, msg.ChatID, msg.MessageID, transcriptions)

	// Replace audio annotations sequentially with transcriptions.
	idx := 0
	newContent := audioAnnotationRe.ReplaceAllStringFunc(msg.Content, func(match string) string {
		if idx >= len(transcriptions) {
			return match
		}
		text := transcriptions[idx]
		idx++
		return "[voice: " + text + "]"
	})

	// Append any remaining transcriptions not matched by an annotation.
	for ; idx < len(transcriptions); idx++ {
		newContent += "\n[voice: " + transcriptions[idx] + "]"
	}

	msg.Content = newContent
	return msg, true
}

// sendTranscriptionFeedback sends feedback to the user with the result of
// audio transcription if the option is enabled. It uses Manager.SendMessage
// which executes synchronously (rate limiting, splitting, retry) so that
// ordering with the subsequent placeholder is guaranteed.
func (al *AgentLoop) sendTranscriptionFeedback(
	ctx context.Context,
	channel, chatID, messageID string,
	validTexts []string,
) {
	if !al.cfg.Voice.EchoTranscription {
		return
	}
	if al.channelManager == nil {
		return
	}

	var nonEmpty []string
	for _, t := range validTexts {
		if t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}

	var feedbackMsg string
	if len(nonEmpty) > 0 {
		feedbackMsg = "Transcript: " + strings.Join(nonEmpty, "\n")
	} else {
		feedbackMsg = "No voice detected in the audio"
	}

	err := al.channelManager.SendMessage(ctx, bus.OutboundMessage{
		Channel:          channel,
		ChatID:           chatID,
		Content:          feedbackMsg,
		ReplyToMessageID: messageID,
	})
	if err != nil {
		logger.WarnCF("voice", "Failed to send transcription feedback", map[string]any{"error": err.Error()})
	}
}

// inferMediaType determines the media type ("image", "audio", "video", "file")
// from a filename and MIME content type.
func inferMediaType(filename, contentType string) string {
	ct := strings.ToLower(contentType)
	fn := strings.ToLower(filename)

	if strings.HasPrefix(ct, "image/") {
		return "image"
	}
	if strings.HasPrefix(ct, "audio/") || ct == "application/ogg" {
		return "audio"
	}
	if strings.HasPrefix(ct, "video/") {
		return "video"
	}

	// Fallback: infer from extension
	ext := filepath.Ext(fn)
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg":
		return "image"
	case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac", ".wma", ".opus":
		return "audio"
	case ".mp4", ".avi", ".mov", ".webm", ".mkv":
		return "video"
	}

	return "file"
}

// State returns the loop's persistent state manager (last channel and chat).
// Services that need to read "where did the user last talk to us" must share
// this instance rather than build their own: a Manager reads the file only when
// it is constructed, so a private copy goes stale. It is safe for concurrent
// use. It is nil when the registry has no default agent.
func (al *AgentLoop) State() *state.Manager {
	return al.state
}

// RecordLastChannel records the last active channel for this workspace.
// This uses the atomic state save mechanism to prevent data loss on crash.
func (al *AgentLoop) RecordLastChannel(channel string) error {
	if al.state == nil {
		return nil
	}
	return al.state.SetLastChannel(channel)
}

// RecordLastChatID records the last active chat ID for this workspace.
// This uses the atomic state save mechanism to prevent data loss on crash.
func (al *AgentLoop) RecordLastChatID(chatID string) error {
	if al.state == nil {
		return nil
	}
	return al.state.SetLastChatID(chatID)
}

// SetDebugTap attaches (or detaches when nil) the dev-MCP debug tap store.
// Thread-safe: the field is written under no lock since it's only set during
// gateway startup/reload (single-goroutine) before the loop runs.
func (al *AgentLoop) SetDebugTap(store *debugtap.Store) {
	al.debugTap = store
}

func (al *AgentLoop) ProcessDirect(
	ctx context.Context,
	content, sessionKey string,
) (string, error) {
	return al.ProcessDirectWithChannel(ctx, content, sessionKey, "cli", "direct", false)
}

func (al *AgentLoop) ProcessDirectWithChannel(
	ctx context.Context,
	content, sessionKey, channel, chatID string,
	noHistory bool,
) (string, error) {
	if err := al.ensureMCPInitialized(ctx); err != nil {
		return "", err
	}

	msg := bus.InboundMessage{
		Channel:    channel,
		SenderID:   "cron",
		ChatID:     chatID,
		Content:    content,
		SessionKey: sessionKey,
		NoHistory:  noHistory,
	}

	var box turnBox[string]
	spec := al.directSpec(msg, tools.ToolOrigin(ctx) == tools.OriginCron)
	if err, scheduled := al.submitTurn(ctx, spec, func(jctx context.Context) error {
		resp, err := al.processMessage(jctx, msg)
		box.put(resp, err)
		return err
	}); scheduled {
		return box.outcome(err)
	}
	return al.processMessage(ctx, msg)
}

// ProcessHeartbeat processes a heartbeat request without session history.
// Each heartbeat is independent and doesn't accumulate context.
func (al *AgentLoop) ProcessHeartbeat(
	ctx context.Context,
	content, channel, chatID string,
) (string, error) {
	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		return "", fmt.Errorf("no default agent for heartbeat")
	}
	// A heartbeat is the assistant waking itself up: tag it before the turn
	// starts. WithToolOrigin is set-once, so the channel-based tag runAgentLoop
	// applies afterwards (the heartbeat borrows the user's last active channel,
	// which would otherwise make it "remote") changes nothing.
	ctx = tools.WithToolOrigin(ctx, tools.OriginHeartbeat)
	run := func(ctx context.Context) (string, error) {
		return al.runAgentLoop(ctx, agent, processOptions{
			SessionKey:           "heartbeat",
			Channel:              channel,
			ChatID:               chatID,
			UserMessage:          content,
			DefaultResponse:      defaultResponse,
			EnableSummary:        false,
			SendResponse:         false,
			SuppressToolFeedback: true,
			NoHistory:            true, // Don't load session history for heartbeat
		})
	}
	// With cognition on the tick is background model spend: a job at legacy
	// priority, counted against the budget. Over budget the tick is skipped.
	var box turnBox[string]
	if err, scheduled := al.submitTurn(ctx, turnSpec{
		Kind: proactive.TurnHeartbeatLegacy, Priority: cognition.PriLegacy, Session: "heartbeat",
		Budgeted: true, Deadline: legacyTurnDeadline,
	}, func(jctx context.Context) error {
		resp, err := run(jctx)
		box.put(resp, err)
		return err
	}); scheduled {
		return box.outcome(err)
	}
	return run(ctx)
}

func (al *AgentLoop) processMessage(ctx context.Context, msg bus.InboundMessage) (string, error) {
	// Add message preview to log (show full content for error messages)
	var logContent string
	if strings.Contains(msg.Content, "Error:") || strings.Contains(msg.Content, "error") {
		logContent = msg.Content // Full content for errors
	} else {
		logContent = utils.Truncate(msg.Content, 80)
	}
	logger.InfoCF(
		"agent",
		fmt.Sprintf("Processing message from %s:%s: %s", msg.Channel, msg.SenderID, logContent),
		map[string]any{
			"channel":     msg.Channel,
			"chat_id":     msg.ChatID,
			"sender_id":   msg.SenderID,
			"session_key": msg.SessionKey,
		},
	)

	var hadAudio bool
	msg, hadAudio = al.transcribeAudioInMessage(ctx, msg)

	// For audio messages the placeholder was deferred by the channel.
	// Now that transcription (and optional feedback) is done, send it.
	if hadAudio && al.channelManager != nil {
		al.channelManager.SendPlaceholder(ctx, msg.Channel, msg.ChatID)
	}

	// Route system messages to processSystemMessage
	if msg.Channel == "system" {
		return al.processSystemMessage(ctx, msg)
	}

	route, agent, routeErr := al.resolveMessageRoute(msg)
	if routeErr != nil {
		return "", routeErr
	}

	// Resolve session key from route, while preserving explicit agent-scoped keys.
	scopeKey := resolveScopeKey(route, msg.SessionKey)
	sessionKey := scopeKey

	logger.InfoCF("agent", "Routed message",
		map[string]any{
			"agent_id":      agent.ID,
			"scope_key":     scopeKey,
			"session_key":   sessionKey,
			"matched_by":    route.MatchedBy,
			"route_agent":   route.AgentID,
			"route_channel": route.Channel,
		})

	opts := processOptions{
		SessionKey:              sessionKey,
		Channel:                 msg.Channel,
		ChatID:                  msg.ChatID,
		MessageID:               msg.MessageID,
		ReplyToMessageID:        inboundMetadata(msg, metadataKeyReplyToMessage),
		SenderID:                msg.SenderID,
		SenderDisplayName:       msg.Sender.DisplayName,
		WebAuthenticated:        msg.Channel == config.WebChannel && msg.Sender.WebAuthenticated,
		UserMessage:             msg.Content,
		Media:                   msg.Media,
		DefaultResponse:         defaultResponse,
		EnableSummary:           !msg.NoHistory,
		SendResponse:            false,
		AllowInterimPicoPublish: true,
		NoHistory:               msg.NoHistory,
	}

	// A scheduled run that code reports on sends nothing of its own.
	if scope, ok := tools.AutomationScopeFrom(ctx); ok && scope.Quiet {
		opts.NoOutbound = true
	}

	// context-dependent commands check their own Runtime fields and report
	// "unavailable" when the required capability is nil.
	if response, handled := al.handleCommand(ctx, msg, agent, &opts); handled {
		return response, nil
	}

	return al.runAgentLoop(ctx, agent, opts)
}

func (al *AgentLoop) resolveMessageRoute(msg bus.InboundMessage) (routing.ResolvedRoute, *AgentInstance, error) {
	registry := al.GetRegistry()
	route := registry.ResolveRoute(routing.RouteInput{
		Channel:    msg.Channel,
		AccountID:  inboundMetadata(msg, metadataKeyAccountID),
		Peer:       extractPeer(msg),
		ParentPeer: extractParentPeer(msg),
		GuildID:    inboundMetadata(msg, metadataKeyGuildID),
		TeamID:     inboundMetadata(msg, metadataKeyTeamID),
	})

	agent, ok := registry.GetAgent(route.AgentID)
	if !ok {
		agent = registry.GetDefaultAgent()
	}
	if agent == nil {
		return routing.ResolvedRoute{}, nil, fmt.Errorf("no agent available for route (agent_id=%s)", route.AgentID)
	}

	return route, agent, nil
}

func resolveScopeKey(route routing.ResolvedRoute, msgSessionKey string) string {
	if msgSessionKey != "" && strings.HasPrefix(msgSessionKey, sessionKeyAgentPrefix) {
		return msgSessionKey
	}
	return route.SessionKey
}

// deliverAsyncToolResult turns the result of a tool that finished in the
// background (spawn, webull_reconnect) into one message for the person. It is the
// only path by which such a result is delivered.
//
//   - a task that could not run is reported straight to the origin chat;
//   - a result with nothing for the model is the tool's own notice, or nothing
//     (it is logged);
//   - otherwise the result re-enters the loop as an inbound system message,
//     which processSystemMessage turns into a follow-up turn. Its answer is the
//     message; the tool's notice is kept for when it cannot answer.
//
// A result whose origin is internal (cli, ...) has nowhere to go: it is logged
// at WARN rather than dropped without a trace.
//
// turnCtx is the context of the turn that started the task. Its root turn says which
// conversation the follow-up belongs to, and its origin and automation scope are
// handed on: a result whose task was started by an autonomous turn must come back as
// an autonomous turn, or the bus would launder the origin and the follow-up would
// run as a remote one with every tool.
func (al *AgentLoop) deliverAsyncToolResult(
	turnCtx context.Context,
	tc providers.ToolCall,
	result *tools.ToolResult,
) {
	label := asyncTaskLabel(tc)
	start := startFromContext(turnCtx)
	if start == nil {
		logger.WarnCF("agent", "Background task finished outside any turn; result dropped",
			map[string]any{"task": label, "tool": tc.Name})
		return
	}

	// A turn that delivers nothing also does not announce what a background
	// task it started produced: not to the user, and not as a follow-up turn.
	if start.noOutbound {
		logger.WarnCF("agent", "Background task finished in a turn that delivers nothing; result dropped",
			map[string]any{"task": label, "tool": tc.Name, "channel": start.channel})
		return
	}

	internal := start.channel == "" || constants.IsInternalChannel(start.channel)
	notice := ""
	if !result.Silent {
		notice = result.ForUser
	}
	tell := func(text string) {
		outCtx, outCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer outCancel()
		_ = al.bus.PublishOutbound(outCtx, bus.OutboundMessage{
			Channel: start.channel,
			ChatID:  start.chatID,
			Content: text,
		})
	}

	// A failure: the task could not run, or ended in error (an explicit cancel
	// included - the user is told the task did not finish).
	if result.Err != nil {
		friendly := providers.FriendlyError(result.Err)
		if internal {
			logger.WarnCF("agent", "Background task failed; origin is internal, nothing sent to a user",
				map[string]any{
					"task": label, "tool": tc.Name, "channel": start.channel,
					"outcome": "failed", "error": friendly,
				})
			return
		}
		if notice == "" {
			notice = fmt.Sprintf("⚠️ Background task '%s' failed: %s", label, friendly)
		}
		tell(notice)
		return
	}

	// Determine content for the agent loop (ForLLM or error).
	content := result.ContentForLLM()
	if content == "" && (internal || notice == "") {
		logger.WarnCF("subturn", "subturn completed with no output",
			map[string]any{"task": label, "tool": tc.Name, "channel": start.channel})
		return
	}
	if internal {
		logger.WarnCF("agent", "Background task finished; origin is internal, nothing sent to a user",
			map[string]any{
				"task": label, "tool": tc.Name, "channel": start.channel,
				"outcome": "completed", "content_len": len(content),
			})
		return
	}
	if content == "" {
		tell(notice)
		return
	}

	logger.InfoCF("agent", "Async tool completed, publishing result",
		map[string]any{
			"tool":        tc.Name,
			"content_len": len(content),
			"channel":     start.channel,
		})

	end := &asyncEnd{
		start: start, autonomous: tools.IsAutonomousOrigin(tools.ToolOrigin(turnCtx)),
		task: label, notice: notice, failed: result.IsError,
	}
	pubCtx, pubCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer pubCancel()
	err := al.bus.PublishInbound(pubCtx, bus.InboundMessage{
		Channel:  "system",
		SenderID: fmt.Sprintf("async:%s", tc.Name),
		ChatID:   fmt.Sprintf("%s:%s", start.channel, start.chatID),
		Content:  content,
		Metadata: autonomousTurnMetadata(turnCtx),
		FollowUp: end,
	})
	if err != nil {
		logger.ErrorCF("agent", "Could not start the follow-up of a background task",
			map[string]any{"task": label, "tool": tc.Name, "error": err.Error()})
		if text := end.failureText("The assistant is busy."); text != "" {
			tell(text)
		}
	}
}

// Metadata keys that carry an autonomous turn's tag across the bus. They are
// read only from a message on the "system" channel (see
// autonomousTagFromSystemMessage), which no channel adapter can publish on.
const (
	metadataKeyTurnOrigin     = "khunquant_turn_origin"
	metadataKeyAutomationJob  = "khunquant_automation_job"
	metadataKeyAutomationPlan = "khunquant_automation_dca_plan"
)

// autonomousTurnMetadata returns the metadata that lets the follow-up of an
// async task keep the autonomous origin (and job scope) of the turn that
// started it, or nil when that turn was started by a person.
func autonomousTurnMetadata(turnCtx context.Context) map[string]string {
	origin := tools.ToolOrigin(turnCtx)
	if !tools.IsAutonomousOrigin(origin) {
		return nil
	}
	md := map[string]string{metadataKeyTurnOrigin: origin}
	if scope, ok := tools.AutomationScopeFrom(turnCtx); ok {
		md[metadataKeyAutomationJob] = scope.JobName
		if scope.DCAPlanID != 0 {
			md[metadataKeyAutomationPlan] = strconv.FormatInt(scope.DCAPlanID, 10)
		}
	}
	return md
}

// autonomousTagFromSystemMessage re-applies the origin and job scope a system
// message carries to ctx, before runAgentLoop's channel-based tagging runs. Only
// an autonomous origin is honoured: the field exists to keep a turn restricted,
// never to grant anything, so a missing, empty or unrecognised value changes
// nothing. It is a no-op for any channel but "system".
func autonomousTagFromSystemMessage(ctx context.Context, msg bus.InboundMessage) context.Context {
	if msg.Channel != "system" {
		return ctx
	}
	origin := inboundMetadata(msg, metadataKeyTurnOrigin)
	if !tools.IsAutonomousOrigin(origin) {
		return ctx
	}
	ctx = tools.WithToolOrigin(ctx, origin)
	if job := inboundMetadata(msg, metadataKeyAutomationJob); job != "" {
		scope := tools.AutomationScope{JobName: job}
		if plan, err := strconv.ParseInt(inboundMetadata(msg, metadataKeyAutomationPlan), 10, 64); err == nil {
			scope.DCAPlanID = plan
		}
		ctx = tools.WithAutomationScope(ctx, scope)
	}
	return ctx
}

// asyncTaskLabel names a background task for the user: the label the model
// gave it, else the start of its task, else the tool's name.
func asyncTaskLabel(tc providers.ToolCall) string {
	for _, key := range []string{"label", "task"} {
		if v, _ := tc.Arguments[key].(string); strings.TrimSpace(v) != "" {
			return utils.Truncate(strings.TrimSpace(v), 60)
		}
	}
	return tc.Name
}

func (al *AgentLoop) processSystemMessage(
	ctx context.Context,
	msg bus.InboundMessage,
) (string, error) {
	if msg.Channel != "system" {
		return "", fmt.Errorf(
			"processSystemMessage called with non-system message channel: %s",
			msg.Channel,
		)
	}

	logger.InfoCF("agent", "Processing system message",
		map[string]any{
			"sender_id": msg.SenderID,
			"chat_id":   msg.ChatID,
		})

	originChannel, originChatID := replyTarget(msg)

	// Extract subagent result from message content
	// Format: "Task 'label' completed.\n\nResult:\n<actual content>"
	content := msg.Content
	if idx := strings.Index(content, "Result:\n"); idx >= 0 {
		content = content[idx+8:] // Extract just the result part
	}

	// Skip internal channels - only log, don't send to user
	if constants.IsInternalChannel(originChannel) {
		logger.InfoCF("agent", "Subagent completed (internal channel)",
			map[string]any{
				"sender_id":   msg.SenderID,
				"content_len": len(content),
				"channel":     originChannel,
			})
		return "", nil
	}

	// A result that came from a task an autonomous turn started keeps that
	// turn's origin; this must precede runAgentLoop, whose tag is set-once.
	ctx = followUpContext(autonomousTagFromSystemMessage(ctx, msg))

	agent := al.GetRegistry().GetDefaultAgent()
	if agent == nil {
		return "", fmt.Errorf("no default agent for system message")
	}

	// SendResponse stays false: handleInbound sends the answer, once, as it does for a
	// person's message.
	opts := processOptions{
		SessionKey:      routing.BuildAgentMainSessionKey(agent.ID),
		Channel:         originChannel,
		ChatID:          originChatID,
		UserMessage:     fmt.Sprintf(systemMessagePrefix+"%s] %s", msg.SenderID, msg.Content),
		DefaultResponse: "Background task completed.",
	}

	if end := asyncEndOf(msg); end != nil {
		start := end.start
		// The agent of the turn before it and no other: the default agent may hold tools
		// that one does not.
		var ok bool
		if agent, ok = al.GetRegistry().GetAgent(start.agentID); !ok {
			return "", fmt.Errorf("agent %q, which started the background task, no longer exists", start.agentID)
		}
		opts.FollowUpOf = start
		opts.SessionKey = start.sessionKey
		opts.NoHistory = start.noHistory
		if end.notice != "" {
			opts.DefaultResponse = end.notice
		}
		// The sender says whose accounts may be read, so it matters only with an owner
		// configured. Without one it would let this turn act in the person's name: confirm
		// an order preview that waits for their next message, for one.
		if _, ok := al.GetConfig().Proactive.OwnerRoute(); ok {
			opts.SenderID, opts.WebAuthenticated = start.senderID, start.webAuth
		}
		kept, orders := end.followUpPrompt(msg.SenderID, msg.Content, tools.FollowUpNote(rootTurnTags(ctx, opts)))
		opts.SessionMessage, opts.UserMessage = kept, kept+"\n\n"+orders
	}

	return al.runAgentLoop(ctx, agent, opts)
}

// rootTurnTags tags ctx with who started the turn, for the tool policy. Origin and sender
// are set-once, so a tag the caller made stands.
func rootTurnTags(ctx context.Context, opts processOptions) context.Context {
	ctx = tools.WithToolOrigin(ctx, tools.OriginForChannel(opts.Channel))
	ctx = tools.WithToolSender(ctx, opts.SenderID)
	if opts.WebAuthenticated {
		ctx = tools.WithWebAuth(ctx)
	}
	return tools.WithToolContext(ctx, opts.Channel, opts.ChatID)
}

// runAgentLoop is the core message processing logic.
func (al *AgentLoop) runAgentLoop(
	ctx context.Context,
	agent *AgentInstance,
	opts processOptions,
) (string, error) {
	ctx, reportDone := reportUsage(ctx, opts.UsageSink)
	defer reportDone()

	// A turn with tools of its own runs on a per-turn copy of the agent whose
	// registry is a clone with those tools added. The shared registry never
	// sees them, and every agent.Tools use below - definitions, execution, the
	// TTL tick, the context estimate - reaches the clone without a parameter
	// having to be threaded through.
	if len(opts.ExtraTools) > 0 || opts.ToolFilter != nil {
		turnAgent := *agent
		turnAgent.Tools = agent.Tools.CloneFiltered(opts.ToolFilter)
		for _, tool := range opts.ExtraTools {
			turnAgent.Tools.Register(tool)
		}
		agent = &turnAgent
	}

	// Check if we're already inside a SubTurn (context already has a turnState).
	// If so, reuse it instead of creating a new root turnState.
	// This prevents turnState hierarchy corruption when SubTurns recursively call runAgentLoop.
	existingTS := turnStateFromContext(ctx)
	var rootTS *turnState
	var isRootTurn bool

	if existingTS != nil {
		// We're inside a SubTurn — reuse the existing turnState
		rootTS = existingTS
		isRootTurn = false
	} else {
		// This is a top-level turn — initialize a new root TurnState
		isRootTurn = true

		// 1. Identity. A caller that needs to ask about this turn after it has
		// returned (Run, the cron tool) put the ID in ctx and owns the per-turn
		// state kept under it; otherwise the turn is ours to name and to clear.
		turnID := tools.TurnID(ctx)
		ownsTurnID := turnID == ""
		if ownsTurnID {
			turnID = tools.NewTurnID()
			ctx = tools.WithTurnID(ctx, turnID)
		}

		// 2. Cancellation. Every root turn gets a context of its own, so that
		// it can be stopped (CancelTurnsForSession, CancelAllTurns, HardAbort)
		// without cancelling whatever its caller's context also governs.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)

		rootTS = &turnState{
			cancelFunc:     cancel,
			turnID:         turnID,
			sessionKey:     opts.SessionKey,
			depth:          0,
			session:        agent.Sessions,
			pendingResults: make(chan *tools.ToolResult, 16),
			concurrencySem: make(chan struct{}, maxConcurrentSubTurns), // maxConcurrentSubTurns
			start:          startOfTurn(agent.ID, opts),
		}
		ctx = withTurnState(ctx, rootTS)
		ctx = WithAgentLoop(ctx, al) // Inject AgentLoop for tool access
		// Tag the turn's origin so tool policy can tell a person typing a command
		// from a message arriving over a chat channel. WithToolOrigin is set-once,
		// so a cron job - which tags at its own call site, before the loop is
		// entered - keeps its "cron" tag here rather than being relabelled.
		ctx = tools.WithToolOrigin(ctx, tools.OriginForChannel(opts.Channel))
		// An autonomous turn carries a taint, whatever started it: the ledger of "has
		// this turn read outside text" lives there (tools.checkEgress). RunProactiveTurn
		// attached one already; the legacy heartbeat and cron turns come in without.
		ctx = withAutonomousTaint(ctx)
		// The sender is what an operator approval is bound to: only the person
		// who made a request can approve it.
		ctx = tools.WithToolSender(ctx, opts.SenderID)
		if opts.WebAuthenticated {
			ctx = tools.WithWebAuth(ctx)
		}

		rootTS.ctx = ctx

		// 3. Registration, before waiting for the lock: a turn that is still
		// queued behind another must be as cancellable as one that is running.
		al.activeTurnStates.register(rootTS)

		// 4. One root turn per session at a time, for the whole turn.
		//
		// Until inbound messages are dispatched concurrently, Run handles them
		// one after another on a single goroutine. So while Run waits here for a
		// session that a heartbeat or cron turn holds, every user queued behind
		// that message waits too - including users of other sessions. The wait
		// ends when the holder finishes or this turn is cancelled.
		//
		// A context that already holds this session's lock passes straight
		// through (see sessionLocks.lock), so a turn started from inside
		// WithSessionLockContext does not deadlock on its own caller.
		lockedCtx, unlock, lockErr := al.sessionLocks.lock(ctx, opts.SessionKey)
		if lockErr != nil {
			al.activeTurnStates.unregister(rootTS)
			rootTS.Finish(false)
			cancel()
			if ownsTurnID {
				al.clearTurnMessageState(turnID)
			}
			return "", fmt.Errorf("turn cancelled while waiting for session %q: %w", opts.SessionKey, lockErr)
		}
		ctx = lockedCtx

		// 5. Whatever way the turn ends.
		defer func() {
			// Finish is idempotent; this covers the returns that never reach
			// the Finish below (an LLM error, a cancellation), so that anything
			// waiting on Finished() is released and children learn the parent
			// is gone.
			rootTS.Finish(false)
			// A hard abort rolled the session back while this turn could still
			// write to it. exit does it again now that the turn has stopped,
			// still under the session lock, so that nothing it added survives -
			// and marks the turn as done with its session, so that an abort
			// arriving later cannot roll back into the next turn's messages.
			rootTS.exit()
			al.activeTurnStates.unregister(rootTS)
			unlock()
			// Releases the context. This is not a hard abort: it does not walk
			// the turn tree, so async sub-turns - whose contexts are their own -
			// keep running, as a graceful finish intends.
			cancel()
			if ownsTurnID {
				al.clearTurnMessageState(turnID)
			}
		}()
	}

	// 0. Record last channel for heartbeat notifications (skip internal channels and cli)
	if opts.Channel != "" && opts.ChatID != "" && !opts.NoOutbound {
		if !constants.IsInternalChannel(opts.Channel) {
			channelKey := fmt.Sprintf("%s:%s", opts.Channel, opts.ChatID)
			if err := al.RecordLastChannel(channelKey); err != nil {
				logger.WarnCF(
					"agent",
					"Failed to record last channel",
					map[string]any{"error": err.Error()},
				)
			}
		}
	}

	// 1. Build messages (skip history for heartbeat)
	var history []providers.Message
	var summary string
	if !opts.NoHistory {
		history = agent.Sessions.GetHistory(opts.SessionKey)
		summary = agent.Sessions.GetSummary(opts.SessionKey)
	}
	if isRootTurn {
		// Snapshot for rollback on hard abort: the length of this turn's own
		// session, taken under the session lock - nothing else writes to the
		// session until the turn unlocks. The history just loaded is reused
		// when there is one; loading a session parses its whole file.
		if opts.NoHistory {
			rootTS.snapshotHistory()
		} else {
			rootTS.setHistorySnapshot(len(history))
		}
	}
	messages := agent.ContextBuilder.BuildMessagesWithOptions(
		history,
		summary,
		opts.UserMessage,
		opts.Media,
		opts.Channel,
		opts.ChatID,
		opts.promptBuildOptions(),
	)

	// Resolve media:// refs: images→base64 data URLs, non-images→local paths in content
	cfg := al.GetConfig()
	maxMediaSize := cfg.Agents.Defaults.GetMaxMediaSize()
	messages = resolveMediaRefs(messages, al.mediaStore, maxMediaSize)

	// 1.5. Proactive context budget check: compress before LLM call
	// rather than waiting for a 400 context-length error.
	if !opts.NoHistory {
		toolDefs := agent.Tools.ToProviderDefsFor(tools.WithToolContext(ctx, opts.Channel, opts.ChatID))
		before := measureContextBudget(agent.ContextWindow, messages, toolDefs, agent.MaxTokens)
		after := before
		dropped := 0
		if before.Over() {
			// What the history may cost: the window less everything else the
			// request carries (system prompt, tools, output reserve, the new
			// user turn, and the note a trim adds to the summary).
			oldHistoryTokens := 0
			for _, m := range history {
				oldHistoryTokens += estimateMessageTokens(m)
			}
			room := before.HistoryRoom() - (before.History - oldHistoryTokens) - summaryNoteMargin
			_ = al.contextManager.Compact(ctx, &CompactRequest{
				SessionKey:  opts.SessionKey,
				Reason:      ContextCompressReasonProactive,
				Budget:      agent.ContextWindow,
				FitHistory:  true,
				HistoryRoom: max(room, 0),
			})
			newHistory := agent.Sessions.GetHistory(opts.SessionKey)
			newSummary := agent.Sessions.GetSummary(opts.SessionKey)
			dropped = len(history) - len(newHistory)
			messages = agent.ContextBuilder.BuildMessagesWithOptions(
				newHistory, newSummary, opts.UserMessage,
				opts.Media, opts.Channel, opts.ChatID,
				opts.promptBuildOptions(),
			)
			messages = resolveMediaRefs(messages, al.mediaStore, maxMediaSize)
			after = measureContextBudget(agent.ContextWindow, messages, toolDefs, agent.MaxTokens)
		}
		logContextBudget(opts.SessionKey, before, after, dropped)
	}

	// 2. Save user message to session
	if !opts.SkipAddUserMessage && opts.UserMessage != "" {
		kept := opts.UserMessage
		if opts.SessionMessage != "" {
			kept = opts.SessionMessage
		}
		agent.Sessions.AddMessage(opts.SessionKey, "user", kept)
	}

	// 3. Run LLM iteration loop
	finalContent, iteration, responseHandled, err := al.runLLMIteration(ctx, agent, messages, opts)
	if err != nil {
		return "", err
	}

	if responseHandled {
		agent.Sessions.Save(opts.SessionKey)

		if opts.EnableSummary {
			_ = al.contextManager.Compact(ctx, &CompactRequest{
				SessionKey: opts.SessionKey,
				Reason:     ContextCompressReasonSummarize,
				Budget:     agent.ContextWindow,
			})
		}

		logger.InfoCF("agent", "Response already handled by tool output",
			map[string]any{
				"agent_id":    agent.ID,
				"session_key": opts.SessionKey,
				"iterations":  iteration,
			})
		return "", nil
	}

	// IMPORTANT: Before finishing the turn, do a final poll for any pending SubTurn results.
	// This ensures we don't lose results that arrived after the last iteration poll.
	if isRootTurn {
		// Drained from this turn's own state, not looked up by session key:
		// a session can have other turns registered, waiting for the lock.
		finalResults := rootTS.drainPendingResults()
		if len(finalResults) > 0 {
			// Inject late-arriving results into the final response
			for _, result := range finalResults {
				if result != nil && result.ForLLM != "" {
					finalContent += fmt.Sprintf("\n\n[SubTurn Result] %s", result.ForLLM)
				}
			}
		}
	}

	// Signal completion to rootTS so it knows it is finished, terminating any active sub-turns.
	// Only call Finish() if this is a root turn (not a SubTurn recursively calling runAgentLoop).
	if isRootTurn {
		rootTS.Finish(false)
	}

	// If last tool had ForUser content and we already sent it, we might not need to send final response
	// This is controlled by the tool's Silent flag and ForUser content

	// 4. Handle empty response
	if finalContent == "" {
		if limit := opts.iterationLimit(agent); iteration >= limit && limit > 0 {
			finalContent = toolLimitResponse
		} else {
			finalContent = opts.DefaultResponse
		}
	}

	// 5. Save final assistant message to session
	agent.Sessions.AddMessage(opts.SessionKey, "assistant", finalContent)
	agent.Sessions.Save(opts.SessionKey)

	// 6. Optional: summarization
	if opts.EnableSummary {
		_ = al.contextManager.Compact(ctx, &CompactRequest{
			SessionKey: opts.SessionKey,
			Reason:     ContextCompressReasonSummarize,
			Budget:     agent.ContextWindow,
		})
	}

	// 7. Optional: send response via bus
	if opts.SendResponse {
		al.bus.PublishOutbound(ctx, bus.OutboundMessage{
			Channel:      opts.Channel,
			ChatID:       opts.ChatID,
			Content:      finalContent,
			ContextUsage: computeContextUsageFor(ctx, agent, opts.SessionKey, opts.promptBuildOptions()),
		})
	}

	// 8. Log response
	responsePreview := utils.Truncate(finalContent, 120)
	logger.InfoCF("agent", fmt.Sprintf("Response: %s", responsePreview),
		map[string]any{
			"agent_id":     agent.ID,
			"session_key":  opts.SessionKey,
			"iterations":   iteration,
			"final_length": len(finalContent),
		})

	return finalContent, nil
}

func (al *AgentLoop) targetReasoningChannelID(channelName string) (chatID string) {
	if al.channelManager == nil {
		return ""
	}
	if ch, ok := al.channelManager.GetChannel(channelName); ok {
		return ch.ReasoningChannelID()
	}
	return ""
}

func (al *AgentLoop) handleReasoning(
	ctx context.Context,
	reasoningContent, channelName, channelID string,
) {
	if reasoningContent == "" || channelName == "" || channelID == "" {
		return
	}

	// Check context cancellation before attempting to publish,
	// since PublishOutbound's select may race between send and ctx.Done().
	if ctx.Err() != nil {
		return
	}

	// Use a short timeout so the goroutine does not block indefinitely when
	// the outbound bus is full.  Reasoning output is best-effort; dropping it
	// is acceptable to avoid goroutine accumulation.
	pubCtx, pubCancel := context.WithTimeout(ctx, 5*time.Second)
	defer pubCancel()

	if err := al.bus.PublishOutbound(pubCtx, bus.OutboundMessage{
		Channel: channelName,
		ChatID:  channelID,
		Content: reasoningContent,
	}); err != nil {
		// Treat context.DeadlineExceeded / context.Canceled as expected
		// (bus full under load, or parent canceled).  Check the error
		// itself rather than ctx.Err(), because pubCtx may time out
		// (5 s) while the parent ctx is still active.
		// Also treat ErrBusClosed as expected — it occurs during normal
		// shutdown when the bus is closed before all goroutines finish.
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.Is(err, bus.ErrBusClosed) {
			logger.DebugCF("agent", "Reasoning publish skipped (timeout/cancel)", map[string]any{
				"channel": channelName,
				"error":   err.Error(),
			})
		} else {
			logger.WarnCF("agent", "Failed to publish reasoning (best-effort)", map[string]any{
				"channel": channelName,
				"error":   err.Error(),
			})
		}
	}
}

const handledToolResponseSummary = "Requested output delivered via tool attachment."

func (al *AgentLoop) buildOutboundMediaMessage(
	channel string,
	chatID string,
	refs []string,
) bus.OutboundMediaMessage {
	parts := make([]bus.MediaPart, 0, len(refs))
	for _, ref := range refs {
		part := bus.MediaPart{Ref: ref}
		if al.mediaStore != nil {
			if _, meta, err := al.mediaStore.ResolveWithMeta(ref); err == nil {
				part.Filename = meta.Filename
				part.ContentType = meta.ContentType
				part.Type = inferMediaType(meta.Filename, meta.ContentType)
			}
		}
		parts = append(parts, part)
	}
	return bus.OutboundMediaMessage{
		Channel: channel,
		ChatID:  chatID,
		Parts:   parts,
	}
}

func (al *AgentLoop) buildArtifactTags(refs []string) []string {
	if al.mediaStore == nil || len(refs) == 0 {
		return nil
	}

	tags := make([]string, 0, len(refs))
	for _, ref := range refs {
		localPath, meta, err := al.mediaStore.ResolveWithMeta(ref)
		if err != nil {
			continue
		}
		mime := detectMIME(localPath, meta)
		tags = append(tags, buildPathTag(mime, localPath))
	}
	return tags
}

// sitOut waits before a new try of a model call. A patient turn's wait can be minutes,
// so its scheduler worker is lent to the queue meanwhile: the owner's chat goes on.
func (al *AgentLoop) sitOut(ctx context.Context, d time.Duration) error {
	if !providers.Patient(ctx) {
		return al.waitToRetry(ctx, d)
	}
	if err := cognition.Lend(ctx, func() error { return al.waitToRetry(ctx, d) }); err != nil {
		return err
	}
	return ctx.Err() // it may have ended while the borrowed worker finished its job
}

// runLLMIteration executes the LLM call loop with tool handling.
// Returns (finalContent, iteration, responseHandled, error).
func (al *AgentLoop) runLLMIteration(
	ctx context.Context,
	agent *AgentInstance,
	messages []providers.Message,
	opts processOptions,
) (string, int, bool, error) {
	iteration := 0
	var finalContent string
	var pendingMessages []providers.Message
	var ephemeralMessages []providers.Message // injected into LLM context only, not saved to session
	markupRetried := false                    // one corrective retry per turn for a reply that is chat-template markup

	// Determine effective model tier for this conversation turn.
	// selectCandidates evaluates routing once and the decision is sticky for
	// all tool-follow-up iterations within the same turn so that a multi-step
	// tool chain doesn't switch models mid-way through.
	activeCandidates, activeModel, usedLight := al.selectTurnCandidates(agent, opts, messages)
	activeProvider := agent.Provider
	if usedLight && agent.LightProvider != nil {
		activeProvider = agent.LightProvider
	}

	iterationLimit := opts.iterationLimit(agent)
	for iteration < iterationLimit {
		iteration++

		// Check if parent turn has ended (graceful finish).
		// This is only relevant for SubTurns (turnState with parentTurnState != nil).
		// If parent ended and this SubTurn is not Critical, exit gracefully.
		if ts := turnStateFromContext(ctx); ts != nil && ts.IsParentEnded() {
			if !ts.critical {
				logger.InfoCF("agent", "Parent turn ended, non-critical SubTurn exiting gracefully", map[string]any{
					"agent_id":  agent.ID,
					"iteration": iteration,
					"turn_id":   ts.turnID,
				})
				break
			}
			logger.InfoCF("agent", "Parent turn ended, critical SubTurn continues running", map[string]any{
				"agent_id":  agent.ID,
				"iteration": iteration,
				"turn_id":   ts.turnID,
			})
		}

		// A job that named a kind to give way to (the heartbeat sweep, to a compose
		// turn) stands down here: the previous call has returned and its tool results
		// are in the transcript, and the next call has not been sent, so nothing is
		// cut mid-response and no tool call is left without its result. The scheduler
		// never interrupts a running job; this is the only point it is asked to.
		if iteration > 1 && cognition.ShouldYield(ctx) {
			logger.InfoCF("agent", "Turn yields the model to a waiting job", map[string]any{
				"agent_id": agent.ID, "iteration": iteration, "session_key": opts.SessionKey,
			})
			return "", iteration - 1, false, cognition.ErrYielded
		}

		// Inject ephemeral steering messages (nudge) into context only — not saved to session.
		if len(ephemeralMessages) > 0 {
			for _, pm := range ephemeralMessages {
				messages = append(messages, pm)
			}
			ephemeralMessages = nil
		}

		// Inject pending steering messages into the conversation context
		// before the next LLM call.
		if len(pendingMessages) > 0 {
			for _, pm := range pendingMessages {
				messages = append(messages, pm)
				agent.Sessions.AddMessage(opts.SessionKey, pm.Role, pm.Content)
				logger.InfoCF("agent", "Injected steering message into context",
					map[string]any{
						"agent_id":    agent.ID,
						"iteration":   iteration,
						"content_len": len(pm.Content),
					})
			}
			pendingMessages = nil
		}

		logger.DebugCF("agent", "LLM iteration",
			map[string]any{
				"agent_id":  agent.ID,
				"iteration": iteration,
				"max":       iterationLimit,
			})

		// Build tool definitions
		// Definitions are filtered by the same predicate that gates execution, so
		// an autonomous turn is never shown a tool it would be refused.
		// The channel is part of "is this the owner in a conversation", which
		// propose_order's definition depends on; ExecuteWithContext adds it the same way.
		providerToolDefs := agent.Tools.ToProviderDefsFor(tools.WithToolContext(ctx, opts.Channel, opts.ChatID))

		// Log LLM request details
		logger.DebugCF("agent", "LLM request",
			map[string]any{
				"agent_id":          agent.ID,
				"iteration":         iteration,
				"model":             activeModel,
				"messages_count":    len(messages),
				"tools_count":       len(providerToolDefs),
				"max_tokens":        agent.MaxTokens,
				"temperature":       agent.Temperature,
				"system_prompt_len": len(messages[0].Content),
			})

		// Log full messages (detailed)
		logger.DebugCF("agent", "Full LLM request",
			map[string]any{
				"iteration":     iteration,
				"messages_json": formatMessagesForLog(messages),
				"tools_json":    formatToolsForLog(providerToolDefs),
			})

		// Call LLM with fallback chain if multiple candidates are configured.
		var response *providers.LLMResponse
		var err error

		llmOpts := map[string]any{
			"max_tokens":       agent.MaxTokens,
			"temperature":      agent.Temperature,
			"prompt_cache_key": agent.ID,
		}
		// parseThinkingLevel guarantees ThinkingOff for empty/unknown values,
		// so checking != ThinkingOff is sufficient.
		if agent.ThinkingLevel != ThinkingOff {
			if tc, ok := agent.Provider.(providers.ThinkingCapable); ok && tc.SupportsThinking() {
				llmOpts["thinking_level"] = string(agent.ThinkingLevel)
			} else {
				logger.WarnCF("agent", "thinking_level is set but current provider does not support it, ignoring",
					map[string]any{"agent_id": agent.ID, "thinking_level": string(agent.ThinkingLevel)})
			}
		}

		tools.SetNativeSearch(tools.WithToolContext(ctx, opts.Channel, opts.ChatID), agent.Tools, llmOpts)

		// The model that answered: the candidate the fallback chain settled on,
		// else the active one.
		calledModel := activeModel

		callLLM := func() (*providers.LLMResponse, error) {
			al.activeRequests.Add(1)
			defer al.activeRequests.Done()

			start := time.Now()

			if len(activeCandidates) > 1 && al.fallback != nil {
				fbResult, fbErr := al.fallback.Execute(
					ctx,
					activeCandidates,
					func(ctx context.Context, provider, model string) (*providers.LLMResponse, error) {
						candidateProvider := activeProvider
						if cp, ok := agent.CandidateProviders[providers.ModelKey(provider, model)]; ok {
							candidateProvider = cp
						}
						return candidateProvider.Chat(ctx, messages, providerToolDefs, model, llmOpts)
					},
				)
				if fbErr != nil {
					if al.debugTap != nil {
						errStr := fbErr.Error()
						al.debugTap.Record(debugtap.Entry{
							Timestamp:  start,
							AgentID:    agent.ID,
							SessionKey: opts.SessionKey,
							Provider:   "", // fallback doesn't track provider name in the error case
							Model:      activeModel,
							Messages:   messages,
							Tools:      providerToolDefs,
							Response:   nil,
							Err:        errStr,
							DurationMS: time.Since(start).Milliseconds(),
						})
					}
					return nil, fbErr
				}
				if fbResult.Model != "" {
					calledModel = fbResult.Model
				}
				if fbResult.Provider != "" && len(fbResult.Attempts) > 0 {
					logger.InfoCF(
						"agent",
						fmt.Sprintf("Fallback: succeeded with %s/%s after %d attempts",
							fbResult.Provider, fbResult.Model, len(fbResult.Attempts)+1),
						map[string]any{"agent_id": agent.ID, "iteration": iteration},
					)
				}
				if al.debugTap != nil {
					al.debugTap.Record(debugtap.Entry{
						Timestamp:  start,
						AgentID:    agent.ID,
						SessionKey: opts.SessionKey,
						Provider:   fbResult.Provider,
						Model:      fbResult.Model,
						Messages:   messages,
						Tools:      providerToolDefs,
						Response:   fbResult.Response,
						Err:        "",
						DurationMS: time.Since(start).Milliseconds(),
					})
				}
				return fbResult.Response, nil
			}
			response, err := activeProvider.Chat(ctx, messages, providerToolDefs, activeModel, llmOpts)
			if al.debugTap != nil {
				errStr := ""
				if err != nil {
					errStr = err.Error()
				}
				providerName := ""
				if p, ok := agent.Provider.(interface{ Name() string }); ok {
					providerName = p.Name()
				}
				al.debugTap.Record(debugtap.Entry{
					Timestamp:  start,
					AgentID:    agent.ID,
					SessionKey: opts.SessionKey,
					Provider:   providerName,
					Model:      activeModel,
					Messages:   messages,
					Tools:      providerToolDefs,
					Response:   response,
					Err:        errStr,
					DurationMS: time.Since(start).Milliseconds(),
				})
			}
			return response, err
		}

		// Only the call is made again: the tools it follows have run, and their results
		// are in messages.
		retry := 0
		for ; ; retry++ {
			response, err = callLLM()
			// A turn whose own context is done (its deadline passed, or it was
			// cancelled) cannot be helped by trying again.
			if err == nil || ctx.Err() != nil {
				break
			}
			wait, reason, again := providers.NextTry(ctx, err, retry)

			// Real context window / token limit errors, not a timeout that names the
			// same words.
			errMsg := strings.ToLower(err.Error())
			isContextError := reason != providers.FailoverTimeout && (strings.Contains(errMsg, "context_length_exceeded") ||
				strings.Contains(errMsg, "context window") ||
				strings.Contains(errMsg, "context_window") ||
				strings.Contains(errMsg, "maximum context length") ||
				strings.Contains(errMsg, "token limit") ||
				strings.Contains(errMsg, "too many tokens") ||
				strings.Contains(errMsg, "max_tokens") ||
				strings.Contains(errMsg, "invalidparameter") ||
				strings.Contains(errMsg, "prompt is too long") ||
				strings.Contains(errMsg, "request too large"))

			if isContextError && retry < providers.MaxRetries {
				logger.WarnCF(
					"agent",
					"Context window error detected, attempting compression",
					map[string]any{
						"error": err.Error(),
						"retry": retry,
					},
				)

				if retry == 0 && !constants.IsInternalChannel(opts.Channel) && !opts.NoOutbound {
					al.bus.PublishOutbound(ctx, bus.OutboundMessage{
						Channel: opts.Channel,
						ChatID:  opts.ChatID,
						Content: "Context window exceeded. Compressing history and retrying...",
					})
				}

				_ = al.contextManager.Compact(ctx, &CompactRequest{
					SessionKey: opts.SessionKey,
					Reason:     ContextCompressReasonRetry,
					Budget:     agent.ContextWindow,
				})
				newHistory := agent.Sessions.GetHistory(opts.SessionKey)
				newSummary := agent.Sessions.GetSummary(opts.SessionKey)
				messages = agent.ContextBuilder.BuildMessagesWithOptions(
					newHistory, newSummary, "",
					nil, opts.Channel, opts.ChatID,
					opts.promptBuildOptions(),
				)
				continue
			}

			if !again || opts.NoModelRetry {
				break
			}
			// The wait and the new call would keep the model from a job this one gives way to.
			if cognition.ShouldYield(ctx) {
				return "", iteration, false, cognition.ErrYielded
			}
			providers.LogRetry("agent", err, reason, retry, wait)
			if werr := al.sitOut(ctx, wait); werr != nil {
				err = werr
				break
			}
			if cognition.ShouldYield(ctx) {
				return "", iteration, false, cognition.ErrYielded
			}
		}

		if err != nil {
			logger.ErrorCF("agent", "LLM call failed",
				map[string]any{
					"agent_id":  agent.ID,
					"iteration": iteration,
					"model":     activeModel,
					"error":     err.Error(),
				})
			if errors.Is(ctx.Err(), context.Canceled) {
				return "", iteration, false, fmt.Errorf("%w: %w: %w", errTurnCancelled, ctx.Err(), context.Cause(ctx))
			}
			// Attach failover classification so the user boundary can render a
			// friendly message even on the single-candidate path (which never
			// passes through the fallback chain that would classify for us).
			// Providers don't implement Name(), so take the provider from the
			// active candidate list (matched to activeModel, else the primary).
			providerName := ""
			for _, c := range activeCandidates {
				if c.Model == activeModel {
					providerName = c.Provider
					break
				}
			}
			if providerName == "" && len(activeCandidates) > 0 {
				providerName = activeCandidates[0].Provider
			}
			classified := providers.EnsureClassified(err, providerName, activeModel)
			if retry > 0 {
				return "", iteration, false, fmt.Errorf("LLM call failed after retries: %w", classified)
			}
			return "", iteration, false, fmt.Errorf("LLM call failed: %w", classified)
		}

		if opts.Report != nil {
			opts.Report.add(response.Usage, calledModel)
		}
		addTurnUsage(ctx, response.Usage)
		tools.NoteNativeSearch(ctx, "agent", response, map[string]any{
			"agent_id": agent.ID, "model": calledModel, "iteration": iteration,
		})

		// Save finishReason to turnState for SubTurn truncation detection
		if ts := turnStateFromContext(ctx); ts != nil {
			ts.SetLastFinishReason(response.FinishReason)
		}

		reasoningContent := response.Reasoning
		if reasoningContent == "" {
			reasoningContent = response.ReasoningContent
		}
		// The two reasoning publishers below run detached and can still be
		// publishing when the turn returns - for the final response they
		// usually are. The turn's context is cancelled on return, so they get
		// one without that cancellation, or the last reasoning of every turn
		// would be dropped. Each bounds itself with its own short timeout.
		detachedCtx := context.WithoutCancel(ctx)
		if !opts.NoOutbound {
			go al.handleReasoning(
				detachedCtx,
				reasoningContent,
				opts.Channel,
				al.targetReasoningChannelID(opts.Channel),
			)
			// For the pico channel, also publish the reasoning as a "thought" message
			// so the web UI can render it in a collapsible box.  This is best-effort
			// and independent of the per-channel reasoning-channel-ID path above
			// (which no-ops for pico because targetReasoningChannelID is empty).
			if opts.Channel == "pico" && strings.TrimSpace(reasoningContent) != "" {
				go al.publishPicoReasoning(detachedCtx, reasoningContent, opts.ChatID, opts.SessionKey, activeModel)
			}
		}

		logger.DebugCF("agent", "LLM response",
			map[string]any{
				"agent_id":       agent.ID,
				"iteration":      iteration,
				"content_chars":  len(response.Content),
				"tool_calls":     len(response.ToolCalls),
				"reasoning":      response.Reasoning,
				"target_channel": al.targetReasoningChannelID(opts.Channel),
				"channel":        opts.Channel,
			})

		if al.bus != nil && opts.Channel == "pico" && len(response.ToolCalls) > 0 && opts.AllowInterimPicoPublish &&
			!opts.NoOutbound {
			if strings.TrimSpace(response.Content) != "" {
				outCtx, outCancel := context.WithTimeout(ctx, 3*time.Second)
				err := al.bus.PublishOutbound(outCtx, bus.OutboundMessage{
					Channel:   opts.Channel,
					ChatID:    opts.ChatID,
					Content:   response.Content,
					ModelName: activeModel,
				})
				outCancel()
				if err != nil {
					logger.WarnCF("agent", "Failed to publish pico interim tool-call content", map[string]any{
						"error":     err.Error(),
						"channel":   opts.Channel,
						"chat_id":   opts.ChatID,
						"iteration": iteration,
					})
				}
			}
			al.publishPicoToolCalls(ctx, opts.ChatID, opts.SessionKey, activeModel, response.ToolCalls)
		}

		// Check if no tool calls - then check reasoning content if any
		if len(response.ToolCalls) == 0 {
			finalContent = response.Content
			if finalContent == "" && response.ReasoningContent != "" {
				finalContent = response.ReasoningContent
			}
			// A reply that is a model's own tool-call or chat-template markup is
			// not an answer: the provider layer already turned every call it could
			// recover into a structured one, so what is left is unusable. Ask once
			// within the turn's iteration budget, then fail the turn rather than
			// hand markup on as text.
			if tok := proactive.MarkupToken(finalContent); tok != "" {
				markupFields := map[string]any{
					"agent_id":      agent.ID,
					"iteration":     iteration,
					"token":         tok,
					"content_chars": len(finalContent),
				}
				if markupRetried {
					logger.WarnCF("agent", "Model replied with tool-call markup again; failing the turn", markupFields)
				} else {
					logger.InfoCF("agent", "Model replied with tool-call markup; asking once more", markupFields)
				}
				if !markupRetried {
					markupRetried = true
					finalContent = ""
					ephemeralMessages = append(ephemeralMessages, providers.Message{
						Role: "user",
						Content: "Your last reply was raw tool-call markup and could not be run. " +
							"To use a tool, call it through the tool-calling interface with arguments as a JSON object. " +
							"Otherwise answer in plain prose with no special tokens.",
					})
					continue
				}
				// The token is in the WARN above; the error may reach a chat, so it
				// carries none.
				return "", iteration, false, errMalformedModelOutput
			}
			if finalContent == "" {
				usageInfo := ""
				if response.Usage != nil {
					usageInfo = fmt.Sprintf("prompt_tokens=%d completion_tokens=%d", response.Usage.PromptTokens, response.Usage.CompletionTokens)
				}
				logger.ErrorCF("agent", "LLM returned empty content (no text, no reasoning, no tool calls)",
					map[string]any{
						"agent_id":      agent.ID,
						"iteration":     iteration,
						"finish_reason": response.FinishReason,
						"usage":         usageInfo,
					})
			}
			// Follow-up nudge: on the first iteration only, inject a steering message
			// so the LLM gets one more chance to call a tool it said it would call.
			// On iteration 2+ this is skipped and we break normally. A model that searched
			// the web by itself in this answer has acted: asked again, it would search and
			// answer a second time. Reasoning alone is no answer.
			searched := strings.TrimSpace(response.Content) != "" && len(response.NativeSearches)+len(response.Citations) > 0
			if agent.FollowUpNudge && iteration == 1 && !searched {
				logger.InfoCF("agent", "Follow-up nudge: text-only response on iteration 1, injecting steering message",
					map[string]any{"agent_id": agent.ID})
				ephemeralMessages = append(ephemeralMessages, providers.Message{
					Role:    "user",
					Content: "If you still need to call a tool to complete the task, do so now. If you already have enough information to answer directly, just respond.",
				})
				continue
			}
			logger.InfoCF("agent", "LLM response without tool calls (direct answer)",
				map[string]any{
					"agent_id":      agent.ID,
					"iteration":     iteration,
					"content_chars": len(finalContent),
				})
			break
		}

		normalizedToolCalls := make([]providers.ToolCall, 0, len(response.ToolCalls))
		for _, tc := range response.ToolCalls {
			normalizedToolCalls = append(normalizedToolCalls, providers.NormalizeToolCall(tc))
		}

		// Log tool calls
		toolNames := make([]string, 0, len(normalizedToolCalls))
		for _, tc := range normalizedToolCalls {
			toolNames = append(toolNames, tc.Name)
		}
		logger.InfoCF("agent", "LLM requested tool calls",
			map[string]any{
				"agent_id":  agent.ID,
				"tools":     toolNames,
				"count":     len(normalizedToolCalls),
				"iteration": iteration,
			})

		// Build assistant message with tool calls
		assistantMsg := providers.Message{
			Role:             "assistant",
			Content:          response.Content,
			ReasoningContent: response.ReasoningContent,
		}
		for _, tc := range normalizedToolCalls {
			argumentsJSON, _ := json.Marshal(tc.Arguments)
			// Copy ExtraContent to ensure thought_signature is persisted for Gemini 3
			extraContent := tc.ExtraContent
			thoughtSignature := ""
			if tc.Function != nil {
				thoughtSignature = tc.Function.ThoughtSignature
			}

			assistantMsg.ToolCalls = append(assistantMsg.ToolCalls, providers.ToolCall{
				ID:   tc.ID,
				Type: "function",
				Name: tc.Name,
				Function: &providers.FunctionCall{
					Name:             tc.Name,
					Arguments:        string(argumentsJSON),
					ThoughtSignature: thoughtSignature,
				},
				ExtraContent:     extraContent,
				ThoughtSignature: thoughtSignature,
			})
		}
		messages = append(messages, assistantMsg)

		// Save assistant message with tool calls to session
		agent.Sessions.AddFullMessage(opts.SessionKey, assistantMsg)

		// The calls of one response run concurrently. A proactive turn's trust is
		// lowered by any tool that reads outside text, so the whole batch is noted
		// BEFORE any call of it runs: otherwise a propose_order beside a web_search
		// would pass or fail by goroutine scheduling.
		tools.NoteToolCalls(ctx, toolNames...)

		// Execute tool calls in parallel
		type indexedAgentResult struct {
			result *tools.ToolResult
			tc     providers.ToolCall
		}

		agentResults := make([]indexedAgentResult, len(normalizedToolCalls))
		var wg sync.WaitGroup

		for i, tc := range normalizedToolCalls {
			agentResults[i].tc = tc

			wg.Add(1)
			go func(idx int, tc providers.ToolCall) {
				defer wg.Done()

				argsJSON, _ := json.Marshal(tc.Arguments)
				// Redact before truncating: a secret cut at the boundary would
				// otherwise leave its prefix in the log.
				argsPreview := utils.Truncate(logger.Redact(string(argsJSON)), 200)
				logger.InfoCF("agent", fmt.Sprintf("Tool call: %s(%s)", tc.Name, argsPreview),
					map[string]any{
						"agent_id":  agent.ID,
						"tool":      tc.Name,
						"iteration": iteration,
					})

				// Create async callback for tools that implement AsyncExecutor.
				// When the background work completes, this publishes the result
				// as an inbound system message so processSystemMessage routes it
				// back to the user via the normal agent loop.
				asyncCallback := func(_ context.Context, result *tools.ToolResult) {
					al.deliverAsyncToolResult(ctx, tc, result)
				}

				// Session-scoped tools (seahorse short_grep/short_expand) read the
				// caller's session from ctx and fail closed without it.
				toolCtx := tools.WithToolSessionKey(ctx, opts.SessionKey)
				toolResult := agent.Tools.ExecuteWithContext(
					toolCtx,
					tc.Name,
					tc.Arguments,
					opts.Channel,
					opts.ChatID,
					asyncCallback,
				)
				agentResults[idx].result = toolResult
			}(i, tc)
		}
		wg.Wait()

		allResponsesHandled := len(agentResults) > 0

		// Process results in original order (send to user, save to session)
		for _, r := range agentResults {
			// A turn that delivers nothing cannot have had its request satisfied
			// by a tool's delivery, whatever the tool claims.
			if !r.result.ResponseHandled || opts.NoOutbound {
				allResponsesHandled = false
			}

			// Send ForUser content to user immediately if not Silent
			if !r.result.Silent && r.result.ForUser != "" && opts.SendResponse && !opts.NoOutbound {
				al.bus.PublishOutbound(ctx, bus.OutboundMessage{
					Channel: opts.Channel,
					ChatID:  opts.ChatID,
					Content: r.result.ForUser,
				})
				logger.DebugCF("agent", "Sent tool result to user",
					map[string]any{
						"tool":        r.tc.Name,
						"content_len": len(r.result.ForUser),
					})
			}

			// If tool returned media refs, publish them as outbound media only when the
			// tool explicitly marked the user-visible delivery as already handled.
			if len(r.result.Media) > 0 && !opts.NoOutbound {
				outboundMedia := al.buildOutboundMediaMessage(opts.Channel, opts.ChatID, r.result.Media)
				if r.result.ResponseHandled {
					if al.channelManager != nil {
						if err := al.channelManager.SendMedia(ctx, outboundMedia); err != nil {
							allResponsesHandled = false
							logger.WarnCF("agent", "Synchronous media send failed, falling back to bus delivery",
								map[string]any{
									"agent_id": agent.ID,
									"tool":     r.tc.Name,
									"error":    err.Error(),
								})
							al.bus.PublishOutboundMedia(ctx, outboundMedia)
						}
					} else {
						al.bus.PublishOutboundMedia(ctx, outboundMedia)
					}
				}
			}

			// Determine content for LLM based on tool result
			if len(r.result.Media) > 0 && !r.result.ResponseHandled {
				r.result.ArtifactTags = al.buildArtifactTags(r.result.Media)
			}
			contentForLLM := r.result.ContentForLLM()

			resultFull := utils.Truncate(contentForLLM, 5000)
			resultPreview := strings.NewReplacer("\n", " ", "\r", "", `"`, "'").Replace(utils.Truncate(contentForLLM, 200))
			resultB64 := base64.StdEncoding.EncodeToString([]byte(resultFull))
			logger.InfoCF("agent", fmt.Sprintf("Tool result: %s", r.tc.Name),
				map[string]any{
					"agent_id":       agent.ID,
					"tool":           r.tc.Name,
					"iteration":      iteration,
					"result_preview": resultPreview,
					"result_b64":     resultB64,
					"has_error":      r.result.Err != nil,
				})

			toolResultMsg := providers.Message{
				Role:       "tool",
				Content:    contentForLLM,
				ToolCallID: r.tc.ID,
			}
			messages = append(messages, toolResultMsg)

			// Save tool result message to session
			agent.Sessions.AddFullMessage(opts.SessionKey, toolResultMsg)
		}

		if allResponsesHandled {
			summaryMsg := providers.Message{
				Role:    "assistant",
				Content: handledToolResponseSummary,
			}
			messages = append(messages, summaryMsg)
			agent.Sessions.AddFullMessage(opts.SessionKey, summaryMsg)

			logger.InfoCF("agent", "Tool output satisfied delivery; ending turn without follow-up LLM",
				map[string]any{
					"agent_id":   agent.ID,
					"iteration":  iteration,
					"tool_count": len(agentResults),
				})
			return "", iteration, true, nil
		}

		// A turn whose answer is a recorded decision ends here once it is recorded:
		// the tool results are in the transcript and nothing is left to say.
		if opts.EndTurnWhen != nil && opts.EndTurnWhen() {
			logger.InfoCF("agent", "Turn ended after its decision; no closing model call",
				map[string]any{"agent_id": agent.ID, "iteration": iteration, "tool_count": len(agentResults)})
			return "", iteration, true, nil
		}

		// Tick down TTL of discovered tools after processing tool results.
		// Only reached when tool calls were made (the loop continues);
		// the break on no-tool-call responses skips this.
		// NOTE: This is safe because processMessage is sequential per agent.
		// If per-agent concurrency is added, TTL consistency between
		// ToProviderDefs and Get must be re-evaluated.
		agent.Tools.TickTTL()
		logger.DebugCF("agent", "TTL tick after tool execution", map[string]any{
			"agent_id": agent.ID, "iteration": iteration,
		})
	}

	return finalContent, iteration, false, nil
}

// selectCandidates returns the model candidates and resolved model name to use
// for a conversation turn. When model routing is configured and the incoming
// message scores below the complexity threshold, it returns the light model
// candidates instead of the primary ones.
//
// The returned (candidates, model) pair is used for all LLM calls within one
// turn — tool follow-up iterations use the same tier as the initial call so
// that a multi-step tool chain doesn't switch models mid-way.
func (al *AgentLoop) selectCandidates(
	agent *AgentInstance,
	userMsg string,
	history []providers.Message,
) (candidates []providers.FallbackCandidate, model string, usedLight bool) {
	if agent.Router == nil || len(agent.LightCandidates) == 0 {
		return agent.Candidates, resolvedCandidateModel(agent.Candidates, agent.Model), false
	}

	_, usedLight, score := agent.Router.SelectModel(userMsg, history, agent.Model)
	if !usedLight {
		logger.DebugCF("agent", "Model routing: primary model selected",
			map[string]any{
				"agent_id":  agent.ID,
				"score":     score,
				"threshold": agent.Router.Threshold(),
			})
		return agent.Candidates, resolvedCandidateModel(agent.Candidates, agent.Model), false
	}

	logger.InfoCF("agent", "Model routing: light model selected",
		map[string]any{
			"agent_id":    agent.ID,
			"light_model": agent.Router.LightModel(),
			"score":       score,
			"threshold":   agent.Router.Threshold(),
		})
	return agent.LightCandidates, resolvedCandidateModel(agent.LightCandidates, agent.Router.LightModel()), true
}

// selectTurnCandidates is selectCandidates for a turn that may pin its model
// tier. Turns that do not (ModelOverride unset) are routed exactly as before.
func (al *AgentLoop) selectTurnCandidates(
	agent *AgentInstance,
	opts processOptions,
	history []providers.Message,
) (candidates []providers.FallbackCandidate, model string, usedLight bool) {
	switch opts.ModelOverride {
	case modelLight:
		if len(agent.LightCandidates) > 0 && agent.LightProvider != nil {
			fallback := agent.Model
			if agent.Router != nil {
				fallback = agent.Router.LightModel()
			}
			return agent.LightCandidates, resolvedCandidateModel(agent.LightCandidates, fallback), true
		}
		fallthrough
	case modelPrimary:
		return agent.Candidates, resolvedCandidateModel(agent.Candidates, agent.Model), false
	}
	return al.selectCandidates(agent, opts.UserMessage, history)
}

// GetStartupInfo returns information about loaded tools and skills for logging.
func (al *AgentLoop) GetStartupInfo() map[string]any {
	info := make(map[string]any)

	registry := al.GetRegistry()
	agent := registry.GetDefaultAgent()
	if agent == nil {
		return info
	}

	// Tools info
	toolsList := agent.Tools.List()
	info["tools"] = map[string]any{
		"count": len(toolsList),
		"names": toolsList,
	}

	// Skills info
	info["skills"] = agent.ContextBuilder.GetSkillsInfo()

	// Agents info
	info["agents"] = map[string]any{
		"count": len(registry.ListAgentIDs()),
		"ids":   registry.ListAgentIDs(),
	}

	return info
}

// formatMessagesForLog formats messages for logging
func formatMessagesForLog(messages []providers.Message) string {
	if len(messages) == 0 {
		return "[]"
	}

	var sb strings.Builder
	sb.WriteString("[\n")
	for i, msg := range messages {
		fmt.Fprintf(&sb, "  [%d] Role: %s\n", i, msg.Role)
		if len(msg.ToolCalls) > 0 {
			sb.WriteString("  ToolCalls:\n")
			for _, tc := range msg.ToolCalls {
				fmt.Fprintf(&sb, "    - ID: %s, Type: %s, Name: %s\n", tc.ID, tc.Type, tc.Name)
				if tc.Function != nil {
					fmt.Fprintf(
						&sb,
						"      Arguments: %s\n",
						utils.Truncate(tc.Function.Arguments, 200),
					)
				}
			}
		}
		if msg.Content != "" {
			content := utils.Truncate(msg.Content, 200)
			fmt.Fprintf(&sb, "  Content: %s\n", content)
		}
		if msg.ToolCallID != "" {
			fmt.Fprintf(&sb, "  ToolCallID: %s\n", msg.ToolCallID)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("]")
	return sb.String()
}

// formatToolsForLog formats tool definitions for logging
func formatToolsForLog(toolDefs []providers.ToolDefinition) string {
	if len(toolDefs) == 0 {
		return "[]"
	}

	var sb strings.Builder
	sb.WriteString("[\n")
	for i, tool := range toolDefs {
		fmt.Fprintf(&sb, "  [%d] Type: %s, Name: %s\n", i, tool.Type, tool.Function.Name)
		fmt.Fprintf(&sb, "      Description: %s\n", tool.Function.Description)
		if len(tool.Function.Parameters) > 0 {
			fmt.Fprintf(
				&sb,
				"      Parameters: %s\n",
				utils.Truncate(fmt.Sprintf("%v", tool.Function.Parameters), 200),
			)
		}
	}
	sb.WriteString("]")
	return sb.String()
}

func (al *AgentLoop) handleCommand(
	ctx context.Context,
	msg bus.InboundMessage,
	agent *AgentInstance,
	opts *processOptions,
) (string, bool) {
	if !commands.HasCommandPrefix(msg.Content) {
		return "", false
	}

	if al.cmdRegistry == nil {
		return "", false
	}

	rt := al.buildCommandsRuntime(agent, opts)
	executor := commands.NewExecutor(al.cmdRegistry, rt)

	var commandReply string
	result := executor.Execute(ctx, commands.Request{
		Channel:  msg.Channel,
		ChatID:   msg.ChatID,
		SenderID: msg.SenderID,
		PeerKind: msg.Peer.Kind,
		Text:     msg.Content,
		Reply: func(text string) error {
			commandReply = text
			return nil
		},
	})

	switch result.Outcome {
	case commands.OutcomeHandled:
		if result.Err != nil {
			return mapCommandError(result), true
		}
		if commandReply != "" {
			return commandReply, true
		}
		return "", true
	default: // OutcomePassthrough — let the message fall through to LLM
		return "", false
	}
}

// armToolPolicy hands the running configuration to the tool policy check.
//
// C-2: wired from NewAgentLoop for the same reason as the loss tracker - every
// mode that runs trading tools builds an AgentLoop - and because
// ExecuteWithContext is a method on ToolRegistry with no config of its own.
//
// It must ALSO run on every config reload. ReloadProviderAndConfig rebuilds the
// tools from the new config, so a tool that implements paper mode itself picks
// up a change at once; the policy's copy would not. Turning paper_trading_mode
// on from the dashboard would then leave create_order simulating while the
// backstop - still holding the old value - let futures_open_position place
// live orders.
//
// Both production callers of NewAgentLoop are separate process modes (the CLI
// agent and the gateway), one loop each, so the process-global notifier is
// never shared between two buses.
func armToolPolicy(cfg *config.Config, msgBus *bus.MessageBus) {
	tools.SetPolicyConfig(cfg.TradingRisk.PaperTradingMode)
	// Who the owner is and whether approvals are on, for propose_order's turn check.
	tools.SetProposalConfig(cfg)
	if ignored := tools.SetRequiredApprovals(cfg.Tools.ApprovalRequiredTools()); len(ignored) > 0 {
		logger.WarnCF("agent", "Ignoring require_approval on tools that reduce exposure",
			map[string]any{"tools": ignored})
	}
	tools.SetApprovalNotifier(approvalNotifier(msgBus))
}

// approvalNotifier delivers approval codes to the operator. Chat channels get an
// outbound message. The CLI has no outbound consumer - only the channel manager
// drains the bus - so the code is written to the terminal's stderr instead.
func approvalNotifier(msgBus *bus.MessageBus) tools.ApprovalNotifier {
	return func(ctx context.Context, channel, chatID, text string) error {
		if channel == "cli" {
			_, err := fmt.Fprintln(os.Stderr, "\n"+text)
			return err
		}
		if msgBus == nil {
			return fmt.Errorf("no message bus to reach channel %q", channel)
		}
		pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return msgBus.PublishOutbound(pubCtx, bus.OutboundMessage{
			Channel: channel,
			ChatID:  chatID,
			Content: text,
		})
	}
}

func (al *AgentLoop) buildCommandsRuntime(agent *AgentInstance, opts *processOptions) *commands.Runtime {
	registry := al.GetRegistry()
	cfg := al.GetConfig()
	rt := &commands.Runtime{
		Config:          cfg,
		ListAgentIDs:    registry.ListAgentIDs,
		ListDefinitions: al.cmdRegistry.Definitions,
		ApproveToolCall: tools.Approvals().Approve,
		DenyToolCall:    tools.Approvals().Deny,
		GetEnabledChannels: func() []string {
			if al.channelManager == nil {
				return nil
			}
			return al.channelManager.GetEnabledChannels()
		},
		SwitchChannel: func(value string) error {
			if al.channelManager == nil {
				return fmt.Errorf("channel manager not initialized")
			}
			if _, exists := al.channelManager.GetChannel(value); !exists && value != "cli" {
				return fmt.Errorf("channel '%s' not found or not enabled", value)
			}
			return nil
		},
	}
	if agent != nil {
		rt.GetModelInfo = func() (string, string) {
			return agent.Model, resolvedCandidateProvider(agent.Candidates, cfg.Agents.Defaults.Provider)
		}
		rt.SwitchModel = func(value string) (string, error) {
			value = strings.TrimSpace(value)
			modelCfg, err := resolvedModelConfig(cfg, value, agent.Workspace)
			if err != nil {
				return "", err
			}

			nextProvider, _, err := providers.CreateProviderFromConfig(modelCfg)
			if err != nil {
				return "", fmt.Errorf("failed to initialize model %q: %w", value, err)
			}

			nextCandidates := resolveModelCandidates(cfg, cfg.Agents.Defaults.Provider, modelCfg.Model, agent.Fallbacks)
			if len(nextCandidates) == 0 {
				return "", fmt.Errorf("model %q did not resolve to any provider candidates", value)
			}

			oldModel := agent.Model
			oldProvider := agent.Provider
			agent.Model = value
			agent.Provider = nextProvider
			agent.Candidates = nextCandidates
			agent.ThinkingLevel = parseThinkingLevel(modelCfg.ThinkingLevel)
			// The window and output limit belong to the model: take the new
			// model's own, not the startup model's.
			agent.MaxTokens, agent.ContextWindow = resolveContextSizing(&cfg.Agents.Defaults, modelCfg)

			if oldProvider != nil && oldProvider != nextProvider {
				if stateful, ok := oldProvider.(providers.StatefulProvider); ok {
					stateful.Close()
				}
			}
			return oldModel, nil
		}

		rt.ClearHistory = func() error {
			if opts == nil {
				return fmt.Errorf("process options not available")
			}
			if agent.Sessions == nil {
				return fmt.Errorf("sessions not initialized for agent")
			}

			// Delegate to context manager so seahorse DB is cleared alongside JSONL.
			return al.contextManager.Clear(context.Background(), opts.SessionKey)
		}

		rt.GetContextStats = func() *commands.ContextStats {
			if opts == nil || agent.Sessions == nil {
				return nil
			}
			usage := computeContextUsageFor(context.Background(), agent, opts.SessionKey, opts.promptBuildOptions())
			if usage == nil {
				return nil
			}
			history := agent.Sessions.GetHistory(opts.SessionKey)
			return &commands.ContextStats{
				UsedTokens:       usage.UsedTokens,
				TotalTokens:      usage.TotalTokens,
				CompressAtTokens: usage.CompressAtTokens,
				UsedPercent:      usage.UsedPercent,
				MessageCount:     len(history),
			}
		}
	}
	return rt
}

func mapCommandError(result commands.ExecuteResult) string {
	if result.Command == "" {
		return fmt.Sprintf("Failed to execute command: %v", result.Err)
	}
	return fmt.Sprintf("Failed to execute /%s: %v", result.Command, result.Err)
}

// extractPeer extracts the routing peer from the inbound message's structured Peer field.
func extractPeer(msg bus.InboundMessage) *routing.RoutePeer {
	if msg.Peer.Kind == "" {
		return nil
	}
	peerID := msg.Peer.ID
	if peerID == "" {
		if msg.Peer.Kind == "direct" {
			peerID = msg.SenderID
		} else {
			peerID = msg.ChatID
		}
	}
	return &routing.RoutePeer{Kind: msg.Peer.Kind, ID: peerID}
}

func inboundMetadata(msg bus.InboundMessage, key string) string {
	if msg.Metadata == nil {
		return ""
	}
	return msg.Metadata[key]
}

// extractParentPeer extracts the parent peer (reply-to) from inbound message metadata.
func extractParentPeer(msg bus.InboundMessage) *routing.RoutePeer {
	parentKind := inboundMetadata(msg, metadataKeyParentPeerKind)
	parentID := inboundMetadata(msg, metadataKeyParentPeerID)
	if parentKind == "" || parentID == "" {
		return nil
	}
	return &routing.RoutePeer{Kind: parentKind, ID: parentID}
}

// Helper to extract provider from registry for cleanup
func extractProvider(registry *AgentRegistry) (providers.LLMProvider, bool) {
	if registry == nil {
		return nil, false
	}
	// Get any agent to access the provider
	defaultAgent := registry.GetDefaultAgent()
	if defaultAgent == nil {
		return nil, false
	}
	return defaultAgent.Provider, true
}

// withAutonomousTaint gives an autonomous turn that has no taint one that starts at
// untrusted. Untrusted is what the policy engine saw for such a turn before it had a
// taint (turnTrust: no holder and no person means untrusted), so attaching the
// holder for the egress ledger must not raise the trust the engine reads. A turn that
// already carries a taint (RunProactiveTurn's) is returned unchanged.
func withAutonomousTaint(ctx context.Context) context.Context {
	if tools.IsAutonomousOrigin(tools.ToolOrigin(ctx)) && proactive.TaintFrom(ctx) == nil {
		return proactive.WithTaint(ctx, proactive.NewTaint(proactive.TrustUntrusted))
	}
	return ctx
}
