package agent

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/media"
	"github.com/cryptoquantumwave/khunquant/pkg/memory"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/routing"
	"github.com/cryptoquantumwave/khunquant/pkg/session"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"

	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/binance"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/binanceth"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/bitkub"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/okx"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/settrade"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/webull"
)

// AgentInstance represents a fully configured agent with its own workspace,
// session manager, context builder, and tool registry.
type AgentInstance struct {
	ID                        string
	Name                      string
	Model                     string
	Fallbacks                 []string
	Workspace                 string
	MaxIterations             int
	MaxTokens                 int
	Temperature               float64
	ThinkingLevel             ThinkingLevel
	ContextWindow             int
	SummarizeMessageThreshold int
	SummarizeTokenPercent     int
	Provider                  providers.LLMProvider
	Sessions                  session.SessionStore
	ContextBuilder            *ContextBuilder
	Tools                     *tools.ToolRegistry
	Subagents                 *config.SubagentsConfig
	SkillsFilter              []string
	MCPServerAllowlist        map[string]struct{}
	Candidates                []providers.FallbackCandidate

	// snapshotStore is the shared snapshot database, closed when the agent shuts down.
	snapshotStore *snapshot.Store

	// financialCollector injects portfolio/DCA/DN summary into dynamic prompt.
	financialCollector *FinancialContextCollector

	// Router is non-nil when model routing is configured and the light model
	// was successfully resolved. It scores each incoming message and decides
	// whether to route to LightCandidates or stay with Candidates.
	Router *routing.Router
	// LightCandidates holds the resolved provider candidates for the light model.
	// Pre-computed at agent creation to avoid repeated model_list lookups at runtime.
	LightCandidates []providers.FallbackCandidate
	// LightProvider is the concrete provider instance for the configured light model.
	// It is only used when routing selects the light tier for a turn.
	LightProvider providers.LLMProvider
	// CandidateProviders maps "provider/model" keys to per-candidate LLMProvider
	// instances. This allows each fallback model to use its own api_base and api_key
	// from model_list, instead of inheriting the primary model's provider config.
	CandidateProviders map[string]providers.LLMProvider

	// FollowUpNudge injects a steering message when the LLM returns a text-only
	// response on the first iteration, giving it one more chance to call a tool. An answer
	// in which the model searched the web by itself is not nudged.
	FollowUpNudge bool
}

// NewAgentInstance creates an agent instance from config.
func NewAgentInstance(
	agentCfg *config.AgentConfig,
	defaults *config.AgentDefaults,
	cfg *config.Config,
	provider providers.LLMProvider,
) *AgentInstance {
	workspace := resolveAgentWorkspace(agentCfg, defaults)
	os.MkdirAll(workspace, 0o755)

	model := resolveAgentModel(agentCfg, defaults)
	// An agent on the default model takes the ID and the settings of the entry the
	// provider was made from. primary is what the candidates are looked up by.
	primary := model
	resolved := resolvedDefaultModel(agentCfg, defaults)
	if resolved != nil {
		model, primary = resolved.ID, resolved.Model
		if !strings.Contains(primary, "/") {
			primary = "openai/" + primary
		}
	}
	fallbacks := resolveAgentFallbacks(agentCfg, defaults)
	var mcpServers []string
	if agentCfg != nil && agentCfg.MCPServers != nil {
		mcpServers = agentCfg.MCPServers
	}
	agentMCPServerAllowlist := resolveAgentMCPServerAllowlist(mcpServers)

	restrict := defaults.RestrictToWorkspace
	readRestrict := restrict && !defaults.AllowReadOutsideWorkspace

	// Compile path whitelist patterns from config.
	allowReadPaths := buildAllowReadPatterns(cfg)
	allowWritePaths := compilePatterns(cfg.Tools.AllowWritePaths)

	toolsRegistry := tools.NewToolRegistry()

	if cfg.Tools.IsToolEnabled("read_file") {
		maxReadFileSize := cfg.Tools.ReadFile.MaxReadFileSize
		toolsRegistry.Register(tools.NewReadFileTool(workspace, readRestrict, maxReadFileSize, allowReadPaths))
	}
	if cfg.Tools.IsToolEnabled("write_file") {
		toolsRegistry.Register(tools.NewWriteFileTool(workspace, restrict, allowWritePaths))
	}
	if cfg.Tools.IsToolEnabled("list_dir") {
		toolsRegistry.Register(tools.NewListDirTool(workspace, readRestrict, allowReadPaths))
	}
	if cfg.Tools.IsToolEnabled("exec") {
		execTool, err := tools.NewExecToolWithConfig(workspace, restrict, cfg, buildExecAllowPatterns(cfg))
		if err != nil {
			logger.ErrorCF("agent", "Failed to initialize exec tool; continuing without exec",
				map[string]any{"error": err.Error()})
		} else {
			toolsRegistry.Register(execTool)
		}
	}

	if cfg.Tools.IsToolEnabled("edit_file") {
		toolsRegistry.Register(tools.NewEditFileTool(workspace, restrict, allowWritePaths))
	}
	if cfg.Tools.IsToolEnabled("append_file") {
		toolsRegistry.Register(tools.NewAppendFileTool(workspace, restrict, allowWritePaths))
	}
	// remember keeps a fact in memory/MEMORY.md: at once in the owner's own conversation,
	// as a suggestion the owner confirms in the digest anywhere else. It is registered
	// like the file tools it replaces for a background turn; which turn may call it is
	// decided by tools.TurnMayCall.
	if cfg.Tools.IsToolEnabled(tools.NameRemember) {
		toolsRegistry.Register(tools.NewRememberTool(workspace))
	}

	if cfg.Tools.IsToolEnabled("get_assets_list") {
		toolsRegistry.Register(tools.NewExchangeBalanceTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_total_value") {
		toolsRegistry.Register(tools.NewExchangeTotalValueTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("list_portfolios") {
		toolsRegistry.Register(tools.NewListPortfoliosTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("webull_reconnect") {
		toolsRegistry.Register(tools.NewWebullReconnectTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_pnl_summary") {
		toolsRegistry.Register(tools.NewGetPnLSummaryTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_pnl_detail") {
		toolsRegistry.Register(tools.NewGetPnLDetailTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("config_encrypt_keys") {
		toolsRegistry.Register(tools.NewConfigEncryptKeysTool(cfg))
	}

	// Snapshot tools — share a single Store instance.
	var snapshotStore *snapshot.Store
	if cfg.Tools.IsToolEnabled("take_snapshot") || cfg.Tools.IsToolEnabled("query_snapshots") ||
		cfg.Tools.IsToolEnabled("snapshot_summary") || cfg.Tools.IsToolEnabled("delete_snapshots") {
		var err error
		snapshotStore, err = snapshot.NewStore(workspace)
		if err != nil {
			log.Printf("snapshot: init store: %v; snapshot tools disabled", err)
		}
	}
	if snapshotStore != nil {
		if cfg.Tools.IsToolEnabled("take_snapshot") {
			toolsRegistry.Register(tools.NewTakeSnapshotTool(cfg, snapshotStore))
		}
		if cfg.Tools.IsToolEnabled("query_snapshots") {
			toolsRegistry.Register(tools.NewQuerySnapshotsTool(snapshotStore))
		}
		if cfg.Tools.IsToolEnabled("snapshot_summary") {
			toolsRegistry.Register(tools.NewSnapshotSummaryTool(snapshotStore))
		}
		if cfg.Tools.IsToolEnabled("delete_snapshots") {
			toolsRegistry.Register(tools.NewDeleteSnapshotsTool(snapshotStore))
		}
	}

	// Financial context collector — injects portfolio/DCA/DN summary into dynamic prompt.
	var financialCollector *FinancialContextCollector
	if defaults.InjectFinancialContext {
		profileStore := openProfileStore(cfg)
		contributors := buildFinancialContributors(
			workspace,
			defaults.MaxContextAssets,
			defaults.MaxContextDCAPlans,
			defaults.MaxContextDNPlans,
			profileStore,
		)
		contributors = withIntentsContributor(cfg, contributors, profileStore)
		if len(contributors) > 0 {
			ttl := time.Duration(defaults.FinancialContextTTLMinutes) * time.Minute
			financialCollector = NewFinancialContextCollector(contributors, ttl)
		}
	}

	// Market intelligence tools (Track A).
	if cfg.Tools.IsToolEnabled("get_ticker") {
		toolsRegistry.Register(tools.NewGetTickerTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_tickers") {
		toolsRegistry.Register(tools.NewGetTickersTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_ohlcv") {
		toolsRegistry.Register(tools.NewGetOHLCVTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_orderbook") {
		toolsRegistry.Register(tools.NewGetOrderBookTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_markets") {
		toolsRegistry.Register(tools.NewGetMarketsTool(cfg))
	}

	// Order execution tools (Track B).
	if cfg.Tools.IsToolEnabled("create_order") {
		toolsRegistry.Register(tools.NewCreateOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("cancel_order") {
		toolsRegistry.Register(tools.NewCancelOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_order") {
		toolsRegistry.Register(tools.NewGetOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_open_orders") {
		toolsRegistry.Register(tools.NewGetOpenOrdersTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_order_history") {
		toolsRegistry.Register(tools.NewGetOrderHistoryTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_trade_history") {
		toolsRegistry.Register(tools.NewGetTradeHistoryTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("emergency_stop") {
		toolsRegistry.Register(tools.NewEmergencyStopTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("paper_trade") {
		toolsRegistry.Register(tools.NewPaperTradeTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("get_order_rate_status") {
		toolsRegistry.Register(tools.NewGetOrderRateStatusTool())
	}

	// Options tools (Track B3).
	if cfg.Tools.IsToolEnabled("option_quote") {
		toolsRegistry.Register(tools.NewOptionQuoteTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("option_create_order") {
		toolsRegistry.Register(tools.NewOptionCreateOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("option_cancel_order") {
		toolsRegistry.Register(tools.NewOptionCancelOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("option_get_order") {
		toolsRegistry.Register(tools.NewOptionGetOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("option_open_orders") {
		toolsRegistry.Register(tools.NewOptionOpenOrdersTool(cfg))
	}

	if cfg.Tools.IsToolEnabled("futures_set_leverage") {
		toolsRegistry.Register(tools.NewFuturesSetLeverageTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_open_position") {
		toolsRegistry.Register(tools.NewFuturesOpenPositionTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_get_order") {
		toolsRegistry.Register(tools.NewFuturesGetOrderTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_get_positions") {
		toolsRegistry.Register(tools.NewFuturesGetPositionsTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_get_funding") {
		toolsRegistry.Register(tools.NewFuturesGetFundingTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_validate_market") {
		toolsRegistry.Register(tools.NewFuturesValidateMarketTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_risk_summary") {
		toolsRegistry.Register(tools.NewFuturesRiskSummaryTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_estimate_funding_fee") {
		toolsRegistry.Register(tools.NewFuturesEstimateFundingFeeTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_close_position") {
		toolsRegistry.Register(tools.NewFuturesClosePositionTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_reduce_position") {
		toolsRegistry.Register(tools.NewFuturesReducePositionTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_modify_protection") {
		toolsRegistry.Register(tools.NewFuturesModifyProtectionTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_cancel_orders") {
		toolsRegistry.Register(tools.NewFuturesCancelOrdersTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("futures_emergency_flatten") {
		toolsRegistry.Register(tools.NewFuturesEmergencyFlattenTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("funding_rate_history") {
		toolsRegistry.Register(tools.NewFundingRateHistoryTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("scan_delta_neutral_opportunities") {
		toolsRegistry.Register(tools.NewScanDeltaNeutralOpportunitiesTool(cfg))
	}
	if cfg.Tools.IsToolEnabled(tools.NameGetDeltaNeutralSpread) {
		toolsRegistry.Register(tools.NewGetDeltaNeutralSpreadTool(cfg))
	}
	if cfg.Tools.IsToolEnabled(tools.NameGetDeltaNeutralEarn) {
		toolsRegistry.Register(tools.NewGetDeltaNeutralEarnTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("earn_overview") {
		toolsRegistry.Register(tools.NewEarnOverviewTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("manage_earn_position") {
		toolsRegistry.Register(tools.NewManageEarnPositionTool(cfg))
	}

	// Technical analysis tools (Track C).
	if cfg.Tools.IsToolEnabled("calculate_indicators") {
		toolsRegistry.Register(tools.NewCalculateIndicatorsTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("market_analysis") {
		toolsRegistry.Register(tools.NewMarketAnalysisTool(cfg))
	}
	if cfg.Tools.IsToolEnabled("portfolio_allocation") {
		toolsRegistry.Register(tools.NewPortfolioAllocationTool(cfg))
	}

	// Transfer tools (Track D — alert tools require cron service, registered in gateway).
	if cfg.Tools.IsToolEnabled("transfer_funds") {
		toolsRegistry.Register(tools.NewTransferFundsTool(cfg))
	}

	sessionsDir := filepath.Join(workspace, "sessions")
	sessions := initSessionStore(sessionsDir)

	mcpDiscoveryActive := cfg.Tools.MCP.Enabled && cfg.Tools.MCP.Discovery.Enabled
	contextBuilder := NewContextBuilder(workspace).WithToolDiscovery(
		mcpDiscoveryActive && cfg.Tools.MCP.Discovery.UseBM25,
		mcpDiscoveryActive && cfg.Tools.MCP.Discovery.UseRegex,
	).WithSplitOnMarker(cfg.Agents.Defaults.SplitOnMarker)
	if financialCollector != nil {
		contextBuilder = contextBuilder.WithFinancialCollector(financialCollector)
	}

	agentID := routing.DefaultAgentID
	agentName := ""
	var subagents *config.SubagentsConfig
	var skillsFilter []string

	if agentCfg != nil {
		agentID = routing.NormalizeAgentID(agentCfg.ID)
		agentName = agentCfg.Name
		subagents = agentCfg.Subagents
		skillsFilter = agentCfg.Skills
	}

	maxIter := defaults.MaxToolIterations
	if maxIter == 0 {
		maxIter = 20
	}

	// The model entry the agent runs, resolved once: it carries this model's
	// own context sizing and thinking level.
	var modelCfg *config.ModelConfig
	if resolved != nil {
		modelCfg = &config.ModelConfig{
			MaxTokens:     resolved.MaxTokens,
			ContextWindow: resolved.ContextWindow,
			ThinkingLevel: resolved.ThinkingLevel,
		}
	} else if mc, err := cfg.GetModelConfig(model); err == nil {
		modelCfg = mc
	}
	maxTokens, contextWindow := resolveContextSizing(defaults, modelCfg)
	if maxTokens >= contextWindow {
		logger.WarnCF("agent", "max_tokens is not smaller than context_window: no room is left for the conversation",
			map[string]any{"model": model, "max_tokens": maxTokens, "context_window": contextWindow})
	}

	temperature := 0.7
	if defaults.Temperature != nil {
		temperature = *defaults.Temperature
	}

	var thinkingLevelStr string
	if modelCfg != nil {
		thinkingLevelStr = modelCfg.ThinkingLevel
	}
	thinkingLevel := parseThinkingLevel(thinkingLevelStr)

	summarizeMessageThreshold := defaults.SummarizeMessageThreshold
	if summarizeMessageThreshold == 0 {
		summarizeMessageThreshold = 20
	}

	summarizeTokenPercent := defaults.SummarizeTokenPercent
	if summarizeTokenPercent == 0 {
		summarizeTokenPercent = 75
	}

	// Resolve fallback candidates
	candidates := resolveModelCandidates(cfg, defaults.Provider, primary, fallbacks)

	candidateProviders := make(map[string]providers.LLMProvider)
	populateCandidateProvidersFromNames(cfg, workspace, fallbacks, candidateProviders)

	// Model routing setup: pre-resolve light model candidates at creation time
	// to avoid repeated model_list lookups on every incoming message.
	var router *routing.Router
	var lightCandidates []providers.FallbackCandidate
	var lightProvider providers.LLMProvider
	if rc := defaults.Routing; rc != nil && rc.Enabled && rc.LightModel != "" {
		resolved := resolveModelCandidates(cfg, defaults.Provider, rc.LightModel, nil)
		if len(resolved) > 0 {
			lightModelCfg, err := resolvedModelConfig(cfg, rc.LightModel, workspace)
			if err != nil {
				logger.WarnCF("agent", "Routing light model config invalid; routing disabled",
					map[string]any{"light_model": rc.LightModel, "agent_id": agentID, "error": err.Error()})
			} else {
				lp, _, err := providers.CreateProviderFromConfig(lightModelCfg)
				if err != nil {
					logger.WarnCF("agent", "Routing light model provider init failed; routing disabled",
						map[string]any{"light_model": rc.LightModel, "agent_id": agentID, "error": err.Error()})
				} else {
					router = routing.New(routing.RouterConfig{
						LightModel: rc.LightModel,
						Threshold:  rc.Threshold,
					})
					lightCandidates = resolved
					lightProvider = lp
					populateCandidateProvidersFromNames(cfg, workspace, []string{rc.LightModel}, candidateProviders)
				}
			}
		} else {
			logger.WarnCF("agent", "Routing light model not found; routing disabled",
				map[string]any{"light_model": rc.LightModel, "agent_id": agentID})
		}
	}

	return &AgentInstance{
		snapshotStore:             snapshotStore,
		financialCollector:        financialCollector,
		ID:                        agentID,
		Name:                      agentName,
		Model:                     model,
		Fallbacks:                 fallbacks,
		Workspace:                 workspace,
		MaxIterations:             maxIter,
		MaxTokens:                 maxTokens,
		Temperature:               temperature,
		ThinkingLevel:             thinkingLevel,
		ContextWindow:             contextWindow,
		SummarizeMessageThreshold: summarizeMessageThreshold,
		SummarizeTokenPercent:     summarizeTokenPercent,
		Provider:                  provider,
		Sessions:                  sessions,
		ContextBuilder:            contextBuilder,
		Tools:                     toolsRegistry,
		Subagents:                 subagents,
		SkillsFilter:              skillsFilter,
		MCPServerAllowlist:        agentMCPServerAllowlist,
		Candidates:                candidates,
		Router:                    router,
		LightCandidates:           lightCandidates,
		LightProvider:             lightProvider,
		CandidateProviders:        candidateProviders,
		FollowUpNudge:             defaults.FollowUpNudge,
	}
}

// populateCandidateProvidersFromNames resolves each model name (alias or
// "provider/model") via resolvedModelConfig and creates a dedicated LLMProvider
// for it. This reuses the canonical config resolution path (GetModelConfig) so
// alias handling and load-balancing stay consistent with the rest of the codebase.
func populateCandidateProvidersFromNames(
	cfg *config.Config,
	workspace string,
	names []string,
	out map[string]providers.LLMProvider,
) {
	if cfg == nil || len(names) == 0 {
		return
	}
	for _, name := range names {
		mc, err := resolvedModelConfig(cfg, strings.TrimSpace(name), workspace)
		if err != nil {
			logger.WarnCF("agent",
				"fallback provider: no model_list entry found; will inherit primary provider credentials",
				map[string]any{"name": name, "error": err.Error()})
			continue
		}
		protocol, modelID := providers.ExtractProtocol(strings.TrimSpace(mc.Model))
		key := providers.ModelKey(providers.NormalizeProvider(protocol), modelID)
		if _, exists := out[key]; exists {
			continue
		}
		p, _, err := providers.CreateProviderFromConfig(mc)
		if err != nil {
			logger.WarnCF("agent", "fallback provider: failed to create provider",
				map[string]any{"model": mc.Model, "error": err.Error()})
			continue
		}
		out[key] = p
	}
}

// AgentWorkspace is the workspace directory an agent's tools are built on, by the same
// rule the agent registry uses. The sandbox lock checks every one of them.
func AgentWorkspace(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	return resolveAgentWorkspace(agentCfg, defaults)
}

// resolveAgentWorkspace determines the workspace directory for an agent.
func resolveAgentWorkspace(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	if agentCfg != nil && strings.TrimSpace(agentCfg.Workspace) != "" {
		return expandHome(strings.TrimSpace(agentCfg.Workspace))
	}
	// Use the configured default workspace (respects KHUNQUANT_HOME)
	if agentCfg == nil || agentCfg.Default || agentCfg.ID == "" || routing.NormalizeAgentID(agentCfg.ID) == "main" {
		return expandHome(defaults.Workspace)
	}
	// For named agents without explicit workspace, use default workspace with agent ID suffix
	id := routing.NormalizeAgentID(agentCfg.ID)
	return filepath.Join(expandHome(defaults.Workspace), "..", "workspace-"+id)
}

// resolveContextSizing returns the output limit requested from the provider
// (also reserved out of the window) and the context window, for the model the
// agent runs. The model_list entry wins, then agents.defaults, then the
// built-in fallbacks: 8192 output tokens and a window of four times that.
//
// The 4x window is a guess for a model nothing is known about, not a fact: it
// is only the fallback when neither the model entry nor agents.defaults sets
// context_window. Nothing here asks a server for its context length, so
// startup never depends on the network; set context_window on the model_list
// entry when the model's real window differs.
func resolveContextSizing(defaults *config.AgentDefaults, mc *config.ModelConfig) (maxTokens, contextWindow int) {
	switch {
	case mc != nil && mc.MaxTokens > 0:
		maxTokens = mc.MaxTokens
	case defaults.MaxTokens > 0:
		maxTokens = defaults.MaxTokens
	default:
		maxTokens = 8192
	}
	switch {
	case mc != nil && mc.ContextWindow > 0:
		contextWindow = mc.ContextWindow
	case defaults.ContextWindow > 0:
		contextWindow = defaults.ContextWindow
	default:
		contextWindow = maxTokens * 4
	}
	return maxTokens, contextWindow
}

// resolveAgentModel resolves the primary model for an agent.
func resolveAgentModel(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) string {
	if agentCfg != nil && agentCfg.Model != nil && strings.TrimSpace(agentCfg.Model.Primary) != "" {
		return strings.TrimSpace(agentCfg.Model.Primary)
	}
	return defaults.GetModelName()
}

// resolvedDefaultModel is the recorded entry, when this agent runs the default
// model and the record is still the one of that name.
func resolvedDefaultModel(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) *config.ResolvedModel {
	if agentCfg != nil && agentCfg.Model != nil && strings.TrimSpace(agentCfg.Model.Primary) != "" {
		return nil
	}
	if r := defaults.Resolved; r != nil && r.Name == defaults.GetModelName() {
		return r
	}
	return nil
}

// resolveAgentFallbacks resolves the fallback models for an agent.
func resolveAgentFallbacks(agentCfg *config.AgentConfig, defaults *config.AgentDefaults) []string {
	if agentCfg != nil && agentCfg.Model != nil && agentCfg.Model.Fallbacks != nil {
		return agentCfg.Model.Fallbacks
	}
	return defaults.ModelFallbacks
}

// AllowsMCPServer checks if an MCP server is allowed by the agent's allowlist.
// If the allowlist is nil (no explicit configuration), all servers are allowed.
func (a *AgentInstance) AllowsMCPServer(serverName string) bool {
	if a == nil || a.MCPServerAllowlist == nil {
		return true
	}
	_, ok := a.MCPServerAllowlist[strings.ToLower(strings.TrimSpace(serverName))]
	return ok
}

// compilePatterns compiles allow_read_paths / allow_write_paths entries.
//
// L-2: patterns are matched with MatchString, which finds a match anywhere in
// the path. An entry written as a directory - "/home/me/data" - therefore also
// allowed "/tmp/x/home/me/data/..." and any other path containing it. Each
// entry is now anchored at the start. That can only narrow what an entry
// matches: ".*\.csv$" keeps its meaning, and an entry that relied on matching
// mid-path stops matching (fail closed) with a warning naming it.
func compilePatterns(patterns []string) []*regexp.Regexp {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		if !strings.HasPrefix(p, "^") {
			logger.WarnCF("agent", "Anchoring allow-path pattern at the start of the path; "+
				"write it with a leading ^ to silence this",
				map[string]any{"pattern": p, "anchored": "^" + p})
			p = "^" + p
		}
		re, err := regexp.Compile(p)
		if err != nil {
			logger.WarnCF("agent", "Ignoring invalid allow-path pattern",
				map[string]any{"pattern": p, "error": err.Error()})
			continue
		}
		compiled = append(compiled, re)
	}
	return compiled
}

func buildAllowReadPatterns(cfg *config.Config) []*regexp.Regexp {
	var configured []string
	if cfg != nil {
		configured = cfg.Tools.AllowReadPaths
	}

	compiled := compilePatterns(configured)
	mediaDirPattern := regexp.MustCompile(mediaTempDirPattern())
	for _, pattern := range compiled {
		if pattern.String() == mediaDirPattern.String() {
			return compiled
		}
	}

	return append(compiled, mediaDirPattern)
}

// buildExecAllowPatterns returns the paths exec may reach outside the
// workspace.
//
// M-1: exec used to be handed the *read* allowlist. But exec is not a reader -
// it runs a shell, and a path it may touch is a path it may write:
// allow_read_paths granted "> /that/path/file" just as surely as "cat". A
// configuration that reads as read-only was therefore read-write in practice,
// which is the opposite of what the setting looks like it does.
//
// It gets the write allowlist instead, which is the honest reading of "a path
// this agent may modify", plus the media temp directory that exec-based media
// processing (ffmpeg and friends) writes into.
func buildExecAllowPatterns(cfg *config.Config) []*regexp.Regexp {
	var configured []string
	if cfg != nil {
		configured = cfg.Tools.AllowWritePaths
	}

	compiled := compilePatterns(configured)
	mediaDirPattern := regexp.MustCompile(mediaTempDirPattern())
	for _, pattern := range compiled {
		if pattern.String() == mediaDirPattern.String() {
			return compiled
		}
	}

	return append(compiled, mediaDirPattern)
}

func mediaTempDirPattern() string {
	sep := regexp.QuoteMeta(string(os.PathSeparator))
	return "^" + regexp.QuoteMeta(filepath.Clean(media.TempDir())) + "(?:" + sep + "|$)"
}

// Close releases resources held by the agent's session store and snapshot store.
func (a *AgentInstance) Close() error {
	// Background/PTY exec sessions belong to this instance's ExecTool; kill
	// them so an agent teardown never leaves orphaned shells behind.
	if a.Tools != nil {
		if t, ok := a.Tools.Get("exec"); ok {
			if s, ok := t.(interface{ Shutdown() }); ok {
				s.Shutdown()
			}
		}
	}
	if a.snapshotStore != nil {
		a.snapshotStore.Close()
	}
	if a.financialCollector != nil {
		a.financialCollector.Close()
	}
	if a.Sessions != nil {
		return a.Sessions.Close()
	}
	return nil
}

// initSessionStore creates the session persistence backend.
// It uses the JSONL store by default and auto-migrates legacy JSON sessions.
// Falls back to SessionManager if the JSONL store cannot be initialized or
// if migration fails (which indicates the store cannot write reliably).
func initSessionStore(dir string) session.SessionStore {
	store, err := memory.NewJSONLStore(dir)
	if err != nil {
		logger.WarnCF("agent", "Memory JSONL store init failed; falling back to json sessions",
			map[string]any{"error": err.Error()})
		return session.NewSessionManager(dir)
	}

	if n, merr := memory.MigrateFromJSON(context.Background(), dir, store); merr != nil {
		// Migration failure means the store could not write data.
		// Fall back to SessionManager to avoid a split state where
		// some sessions are in JSONL and others remain in JSON.
		logger.WarnCF("agent", "Memory migration failed; falling back to json sessions",
			map[string]any{"error": merr.Error()})
		store.Close()
		return session.NewSessionManager(dir)
	} else if n > 0 {
		logger.InfoCF("agent", "Memory migrated to JSONL", map[string]any{"sessions_migrated": n})
	}

	return session.NewJSONLBackend(store)
}

func expandHome(path string) string {
	if path == "" {
		return path
	}
	if path[0] == '~' {
		home, _ := os.UserHomeDir()
		if len(path) > 1 && path[1] == '/' {
			return home + path[1:]
		}
		return home
	}
	return path
}
