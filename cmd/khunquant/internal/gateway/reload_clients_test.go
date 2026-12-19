package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/sandbox"
)

const reloadFakeVenue = "reloadfake"

// reloadFakeProvider stands in for an exchange client: it records the endpoint and
// the credential it was built with, as a ccxt client does. The embedded interface
// makes it a broker.FuturesProvider without implementing the futures API.
type reloadFakeProvider struct {
	broker.FuturesProvider
	endpoint string // the sandbox base URL at build time, "" when live
	apiKey   string
}

func (p *reloadFakeProvider) ID() string { return reloadFakeVenue }

type reloadFakeExchange struct {
	exchanges.Exchange
	endpoint string
	apiKey   string
}

// registerReloadFakes installs the fake venue in both client registries. Like the
// real factories it fails closed when the sandbox is armed but has no server.
func registerReloadFakes(t *testing.T) {
	t.Helper()
	build := func(cfg *config.Config) (endpoint, key string, err error) {
		on, base := sandbox.GlobalState()
		if on && base == "" {
			return "", "", errors.New("sandbox: enabled but server not started")
		}
		if on {
			endpoint = base
		}
		if len(cfg.Exchanges.Binance.Accounts) > 0 {
			key = cfg.Exchanges.Binance.Accounts[0].APIKey.String()
		}
		return endpoint, key, nil
	}
	broker.RegisterAccountFactory(reloadFakeVenue, func(cfg *config.Config, _ string) (broker.Provider, error) {
		e, k, err := build(cfg)
		if err != nil {
			return nil, err
		}
		return &reloadFakeProvider{endpoint: e, apiKey: k}, nil
	})
	exchanges.RegisterAccountFactory(reloadFakeVenue, func(cfg *config.Config, _ string) (exchanges.Exchange, error) {
		e, k, err := build(cfg)
		if err != nil {
			return nil, err
		}
		return &reloadFakeExchange{endpoint: e, apiKey: k}, nil
	})
	t.Cleanup(func() {
		broker.ResetInstanceCache()
		exchanges.ResetInstanceCache()
	})
}

func withAccountKey(key string) func(*config.Config) {
	return func(c *config.Config) {
		c.Exchanges.Binance.Accounts = []config.ExchangeAccount{{Name: "main", APIKey: *config.NewSecureString(key)}}
	}
}

func sandboxWithKey(key string) func(*config.Config) {
	return func(c *config.Config) {
		enableAllRoutes(c)
		withAccountKey(key)(c)
	}
}

// futuresSourceProvider is what the futures source polls with: the same function
// the gateway hands it, built from the config of the generation under test.
func futuresSourceProvider(t *testing.T, cfg *config.Config) *reloadFakeProvider {
	t.Helper()
	fp, err := sources.DefaultFuturesProvider(cfg)(context.Background(), reloadFakeVenue, "main")
	if err != nil {
		t.Fatalf("futures source provider: %v", err)
	}
	return fp.(*reloadFakeProvider)
}

// After an in-process reload that restarts the sandbox on another port, no cached
// client may keep the old endpoint: not the broker's (the futures source, the tools),
// not exchanges' (snapshots, balances).
func TestReload_SandboxRestartDropsClientsOfTheOldEndpoint(t *testing.T) {
	registerReloadFakes(t)
	f := newAssemblyFixture(t, sandboxWithKey("key-a"))

	oldURL := f.services.SandboxServer.BaseURL()
	before := futuresSourceProvider(t, f.initial)
	beforeEx, err := exchanges.CreateExchangeForAccount(reloadFakeVenue, "main", f.initial)
	if err != nil {
		t.Fatal(err)
	}
	if before.endpoint != oldURL {
		t.Fatalf("the first client was built against %q, want the running sandbox %q", before.endpoint, oldURL)
	}
	if again := futuresSourceProvider(t, f.initial); again != before {
		t.Fatal("the broker did not cache the client, so this test cannot see a stale one")
	}

	if err := f.reload(sandboxWithKey("key-a")); err != nil {
		t.Fatalf("reload: %v", err)
	}
	newURL := f.services.SandboxServer.BaseURL()
	if newURL == oldURL {
		t.Skipf("the sandbox came back on the same address %s; nothing to tell stale from fresh", newURL)
	}

	cfg := f.al.GetConfig()
	after := futuresSourceProvider(t, cfg)
	if after == before || after.endpoint != newURL {
		t.Errorf("after the reload the futures source's client is on %q (same instance: %v), want %q",
			after.endpoint, after == before, newURL)
	}
	afterEx, err := exchanges.CreateExchangeForAccount(reloadFakeVenue, "main", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if afterEx == beforeEx || afterEx.(*reloadFakeExchange).endpoint != newURL {
		t.Errorf("after the reload the exchanges client is on %q, want %q", afterEx.(*reloadFakeExchange).endpoint, newURL)
	}
}

// The recovery path (the new provider cannot be built, the old config is rebuilt)
// restarts the sandbox as well, and must drop the clients too.
func TestReload_FailedProviderRecoveryDropsClientsOfTheOldEndpoint(t *testing.T) {
	registerReloadFakes(t)
	f := newAssemblyFixture(t, sandboxWithKey("key-a"))

	oldURL := f.services.SandboxServer.BaseURL()
	before := futuresSourceProvider(t, f.initial)

	f.providerErr = errors.New("bad provider config")
	if err := f.reload(sandboxWithKey("key-a")); err == nil {
		t.Fatal("reload with a failing provider must report an error")
	}
	newURL := f.services.SandboxServer.BaseURL()
	if newURL == oldURL {
		t.Skipf("the sandbox came back on the same address %s", newURL)
	}
	after := futuresSourceProvider(t, f.al.GetConfig())
	if after == before || after.endpoint != newURL {
		t.Errorf("after the recovery the client is on %q (same instance: %v), want %q", after.endpoint, after == before, newURL)
	}
}

// Live mode (no sandbox): an edited credential reaches both registries with the reload.
func TestReload_ChangedCredentialRebuildsClientsInLiveMode(t *testing.T) {
	registerReloadFakes(t)
	f := newAssemblyFixture(t, withAccountKey("key-a"))

	before := futuresSourceProvider(t, f.initial)
	beforeEx, err := exchanges.CreateExchangeForAccount(reloadFakeVenue, "main", f.initial)
	if err != nil {
		t.Fatal(err)
	}
	if before.apiKey != "key-a" || before.endpoint != "" {
		t.Fatalf("first client = key %q endpoint %q, want key-a live", before.apiKey, before.endpoint)
	}

	if err := f.reload(withAccountKey("key-b")); err != nil {
		t.Fatalf("reload: %v", err)
	}
	cfg := f.al.GetConfig()
	if after := futuresSourceProvider(t, cfg); after == before || after.apiKey != "key-b" {
		t.Errorf("broker client after the reload has key %q (same instance: %v), want key-b", after.apiKey, after == before)
	}
	afterEx, err := exchanges.CreateExchangeForAccount(reloadFakeVenue, "main", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if afterEx == beforeEx || afterEx.(*reloadFakeExchange).apiKey != "key-b" {
		t.Errorf("exchanges client after the reload has key %q, want key-b", afterEx.(*reloadFakeExchange).apiKey)
	}
}

// A caller that holds a client when the reload drops the caches keeps a working one:
// the cache is only a lookup table, so the old instance lives until its holder lets go.
func TestReload_ClientInFlightKeepsItsInstance(t *testing.T) {
	registerReloadFakes(t)
	f := newAssemblyFixture(t, withAccountKey("key-a"))

	held := futuresSourceProvider(t, f.initial)
	if err := f.reload(withAccountKey("key-b")); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if held.apiKey != "key-a" || held.ID() != reloadFakeVenue {
		t.Errorf("the client held across the reload changed: key %q", held.apiKey)
	}
}
