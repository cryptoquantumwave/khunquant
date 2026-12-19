package gateway

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/engine"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// tapStage is the gateway's trigger stage that also keeps what it returned, so a test can
// see the candidates the registry produced without an attention outbox.
type tapStage struct {
	triggerStage
	mu   *sync.Mutex
	cand *[]proactive.Candidate
}

func (s tapStage) Evaluate(ctx context.Context, v engine.View, d engine.Diff) ([]proactive.Candidate, error) {
	cs, err := s.triggerStage.Evaluate(ctx, v, d)
	s.mu.Lock()
	*s.cand = append(*s.cand, cs...)
	s.mu.Unlock()
	return cs, err
}

// repoSandboxDir walks up to go.mod and returns workspace/sandbox, the shipped fixtures.
func repoSandboxDir(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(dir, "workspace", "sandbox")
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above the test directory")
		}
		dir = parent
	}
}

var closeTimeRE = regexp.MustCompile(`"closeTime"\s*:\s*\d+`)

// devSandboxWithFrozenTickers starts the developer sandbox exactly as an owner's gateway
// runs it (the bare simulator over the shipped fixtures, no market book, the wall clock)
// and arms the process to use it. Every 24h-ticker fixture then carries the closeTime
// the shipped file carries: a time that was "now" when the fixture was recorded. Here it
// is set to an hour ago, so the test does not depend on today's date.
func devSandboxWithFrozenTickers(t *testing.T, age time.Duration) {
	t.Helper()
	store := sandbox.NewStore()
	if err := store.Load(repoSandboxDir(t)); err != nil {
		t.Fatal(err)
	}
	if len(store.Venues()) == 0 {
		t.Fatal("no fixture venues loaded: the fixtures path is wrong")
	}
	frozen := fmt.Sprintf(`"closeTime":%d`, time.Now().Add(-age).UnixMilli())
	var patched int
	fx := store.GetFixtures("binance")
	for i := range fx {
		if strings.HasPrefix(fx[i].PathPrefix, "/api/v3/ticker/24hr") && len(fx[i].Response.Body) > 0 {
			fx[i].Response.Body = closeTimeRE.ReplaceAll(fx[i].Response.Body, []byte(frozen))
			patched++
		}
	}
	if patched == 0 {
		t.Fatal("the shipped binance fixtures have no spot 24h ticker: the test is out of date")
	}
	store.SetFixtures("binance", fx)

	sm := sandbox.NewStateManager()
	sandbox.SeedDevDefaults(store, sm)
	srv := httptest.NewServer(sandbox.BuildRouter(store, sandbox.NewStatefulSimulator(sm)))
	t.Cleanup(srv.Close)
	sandbox.SetGlobalState(true, srv.URL)
	t.Cleanup(func() { sandbox.SetGlobalState(false, "") })
	broker.ResetInstanceCache()
	t.Cleanup(broker.ResetInstanceCache)
}

// ownerLikeConfig is a config with one binance account named "Spot" whose permissions
// are the sandbox placeholder's, and a one-second market poll so the test is short.
func ownerLikeConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Exchanges.Binance.Enabled = true
	cfg.Exchanges.Binance.Accounts = []config.ExchangeAccount{{
		Name:        "Spot",
		APIKey:      *config.NewSecureString(sandbox.PlaceholderKey),
		Secret:      *config.NewSecureString(sandbox.PlaceholderSecret),
		Permissions: []config.PermissionScope{config.ScopeMarketData, config.ScopeTrade},
	}}
	cfg.Proactive.Perception.MarketPollSeconds = 1
	cfg.Proactive.Perception.ReadsPerMinuteLimit = 30
	return cfg
}

// runtimePriceAlertRig is the real market source, over the real binance adapter, the real
// registry (price_cross) and a real engine over the real world model, started with no
// alert, so that an alert can be added after the source is running.
type runtimePriceAlertRig struct {
	src  *sources.MarketSource
	reg  *triggers.Registry
	mu   sync.Mutex
	cand []proactive.Candidate
}

func newRuntimePriceAlertRig(t *testing.T, cfg *config.Config) *runtimePriceAlertRig {
	t.Helper()
	r := &runtimePriceAlertRig{}
	reg, err := triggers.NewRegistry(context.Background(), sqlitextest.Open(t), func() string { return triggers.ModeLive },
		map[string]triggers.Factory{triggers.KindPriceCross: triggers.PriceCrossFactory(triggers.CrossConfig{})})
	if err != nil {
		t.Fatal(err)
	}
	r.reg = reg
	store, err := worldmodel.NewStore(context.Background(), nil, perception.RealClock{})
	if err != nil {
		t.Fatal(err)
	}
	eng := engine.New(engine.Options{
		WorldModel: worldModelStage{s: store},
		Evaluator:  tapStage{triggerStage: triggerStage{r: reg}, mu: &r.mu, cand: &r.cand},
	})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = eng.Run(ctx) }()
	srcs := marketSourcesFor(assemblyDeps{Cfg: cfg, Demands: reg, Shared: newSharedResources()})
	src, ok := srcs[0].(*sources.MarketSource)
	if !ok {
		t.Fatalf("the market source is %T", srcs[0])
	}
	r.src = src
	go func() { defer wg.Done(); _ = src.Start(ctx, eng.Emitter()) }()
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
	return r
}

func (r *runtimePriceAlertRig) addAlert(t *testing.T, threshold float64) {
	t.Helper()
	p := triggers.PriceCrossParams{Provider: "binance", Symbol: "BTC/USDT", Direction: triggers.DirAbove, Threshold: threshold}
	if _, err := r.reg.Add(context.Background(), triggers.Spec{
		Kind: triggers.KindPriceCross, Params: p.JSON(), Mode: triggers.ModeLive, Origin: triggers.OriginSetPriceAlert,
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *runtimePriceAlertRig) candidates() []proactive.Candidate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]proactive.Candidate(nil), r.cand...)
}

// A price alert added by the owner while the gateway runs, on a binance account whose
// demand names no account, is read by the market source within a poll, and the crossing
// fires. The developer sandbox answers the ticker from the shipped fixture, whose
// exchange timestamp is the time it was recorded: on main the source judged that price
// older than twice its interval and dropped every read, silently (Requests > 0,
// DroppedStale > 0, no tick, no log), so the alert never fired.
func TestMarketFeed_RuntimePriceAlertIsReadFromTheDeveloperSandboxAndFires(t *testing.T) {
	t.Setenv("KHUNQUANT_HOME", t.TempDir())
	devSandboxWithFrozenTickers(t, time.Hour)
	r := newRuntimePriceAlertRig(t, ownerLikeConfig())

	// No alert yet: the source is idle by design.
	waitUntil(t, "the first poll", func() bool { return r.src.Stats().Polls >= 1 })
	if st := r.src.Stats(); st.Requests != 0 {
		t.Fatalf("%d reads with no demand", st.Requests)
	}

	// 98000 is the shipped fixture's price; an alert "above 97000" is already true on the
	// first fresh price (fire_if_already).
	r.addAlert(t, 97000)

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && len(r.candidates()) == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	st := r.src.Stats()
	cs := r.candidates()
	if len(cs) != 1 || cs[0].Subject != "BTC/USDT" {
		t.Fatalf("candidates = %+v; source stats: requests=%d ticks=%d dropped_stale=%d dropped_bad=%d errors=%d skipped_permission=%d",
			cs, st.Requests, st.TicksEmitted, st.DroppedStale, st.DroppedBad, st.Errors, st.SkippedPermission)
	}
	if st.TicksEmitted < 1 || st.DroppedStale != 0 {
		t.Fatalf("stats = %+v, want a tick and no stale drop", st)
	}
}
