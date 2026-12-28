package gateway

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cryptoquantumwave/khunquant/cmd/khunquant/internal"
	"github.com/cryptoquantumwave/khunquant/pkg/agent"
	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/bus"
	"github.com/cryptoquantumwave/khunquant/pkg/channels"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/dingtalk"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/discord"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/feishu"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/irc"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/line"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/maixcam"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/matrix"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/onebot"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/pico"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/qq"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/simchat"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/slack"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/teams_webhook"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/telegram"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/wecom"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/whatsapp"
	_ "github.com/cryptoquantumwave/khunquant/pkg/channels/whatsapp_native"
	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/cron"
	"github.com/cryptoquantumwave/khunquant/pkg/dca"
	"github.com/cryptoquantumwave/khunquant/pkg/debugtap"
	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/devices"
	"github.com/cryptoquantumwave/khunquant/pkg/devmcp"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/binance"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/binanceth"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/bitkub"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/okx"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/settrade"
	_ "github.com/cryptoquantumwave/khunquant/pkg/exchanges/webull"
	"github.com/cryptoquantumwave/khunquant/pkg/health"
	"github.com/cryptoquantumwave/khunquant/pkg/heartbeat"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/media"
	"github.com/cryptoquantumwave/khunquant/pkg/notify"
	"github.com/cryptoquantumwave/khunquant/pkg/pid"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/lab"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/simclock"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/wording"
)

// Timeout constants for service operations
const (
	serviceRestartTimeout   = 30 * time.Second
	serviceShutdownTimeout  = 30 * time.Second
	providerReloadTimeout   = 30 * time.Second
	gracefulShutdownTimeout = 15 * time.Second
)

// gatewayServices holds references to all running services
type gatewayServices struct {
	CronService      *cron.CronService
	HeartbeatService *heartbeat.HeartbeatService
	MediaStore       media.MediaStore
	ChannelManager   *channels.Manager
	DeviceService    *devices.Service
	NotifyService    *notify.Service                    // nil when proactive is off or the service could not be built; nil means delivery is disabled
	copies           *sentCopies                        // sharedResources.copies, attached to NotifyService while that runs
	Attention        *attention.Outbox                  // nil when attention mode is off or the database is unavailable; submit candidates here
	attentionRun     *attentionRunner                   // the outbox's Run loop; nil unless attention is live and can deliver
	Perception       *perceptionRuntime                 // the sources, manager and engine; nil unless perception is on and the outbox exists
	Alerts           *alertRuntime                      // the route from the alert tools to the trigger registry, and the migration of the cron alerts
	perceptionLive   *atomic.Pointer[perceptionRuntime] // what the stats route reads; set once per generation, before the routes
	journalLive      *atomic.Pointer[journalRuntime]    // the workflow engine, nil until a definition is registered; what the stats route reads and stopServices stops
	Cognition        *cognitionRuntime                  // the turn scheduler; nil unless cognition is effectively on and the shared database opened
	Control          *controlRuntime                    // the kill flag and the control-command dispatcher (control_wiring.go); built on every generation
	Policy           *policyRuntime                     // the policy engine's shadow record (policy_wiring.go); nil unless proactive is on and proactive.policy.mode is shadow or live
	Reflection       *reflectionRuntime                 // the nightly reflection loop; nil unless it is effectively on and everything it reads runs
	Feedback         *feedbackRuntime                   // the owner-response recorder; nil unless proactive.learning is effectively on
	Approval         *approvalRuntime                   // order approvals (pkg/approval); nil unless approvals are effectively on and the workflow engine runs
	DNFlow           *dnFlowRuntime                     // dn.open / dn.recover dependencies; nil unless the delta-neutral tools are on
	DCAFlow          *dcaFlowRuntime                    // dca.execute dependencies and the mandate sync; nil unless mandates are on
	HealthServer     *health.Server
	DNStore          *deltaneutral.Store             // nil when the store could not be opened; handed to the cron API
	DebugTap         *debugtap.Store                 // non-nil only while dev-mcp is enabled
	lab              *lab.Lab                        // the process-lifetime lab; non-nil only when locked (set from sharedResources)
	labReady         func() bool                     // sharedResources.labReady for /api/sandbox/status; nil unless locked
	labSetup         *labSetup                       // what the lab's setup shortcuts read of this generation; set by registerSandboxLab before it is published
	SandboxServer    *sandbox.Server                 // non-nil only while sandbox is enabled
	SandboxToken     string                          // bearer token for sandbox API
	SimulatorReseter interface{ ResetState() error } // non-nil when sandbox is enabled; wraps StateManager for reset-state endpoint
	LossGuard        *lossGuardSampler               // non-nil only while daily_loss_limit_usd > 0
}

// sandboxStateReseter wraps StateManager and Store to implement the ResetState interface.
type sandboxStateReseter struct {
	sm    *sandbox.StateManager
	store *sandbox.Store
	after func() // a locked lab saves its world once the reset is done
}

func (s *sandboxStateReseter) ResetState() error {
	// Reset all venues that have fixtures or state
	venues := s.store.Venues()
	for _, venue := range venues {
		if err := s.sm.Reset(venue); err != nil {
			logger.WarnCF("sandbox", fmt.Sprintf("failed to reset venue %s", venue), map[string]any{"error": err.Error()})
			// Continue resetting other venues even if one fails
		}
	}
	if s.after != nil {
		s.after()
	}
	return nil
}

func gatewayCmd(debug, locked bool) error {
	if debug {
		logger.SetLevel(logger.DEBUG)
		fmt.Println("🔍 Debug mode enabled")
	}

	// The lock is process state, decided here before the config is read, so the
	// config can neither request it nor undo it.
	var lk sandbox.LockOptions
	if lockRequested(locked) {
		var err error
		if lk, err = lockOptionsFromEnv(); err != nil {
			return err
		}
		if err = armSandboxLock(lk); err != nil {
			return err
		}
	}
	isLocked := sandbox.Locked()

	configPath := internal.GetConfigPath()
	cfg, err := internal.LoadConfig()
	if err != nil {
		return fmt.Errorf("error loading config: %w", err)
	}
	if isLocked {
		if err := enforceLockedConfig(cfg, lk); err != nil {
			return lockFatal(err)
		}
	}

	// Arm sandbox state immediately after config load, before any exchange clients
	// can be constructed. This prevents a window where enabled config but GlobalState()
	// says disabled, allowing real orders through. With empty baseURL, transports error
	// loudly instead of passing through.
	if cfg.Debug.Sandbox.Enabled {
		sandbox.SetGlobalState(true, "")
		logger.Debugf("sandbox: state armed (enabled, baseURL empty)")
	}

	provider, modelID, err := providers.CreateProvider(cfg)
	if err != nil {
		err = fmt.Errorf("error creating provider: %w", err)
		if isLocked {
			return lockFatal(err)
		}
		return err
	}

	// Use the resolved model ID from provider creation
	if modelID != "" {
		cfg.Agents.Defaults.ModelName = modelID
	}

	msgBus := bus.NewMessageBus()
	agentLoop := agent.NewAgentLoop(cfg, msgBus, provider)

	// Long-lived resources: built once here, shared by every service generation,
	// closed only when the gateway shuts down (never on reload).
	shared := newSharedResources()
	defer func() {
		if err := shared.Close(); err != nil {
			logger.Warn(fmt.Sprintf("Closing shared gateway resources: %v", err))
		}
	}()

	// Locked: the sandbox server, store and simulator are built here, once, and
	// kept until the process ends. A reload never rebuilds them.
	if isLocked {
		l, err := buildLab(cfg, lk)
		if err != nil {
			return lockFatal(fmt.Errorf("building the sandbox lab: %w", err))
		}
		shared.lab = l
		shared.add("sandbox lab", l)
		if err := registerLabGroups(l, shared, cfg); err != nil {
			return lockFatal(fmt.Errorf("registering the lab groups: %w", err))
		}
	}

	// Every process-global time hook reads the final shared clock: the lab's under the
	// lock, the wall clock otherwise. Never per generation.
	bindProcessClock(shared.clk())
	agentLoop.SetClock(simclock.NowFunc(shared.clk())) // the prompt shows gateway time

	// Print agent startup info
	fmt.Println("\n📦 Agent Status:")
	startupInfo := agentLoop.GetStartupInfo()
	toolsInfo := startupInfo["tools"].(map[string]any)
	skillsInfo := startupInfo["skills"].(map[string]any)
	toolNames, _ := toolsInfo["names"].([]string)
	fmt.Printf("  • Tools: %d loaded (%s)\n", toolsInfo["count"], strings.Join(toolNames, ", "))
	fmt.Printf("  • Skills: %d/%d available\n",
		skillsInfo["available"],
		skillsInfo["total"])

	// Log to file as well
	logger.InfoCF("agent", "Agent initialized",
		map[string]any{
			"tools_count":      toolsInfo["count"],
			"tools":            toolNames,
			"skills_total":     skillsInfo["total"],
			"skills_available": skillsInfo["available"],
		})

	// Claim the PID file before starting services. WritePidFile records
	// os.Getpid(), so it has to run here in the gateway process rather than in
	// the launcher that spawned it, and it refuses to write when a live gateway
	// already holds the file. That refusal is the point: without it a launcher
	// restart forgets the running gateway (it is tracked only by an in-memory
	// *exec.Cmd) and happily starts a second one on the same port.
	home := config.HomeDir()
	if _, err := pid.WritePidFile(home, cfg.Gateway.Host, cfg.Gateway.Port); err != nil {
		return fmt.Errorf("refusing to start: %w", err)
	}
	defer pid.RemovePidFileIfPID(home, os.Getpid())

	// Startup-only: reload does not re-run this. A reload that adds an account with
	// no explicit permissions therefore goes unwarned until the next start (known gap).
	warnOpenPermissions(cfg)
	armWebOwner(configPath, cfg)

	// Setup and start all services
	services, err := buildServices(context.Background(), assemblyDeps{
		Cfg:       cfg,
		AgentLoop: agentLoop,
		Bus:       msgBus,
		State:     agentLoop.State(),
		Shared:    shared,
	})
	if err != nil {
		if isLocked {
			return lockFatal(err)
		}
		return err
	}

	fmt.Printf("✓ Gateway started on %s:%d\n", cfg.Gateway.Host, cfg.Gateway.Port)
	fmt.Println("Press Ctrl+C to stop")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go agentLoop.Run(ctx)

	// Setup config file watcher for hot reload
	configReloadChan, stopWatch := setupConfigWatcherPolling(configPath, debug)
	defer stopWatch()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, shutdownSignals(isLocked)...)

	// The one place a locked instance says it is ready: services are up (first
	// generation published), the agent loop runs, the config watcher has its baseline and
	// the shutdown signals are handled. /health comes up earlier, inside buildServices.
	// Latched: a reload never takes it back.
	if isLocked {
		shared.labReady.Store(true)
	}

	// Main event loop - wait for signals or config changes
	for {
		select {
		case <-sigChan:
			logger.Info("Shutting down...")
			shutdownGateway(services, agentLoop, provider, true)
			return nil

		case newCfg := <-configReloadChan:
			err := handleConfigReload(ctx, agentLoop, newCfg, &provider, services, shared, msgBus)
			if err != nil {
				logger.Errorf("Config reload failed: %v", err)
				// Locked: a reload that fails leaves nothing trustworthy, so stop
				// loudly (exit 3) instead of carrying on.
				if isLocked {
					shutdownGateway(services, agentLoop, provider, true)
					return lockFatal(err)
				}
			}
		}
	}
}

// shutdownSignals stop the gateway gracefully. A locked instance is also stopped by
// SIGTERM (`sandbox down`, the supervisor); an unlocked gateway still handles only Ctrl+C.
func shutdownSignals(locked bool) []os.Signal {
	if locked {
		return []os.Signal{os.Interrupt, syscall.SIGTERM}
	}
	return []os.Signal{os.Interrupt}
}

// shutdownGateway performs a complete gateway shutdown
func shutdownGateway(
	services *gatewayServices,
	agentLoop *agent.AgentLoop,
	provider providers.LLMProvider,
	fullShutdown bool,
) {
	if cp, ok := provider.(providers.StatefulProvider); ok && fullShutdown {
		cp.Close()
	}

	stopServices(services, gracefulShutdownTimeout)

	// Stop sandbox server after all services are stopped
	if services.SandboxServer != nil {
		services.SandboxServer.Stop()
		// Explicitly clear global state on disable
		sandbox.SetGlobalState(false, "")
		logger.Debugf("sandbox: stopped and state cleared")
	}

	agentLoop.Stop()
	agentLoop.Close()

	logger.Info("✓ Gateway stopped")
}

// syncSandboxForReload brings the sandbox server and the sandbox state in line with the
// reloaded config, before the services are rebuilt. The state follows the config, not the
// server: with the sandbox on it is armed (and buildServices starts the next server), with
// the sandbox off it is off, whether or not a server was running. A server that failed to
// start on an earlier reload leaves no server and an armed state; switching the sandbox
// off in the config must then disarm it, or every exchange call keeps failing with
// "sandbox: enabled but server not started" until the process restarts.
func syncSandboxForReload(services *gatewayServices, isEnabled, locked bool) {
	wasEnabled := services.SandboxServer != nil
	switch {
	case locked:
		logger.Debugf("sandbox: locked, server kept across the reload")
	case !isEnabled:
		// Disable: stop the server, if there is one, and clear the state either way.
		if wasEnabled {
			logger.Info("  Disabling sandbox...")
			services.SandboxServer.Stop()
			services.SandboxServer = nil
			services.SandboxToken = ""
		}
		sandbox.SetGlobalState(false, "")
		logger.Debugf("sandbox: disabled and state cleared")
	case !wasEnabled:
		// Enable: arm state (already done by config reload watcher, but arm again)
		// and prepare to start server in buildServices
		logger.Info("  Enabling sandbox...")
		sandbox.SetGlobalState(true, "")
		logger.Debugf("sandbox: state armed for restart")
	default:
		// Sandbox stays enabled: stop the old server so a fresh one can start in
		// buildServices, and keep the state armed in between (enabled, no server), as at
		// start-up. Switching it off here let a tool call during the reload reach the real
		// venue, and let an exchange client built then keep real URLs in the cache.
		logger.Info("  Reloading sandbox configuration...")
		stopSandboxForRestart(services)
		logger.Debugf("sandbox: old server stopped, state stays armed, will restart with new config")
	}
}

// stopSandboxForRestart stops the sandbox server of a reload that keeps the sandbox on and
// leaves the sandbox state armed with no server until buildServices starts the next one.
func stopSandboxForRestart(services *gatewayServices) {
	_ = services.SandboxServer.StopForRestart()
	services.SandboxServer = nil
	services.SandboxToken = ""
}

// handleConfigReload handles config file reload by stopping all services,
// reloading the provider and config, and restarting services with the new config.
func handleConfigReload(
	ctx context.Context,
	al *agent.AgentLoop,
	newCfg *config.Config,
	providerRef *providers.LLMProvider,
	services *gatewayServices,
	shared *sharedResources,
	msgBus *bus.MessageBus,
) (err error) {
	if shared != nil {
		shared.reloading.Add(1)
		defer shared.reloading.Add(-1)
	}
	logger.Info("🔄 Config file changed, reloading...")

	// Locked: force the invariants onto the new config before anything stops, so a
	// config that breaks them is refused with the running services untouched. The
	// recovery paths below reuse al.GetConfig(), which was enforced when adopted.
	locked := sandbox.Locked()
	if locked {
		defer journalConfigReload(shared, &err) // the scenario runner waits for this entry
		lk, _ := sandbox.LockInfo()
		if err := enforceLockedConfig(newCfg, lk); err != nil {
			return fmt.Errorf("config refused under the sandbox lock: %w", err)
		}
	}

	// Read now: the steps below stop, start and disarm the sandbox.
	sandboxOn, _ := sandbox.GlobalState()
	sandboxed := locked || sandboxOn || services.SandboxServer != nil ||
		al.GetConfig().Debug.Sandbox.Enabled || newCfg.Debug.Sandbox.Enabled

	newModel := newCfg.Agents.Defaults.ModelName
	if newModel == "" {
		newModel = newCfg.Agents.Defaults.Model
	}

	logger.Infof(" New model is '%s', recreating provider...", newModel)

	// A turn the stop cuts says so in its chat once the channels are back, on every path
	// out of here.
	al.HoldReloadMessages()
	defer al.ReleaseReloadMessages()
	if services.Cognition != nil {
		services.Cognition.why = agent.ErrSettingsReload
	}

	// Stop all services before reloading
	logger.Info("  Stopping all services...")
	shared.retireLabGeneration()
	stopServices(services, serviceShutdownTimeout)

	// Create new provider from updated config first to ensure validity
	// This will use the correct API key and settings from newCfg.ModelList
	newProvider, newModelID, err := createProvider(newCfg)
	if err != nil {
		logger.Errorf("  ⚠ Error creating new provider: %v", err)
		logger.Warn("  Attempting to restart services with old provider and config...")
		// Try to restart services with old configuration
		restartErr := reloadServices(al, services, shared, msgBus)
		// The rebuild may have started the sandbox on another port.
		reloadExchangeClients(al.GetConfig(), sandboxed)
		if restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error creating new provider: %w", err)
	}

	if newModelID != "" {
		newCfg.Agents.Defaults.ModelName = newModelID
	}

	// Use the atomic reload method on AgentLoop to safely swap provider and config.
	// This handles locking internally to prevent races with in-flight LLM calls
	// and concurrent reads of registry/config while the swap occurs.
	reloadCtx, reloadCancel := context.WithTimeout(context.Background(), providerReloadTimeout)
	defer reloadCancel()

	if err := al.ReloadProviderAndConfig(reloadCtx, newProvider, newCfg); err != nil {
		logger.Errorf("  ⚠ Error reloading agent loop: %v", err)
		// Close the newly created provider since it wasn't adopted
		if cp, ok := newProvider.(providers.StatefulProvider); ok {
			cp.Close()
		}
		logger.Warn("  Attempting to restart services with old provider and config...")
		restartErr := reloadServices(al, services, shared, msgBus)
		// The rebuild may have started the sandbox on another port.
		reloadExchangeClients(al.GetConfig(), sandboxed)
		if restartErr != nil {
			logger.Errorf("  ⚠ Failed to restart services: %v", restartErr)
		}
		return fmt.Errorf("error reloading agent loop: %w", err)
	}

	// Update local provider reference only after successful atomic reload
	*providerRef = newProvider

	// Handle sandbox enable/disable toggle. Locked, the sandbox server is
	// process-lifetime: it is never stopped, disabled or rebuilt here.
	syncSandboxForReload(services, newCfg.Debug.Sandbox.Enabled, locked)

	// Drop the cached exchange clients that the new config would build differently, so
	// edited credentials, regions and proxies take effect with the reload instead of
	// only after a restart; with the sandbox involved drop them all, as it restarts on
	// another port. It goes after the sandbox has been stopped or disarmed: from here
	// until the next server starts, a client build fails closed (armed, no URL), so
	// nothing built from the previous endpoint can enter the caches again. Both caches
	// are covered: the broker's (market, order and futures tools, perception) and
	// exchanges' (snapshots, balances). A caller that already holds a client keeps
	// using it to the end of its call.
	reloadExchangeClients(newCfg, sandboxed)

	// Restart all services with new config
	logger.Info("  Restarting all services with new configuration...")
	if err := reloadServices(al, services, shared, msgBus); err != nil {
		logger.Errorf("  ⚠ Error restarting services: %v", err)
		return fmt.Errorf("error restarting services: %w", err)
	}

	logger.Info("  ✓ Provider, configuration, and services reloaded successfully (thread-safe)")
	return nil
}

// startAndRegisterSandbox initializes and starts the sandbox server, then registers
// its API endpoints on mux. Called only from registerGatewayRoutes: after the mux
// is set up and before channels start.
func startAndRegisterSandbox(mux handleMux, cfg *config.Config, services *gatewayServices) error {
	// Under the lock the server was built once at start and lives as long as the
	// process: nothing here may stop, rebuild, persist or print.
	if sandbox.Locked() {
		return registerLockedSandbox(mux, services, services.lab)
	}

	// Stop any server left over from a previous start. handleConfigReload's
	// recovery paths call reloadServices directly when the new provider or the
	// agent loop fails to load, bypassing the enable/disable toggle that would
	// otherwise stop the old server — without this, every failed reload strands
	// another listener for the lifetime of the process.
	// The sandbox is on in cfg, so the state stays armed until the new server starts: if
	// anything below fails, exchange traffic fails closed instead of passing through.
	if services.SandboxServer != nil {
		_ = services.SandboxServer.StopForRestart()
		services.SandboxServer = nil
		services.SimulatorReseter = nil
	}

	// Resolve fixtures directory
	fixturesDir := sandbox.ResolveFixturesDir(cfg)

	// Create store and load fixtures
	store := sandbox.NewStore()
	if err := store.Load(fixturesDir); err != nil {
		return fmt.Errorf("load fixtures: %w", err)
	}

	// A missing or empty fixtures directory is not an error (Store.Load treats it
	// as "nothing to serve"), but it leaves the simulator with no markets, mark
	// prices or balances, so every request fails at runtime. Say so up front
	// instead of printing the "sandbox enabled" banner and failing later.
	if len(store.Venues()) == 0 {
		logger.WarnCF("sandbox",
			"No fixtures found; the simulator has no markets or balances and every exchange call will fail",
			map[string]any{"fixtures_dir": fixturesDir})
	}

	// Create and start server
	srv := sandbox.NewServer(store)
	srv.AvoidPort(cfg.Gateway.Port) // the shared HTTP server binds it later
	if err := srv.Start(context.Background()); err != nil {
		return fmt.Errorf("start server: %w", err)
	}

	// Create stateful simulator and wire it into the server.
	// The simulator will be consulted before the fixture store for write endpoints.
	stateManager := sandbox.NewStateManager()

	// Seed markets (contractSize and minAmount are needed for order validation),
	// mark prices and balances so the simulator can handle order requests.
	sandbox.SeedDevDefaults(store, stateManager)

	sim := sandbox.NewStatefulSimulator(stateManager)
	srv.SetResponder(sim)

	// Store references
	services.SandboxServer = srv
	services.SimulatorReseter = &sandboxStateReseter{sm: stateManager, store: store}
	sandbox.SetInstance(srv)

	// Generate or reuse bearer token for API access (persist in config like DevMCP)
	saved := true
	if cfg.Debug.Sandbox.Token == "" {
		cfg.Debug.Sandbox.Token = generateDevMCPToken()
		if err := config.SaveConfig(internal.GetConfigPath(), cfg); err != nil {
			saved = false
			logger.WarnCF("sandbox", "Failed to persist sandbox token to config", map[string]any{"err": err.Error()})
		}
	}
	services.SandboxToken = cfg.Debug.Sandbox.Token

	// Register API routes (pass store separately since Server doesn't expose it)
	mountSandboxAPI(mux, services, store, fixturesDir)

	baseURL := srv.BaseURL()
	fmt.Printf("🏜️  Sandbox: %s\n   Token:    %s\n", baseURL, tokenPlace("debug.sandbox.token", "KQ_SANDBOX_TOKEN", saved))
	logger.WarnCF("sandbox",
		fmt.Sprintf("Developer sandbox mode enabled at %s — disable in production", baseURL),
		nil)

	return nil
}

// setupConfigWatcherPolling sets up a simple polling-based config file watcher
// Returns a channel for config updates and a stop function
func setupConfigWatcherPolling(configPath string, debug bool) (chan *config.Config, func()) {
	return watchConfigFile(configPath, debug, 2*time.Second, 500*time.Millisecond, config.LoadConfig)
}

// watchConfigFile polls configPath every poll. The channel holds one config at most,
// and always the newest valid one that was seen.
func watchConfigFile(
	configPath string,
	debug bool,
	poll, debounce time.Duration,
	load func(string) (*config.Config, error),
) (chan *config.Config, func()) {
	configChan := make(chan *config.Config, 1)
	stop := make(chan struct{})
	var wg sync.WaitGroup

	// The baseline is taken here, before the goroutine starts: a write made right after
	// this returns must be seen as a change, not become the baseline.
	lastModTime := getFileModTime(configPath)
	lastSize := getFileSize(configPath)

	wg.Add(1)
	go func() {
		defer wg.Done()

		//simclock:wall the config file watcher polls in wall time
		ticker := time.NewTicker(poll)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				// Check if file changed (modification time or size changed)
				if getFileModTime(configPath).Equal(lastModTime) && getFileSize(configPath) == lastSize {
					continue
				}
				if debug {
					logger.Debugf("🔍 Config file change detected")
				}

				// Debounce - wait a bit to ensure file write is complete
				select {
				//simclock:wall the config file watcher debounces in wall time
				case <-time.After(debounce):
				case <-stop:
					return
				}

				// The state is read after the debounce, so that a write made during it
				// is part of this load and is not loaded a second time.
				modTime := getFileModTime(configPath)
				size := getFileSize(configPath)

				// Validate and load new config
				newCfg, err := load(configPath)
				if err != nil {
					logger.Errorf("⚠ Error loading new config: %v", err)
					logger.Warn("  Using previous valid config")
					continue
				}

				// Validate the new config
				if err := newCfg.ValidateModelList(); err != nil {
					logger.Errorf("  ⚠ New config validation failed: %v", err)
					logger.Warn("  Using previous valid config")
					continue
				}

				// Written again while being loaded: what was read may be old or
				// partial, and the next tick loads the newer file.
				if !getFileModTime(configPath).Equal(modTime) || getFileSize(configPath) != size {
					continue
				}

				logger.Info("✓ Config file validated and loaded")

				// Update last known state
				lastModTime = modTime
				lastSize = size

				// Replace a config that the main loop has not taken yet. This
				// goroutine is the only sender, so the send cannot block.
				select {
				case <-configChan:
					logger.Info("  A newer config replaces the one waiting to be applied")
				default:
				}
				configChan <- newCfg

			case <-stop:
				return
			}
		}
	}()

	stopFunc := func() {
		close(stop)
		wg.Wait()
	}

	return configChan, stopFunc
}

// getFileModTime returns the modification time of a file, or zero time if file doesn't exist
func getFileModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// getFileSize returns the size of a file, or 0 if file doesn't exist
func getFileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// cronHooks are the late-bound hooks the gateway gives the tools setupCronTool
// registers. Both are optional: without them the tools behave as they always did.
type cronHooks struct {
	// Alerts routes the alert tools to the trigger registry, when one is live.
	Alerts tools.AlertTriggersFunc
	// DNSync asks for a (debounced) pass of the delta-neutral hand-over after a plan
	// tool changed a plan's cron job.
	DNSync tools.DNSyncFunc
	// Clock drives the cron service's schedule decisions and job loop; nil is the wall clock.
	Clock simclock.Clock
	// Thai says whether code-built notices are worded in Thai; nil is English.
	Thai func() bool
	// Copies writes what is sent to a chat into its session; nil does not.
	Copies *sentCopies
	// Desk says who writes a message and writes it; nil is the template for all.
	Desk *wording.Desk
}

func setupCronTool(
	agentLoop *agent.AgentLoop,
	msgBus *bus.MessageBus,
	workspace string,
	restrict bool,
	execTimeout time.Duration,
	cfg *config.Config,
	hooks ...cronHooks,
) (*cron.CronService, *deltaneutral.Store) {
	cronStorePath := filepath.Join(workspace, "cron", "jobs.json")

	// Create cron service
	cronService := cron.NewCronService(cronStorePath, nil)
	if len(hooks) > 0 && hooks[0].Clock != nil {
		cronService.SetClock(hooks[0].Clock)
	}
	cronService.SetOptions(cronOptionsFromConfig(cfg))
	notices := &systemNotices{}
	if len(hooks) > 0 {
		notices.desk, notices.thai, notices.copies = hooks[0].Desk, hooks[0].Thai, hooks[0].Copies
	}
	if msgBus != nil {
		notices.pub = msgBus
	}
	cronService.SetOnMissed(notices.missed)
	cronService.SetOnStarted(func(ctx context.Context) { notices.sendCeilingNotices(ctx, cronService) }) // once per job

	// Create and register CronTool if enabled
	var cronTool *tools.CronTool
	if cfg.Tools.IsToolEnabled("cron") {
		var err error
		cronTool, err = tools.NewCronTool(cronService, agentLoop, msgBus, workspace, restrict, execTimeout, cfg)
		if err != nil {
			logger.Fatalf("Critical error during CronTool initialization: %v", err)
		}

		if len(hooks) > 0 {
			cronTool.WithThai(hooks[0].Thai)
		}
		agentLoop.RegisterTool(cronTool)
	}

	// DCA store — opened unconditionally so the cron trigger gate works even when
	// individual DCA tools are disabled (e.g. legacy dca:* jobs still in jobs.json).
	var dcaStore *dca.Store
	if store, storeErr := dca.NewStore(workspace); storeErr != nil {
		logger.ErrorCF("gateway", "Failed to open DCA store; DCA cron gate and tools disabled",
			map[string]any{"error": storeErr.Error()})
	} else {
		store.SetClock(func() time.Time { return processNow() })
		dcaStore = store
	}

	// Delta-neutral store — opened unconditionally so the cron trigger gate works even when
	// individual DN tools are disabled (e.g. legacy dn:* jobs still in jobs.json).
	var dnStore *deltaneutral.Store
	if store, storeErr := deltaneutral.NewStore(workspace); storeErr != nil {
		logger.ErrorCF("gateway", "Failed to open delta-neutral store; DN cron gate and tools disabled",
			map[string]any{"error": storeErr.Error()})
	} else {
		dnStore = store
	}

	var h cronHooks
	if len(hooks) > 0 {
		h = hooks[0]
	}
	// triggersLive says, at the moment a job runs, whether the trigger registry is
	// live and so owns the alert families a promotion switched off.
	triggersLive := func() bool { return h.Alerts != nil && h.Alerts().Live() }

	alerts := &alertSender{bus: msgBus, desk: h.Desk, thai: h.Thai}

	// Set onJob handler — alert, DCA, and DN jobs are handled directly in code;
	// all other jobs are routed through the agent LLM via cronTool.
	// The ctx carries the per-run job timeout and is cancelled when the cron service
	// gives up waiting at stop; every handler uses it instead of context.Background().
	cronService.SetOnJobCtx(func(ctx context.Context, job *cron.CronJob) (string, error) {
		// The legacy handlers below stay for rollback; a job of a family the triggers
		// replaced that runs while they are live is said so (once per job per day).
		legacyJobs.check(job, triggersLive)
		if strings.HasPrefix(job.Name, tools.JobPrefixPriceAlert) {
			return handlePriceAlertJob(ctx, job, cfg, cronService, alerts)
		}
		if strings.HasPrefix(job.Name, tools.JobPrefixIndicatorAlert) {
			return handleIndicatorAlertJob(ctx, job, cfg, cronService, alerts)
		}
		if strings.HasPrefix(job.Name, tools.JobPrefixDCA) && dcaStore != nil {
			gate := dcaGateDeps{jobs: cronService, thai: h.Thai, silence: dcaSilences, copies: h.Copies, desk: h.Desk}
			if msgBus != nil {
				gate.pub = msgBus
			}
			res, err := handleDCAAutoJob(ctx, job, cfg, dcaStore, cronTool, gate)
			if msgBus != nil {
				notifyDCAJobNotPlanOwned(msgBus, h.Copies, h.Desk, job, err)
			}
			return res, err
		}
		if strings.HasPrefix(job.Name, tools.JobPrefixDeltaNeutral) && dnStore != nil {
			return handleDeltaNeutralMonitorJob(ctx, job, cfg, dnStore, cronTool, msgBus, dnAlertDeps{desk: h.Desk, thai: h.Thai, copies: h.Copies})
		}
		if cronTool != nil {
			return cronTool.ExecuteJob(ctx, job)
		}
		return "", fmt.Errorf("no executor configured for job %q", job.Name)
	})

	// Alert tools (Track D) — require cron service, registered after it is created.
	// The tools write to the trigger registry only while one is live (decided on every
	// call, see tools.AlertTriggers); otherwise they are the cron tools they always were.
	route := h.Alerts
	if cfg.Tools.IsToolEnabled("set_price_alert") {
		agentLoop.RegisterTool(tools.NewSetPriceAlertTool(cfg, cronService).WithTriggers(route))
	}
	if cfg.Tools.IsToolEnabled("set_indicator_alert") {
		agentLoop.RegisterTool(tools.NewSetIndicatorAlertTool(cfg, cronService).WithTriggers(route))
	}

	// DCA tools (Track E) — require cron service + the store opened above.
	dcaEnabled := cfg.Tools.IsToolEnabled("create_dca_plan") ||
		cfg.Tools.IsToolEnabled("list_dca_plans") ||
		cfg.Tools.IsToolEnabled("update_dca_plan") ||
		cfg.Tools.IsToolEnabled("delete_dca_plan") ||
		cfg.Tools.IsToolEnabled("execute_dca_order") ||
		cfg.Tools.IsToolEnabled("get_dca_history") ||
		cfg.Tools.IsToolEnabled("get_dca_summary")
	if dcaEnabled && dcaStore != nil {
		if cfg.Tools.IsToolEnabled("create_dca_plan") {
			create := tools.NewCreateDCAPlanTool(cfg, dcaStore, cronService)
			if msgBus != nil {
				create.WithPreview(msgBus, h.Thai)
			}
			agentLoop.RegisterTool(create)
		}
		if cfg.Tools.IsToolEnabled("list_dca_plans") {
			agentLoop.RegisterTool(tools.NewListDCAPlansTool(dcaStore))
		}
		if cfg.Tools.IsToolEnabled("update_dca_plan") {
			update := tools.NewUpdateDCAPlanTool(dcaStore, cronService)
			if msgBus != nil {
				update.WithPreview(msgBus, h.Thai)
			}
			agentLoop.RegisterTool(update)
		}
		if cfg.Tools.IsToolEnabled("delete_dca_plan") {
			agentLoop.RegisterTool(tools.NewDeleteDCAPlanTool(dcaStore, cronService))
		}
		if cfg.Tools.IsToolEnabled("execute_dca_order") {
			agentLoop.RegisterTool(tools.NewExecuteDCAOrderTool(cfg, dcaStore).WithCron(cronService))
		}
		if cfg.Tools.IsToolEnabled("get_dca_history") {
			agentLoop.RegisterTool(tools.NewGetDCAHistoryTool(dcaStore))
		}
		if cfg.Tools.IsToolEnabled("get_dca_summary") {
			agentLoop.RegisterTool(tools.NewGetDCASummaryTool(cfg, dcaStore))
		}
	}

	// Delta-neutral tools (Track F) — require cron service + the store opened above.
	if dnToolsEnabled(cfg) && dnStore != nil {
		if cfg.Tools.IsToolEnabled("create_delta_neutral_plan") {
			agentLoop.RegisterTool(tools.NewCreateDeltaNeutralPlanTool(cfg, dnStore, cronService).WithSync(h.DNSync))
		}
		if cfg.Tools.IsToolEnabled("list_delta_neutral_plans") {
			agentLoop.RegisterTool(tools.NewListDeltaNeutralPlansTool(dnStore))
		}
		if cfg.Tools.IsToolEnabled("get_delta_neutral_plan") {
			agentLoop.RegisterTool(tools.NewGetDeltaNeutralPlanTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("update_delta_neutral_plan") {
			agentLoop.RegisterTool(tools.NewUpdateDeltaNeutralPlanTool(cfg, dnStore, cronService).WithSync(h.DNSync))
		}
		if cfg.Tools.IsToolEnabled("delete_delta_neutral_plan") {
			agentLoop.RegisterTool(tools.NewDeleteDeltaNeutralPlanTool(dnStore, cronService).WithSync(h.DNSync))
		}
		if cfg.Tools.IsToolEnabled("get_delta_neutral_summary") {
			agentLoop.RegisterTool(tools.NewGetDeltaNeutralSummaryTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("get_delta_neutral_history") {
			agentLoop.RegisterTool(tools.NewGetDeltaNeutralHistoryTool(dnStore))
		}
		if cfg.Tools.IsToolEnabled("prepare_delta_neutral_plan") {
			agentLoop.RegisterTool(tools.NewPrepareDeltaNeutralPlanTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("open_delta_neutral_position") {
			agentLoop.RegisterTool(tools.NewOpenDeltaNeutralPositionTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("unwind_delta_neutral_position") {
			agentLoop.RegisterTool(tools.NewUnwindDeltaNeutralPositionTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("resize_delta_neutral_position") {
			agentLoop.RegisterTool(tools.NewResizeDeltaNeutralPositionTool(cfg, dnStore))
		}
		if cfg.Tools.IsToolEnabled("render_delta_neutral_yield_chart") {
			agentLoop.RegisterTool(tools.NewRenderDeltaNeutralYieldChartTool(dnStore))
		}
	}

	return cronService, dnStore
}

// registerDevMCP wires the read-only developer MCP server onto the shared
// gateway HTTP mux. Only called, from registerGatewayRoutes, when
// cfg.Debug.DevMCP.Enabled is true.
// Must be called after SetupHTTPServer has created the mux on ChannelManager.
// The mux is recreated on every reload, so the route is re-registered here each time.
func registerDevMCP(
	mux handleMux,
	cfg *config.Config,
	services *gatewayServices,
	shared *sharedResources,
	al *agent.AgentLoop,
) {
	// Under the sandbox lock the instance token is the bearer: nothing is generated,
	// saved to config or printed. Otherwise a token is auto-generated if not configured,
	// then persisted so the WebUI status endpoint and later restarts read the same one.
	token := cfg.Debug.DevMCP.Token
	saved := true
	lk, locked := sandbox.LockInfo()
	if locked {
		token = lk.Token
	} else if token == "" {
		token = generateDevMCPToken()
		cfg.Debug.DevMCP.Token = token
		if err := config.SaveConfig(internal.GetConfigPath(), cfg); err != nil {
			saved = false
			logger.WarnCF("devmcp", "Failed to persist dev-mcp token to config", map[string]any{"err": err.Error()})
		}
	}

	store := debugtap.NewStore(cfg.Debug.DevMCP.MaxLogEntries)
	services.DebugTap = store
	al.SetDebugTap(store)

	// Reuse the existing log buffer across reloads so history isn't lost.
	if shared.LogBuf == nil {
		shared.LogBuf = debugtap.NewLogBuffer(2000)
		logger.SetAdditionalWriter(shared.LogBuf)
	}

	handler := devmcp.NewHTTPHandler(devmcp.Deps{
		Loop:     al,
		DebugTap: store,
		LogBuf:   shared.LogBuf,
		Cfg:      cfg,
		Lab:      shared.lab,
	})

	prefix := cfg.Debug.DevMCP.PathPrefix
	endpoint := fmt.Sprintf("http://%s:%d%s", cfg.Gateway.Host, cfg.Gateway.Port, prefix)
	guarded := loopbackOnly(bearerTokenMiddleware(token, http.StripPrefix(prefix, handler)))

	mux.Handle(prefix, guarded)
	mux.Handle(prefix+"/", guarded)

	fmt.Printf("🔌 Dev MCP: %s\n", endpoint)
	if !locked {
		fmt.Printf("   Token:    %s\n", tokenPlace("debug.dev_mcp.token", "KQ_DEV_MCP_TOKEN", saved))
	}
	logger.WarnCF("devmcp",
		fmt.Sprintf("Developer MCP server enabled at %s — disable in production", endpoint),
		nil)
}

// teardownDevMCP cleans up dev-MCP state when the flag is turned off.
// It is a no-op when dev-MCP was never enabled (all fields are nil).
func teardownDevMCP(services *gatewayServices, shared *sharedResources, al *agent.AgentLoop) {
	if services.DebugTap != nil {
		al.SetDebugTap(nil)
		services.DebugTap = nil
	}
	if shared.LogBuf != nil {
		logger.SetAdditionalWriter(nil)
		shared.LogBuf = nil
	}
}
