package gateway

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/exchanges"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// The real factories are used: binance builds its ccxt clients without any network
// call, and the proxy points nowhere in case anything tried to make one.
func retainAccounts(key string) func(*config.Config) {
	return func(c *config.Config) {
		acc := config.ExchangeAccount{
			Name: "main", Proxy: "http://127.0.0.1:1",
			APIKey: *config.NewSecureString(key), Secret: *config.NewSecureString("secret"),
		}
		c.Exchanges.Binance.Accounts = []config.ExchangeAccount{acc}
		c.Exchanges.Bitkub.Accounts = []config.ExchangeAccount{acc}
	}
}

type venueClients struct {
	binance, bitkub     broker.Provider
	binanceEx, bitkubEx exchanges.Exchange
}

func lookUp(t *testing.T, cfg *config.Config) venueClients {
	t.Helper()
	var v venueClients
	var errs [4]error
	v.binance, errs[0] = broker.CreateProviderForAccount("binance", "main", cfg)
	v.bitkub, errs[1] = broker.CreateProviderForAccount("bitkub", "main", cfg)
	v.binanceEx, errs[2] = exchanges.CreateExchangeForAccount("binance", "main", cfg)
	v.bitkubEx, errs[3] = exchanges.CreateExchangeForAccount("bitkub", "main", cfg)
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	return v
}

func retainFixture(t *testing.T, mutate func(*config.Config)) *assemblyFixture {
	t.Helper()
	exchanges.ResetInstanceCache()
	broker.ResetInstanceCache()
	t.Cleanup(func() {
		exchanges.ResetInstanceCache()
		broker.ResetInstanceCache()
	})
	return newAssemblyFixture(t, mutate)
}

// ccxtGoroutines counts the goroutines a ccxt client keeps for its whole life. Others are
// left out: a reload also leaves the old registry's session managers and stores open.
func ccxtGoroutines() int {
	buf := make([]byte, 1<<22)
	n := 0
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "github.com/ccxt/ccxt/") {
			n++
		}
	}
	return n
}

// Each rebuilt binance client is stranded for ever with its goroutines, so reloads that
// do not touch the exchanges must not build any.
func TestReload_UnrelatedChangeKeepsClients(t *testing.T) {
	f := retainFixture(t, retainAccounts("key-a"))
	first := lookUp(t, f.initial)

	unrelated := func(n int) func(*config.Config) {
		return func(c *config.Config) {
			retainAccounts("key-a")(c)
			c.Agents.Defaults.ModelName = "model-" + string(rune('a'+n))
		}
	}
	reloadAndLookUp := func(n int) {
		if err := f.reload(unrelated(n)); err != nil {
			t.Fatalf("reload %d: %v", n, err)
		}
		if got := lookUp(t, f.al.GetConfig()); got != first {
			t.Fatalf("reload %d rebuilt a client whose settings did not change", n)
		}
	}

	reloadAndLookUp(0)
	base := ccxtGoroutines()
	if base == 0 {
		t.Fatal("no ccxt goroutine seen, so this test cannot see a stranded client")
	}
	for n := 1; n <= 8; n++ {
		reloadAndLookUp(n)
	}
	// A rebuilt client would add to the count and stay, so no waiting is needed for it to
	// show; finished request helpers only make the number smaller.
	if after := ccxtGoroutines(); after > base {
		t.Errorf("ccxt goroutines went from %d to %d over 8 reloads", base, after)
	}
}

func TestReload_ChangedExchangeIsRebuiltAlone(t *testing.T) {
	binance := func(c *config.Config) *config.BinanceExchangeConfig { return &c.Exchanges.Binance }
	for name, change := range map[string]func(*config.Config){
		"api key": func(c *config.Config) { binance(c).Accounts[0].APIKey = *config.NewSecureString("key-b") },
		"proxy":   func(c *config.Config) { binance(c).Accounts[0].Proxy = "http://127.0.0.1:2" },
		"testnet": func(c *config.Config) { binance(c).Testnet = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := retainFixture(t, retainAccounts("key-a"))
			before := lookUp(t, f.initial)
			if err := f.reload(func(c *config.Config) {
				retainAccounts("key-a")(c)
				change(c)
			}); err != nil {
				t.Fatalf("reload: %v", err)
			}
			after := lookUp(t, f.al.GetConfig())
			if after.binance == before.binance || after.binanceEx == before.binanceEx {
				t.Error("binance kept a client built from the old settings")
			}
			if after.bitkub != before.bitkub || after.bitkubEx != before.bitkubEx {
				t.Error("bitkub was rebuilt although nothing of it changed")
			}
		})
	}
}

// Webull builds its client from the workspace too: its session is stored there.
func TestReload_ChangedWorkspaceRebuildsWebullAlone(t *testing.T) {
	webull := func(c *config.Config) {
		retainAccounts("key-a")(c)
		c.Exchanges.Webull.Accounts = []config.WebullExchangeAccount{{ExchangeAccount: c.Exchanges.Binance.Accounts[0]}}
	}
	f := retainFixture(t, webull)
	get := func(cfg *config.Config) exchanges.Exchange {
		t.Helper()
		ex, err := exchanges.CreateExchangeForAccount("webull", "main", cfg)
		if err != nil {
			t.Fatal(err)
		}
		return ex
	}
	before, others := get(f.initial), lookUp(t, f.initial)

	moved := t.TempDir()
	if err := f.reload(func(c *config.Config) {
		webull(c)
		c.Agents.Defaults.Workspace = moved
	}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if get(f.al.GetConfig()) == before {
		t.Error("webull kept a client built for the old workspace")
	}
	if lookUp(t, f.al.GetConfig()) != others {
		t.Error("an exchange that does not use the workspace was rebuilt")
	}
}

func TestReload_FailedProviderRecoveryKeepsClients(t *testing.T) {
	f := retainFixture(t, retainAccounts("key-a"))
	before := lookUp(t, f.initial)

	f.providerErr = errors.New("bad provider config")
	if err := f.reload(retainAccounts("key-b")); err == nil {
		t.Fatal("reload with a failing provider must report an error")
	}
	if got := lookUp(t, f.al.GetConfig()); got != before {
		t.Error("the old config is back, but its clients were rebuilt")
	}
}

func TestReload_SandboxInvolvedDropsEveryClient(t *testing.T) {
	on := func(c *config.Config) {
		enableAllRoutes(c)
		retainAccounts("key-a")(c)
	}
	off := retainAccounts("key-a")
	for _, tt := range []struct {
		name          string
		before, after func(*config.Config)
	}{
		{"switched on", off, on},
		{"switched off", on, off},
		{"kept on", on, on},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := retainFixture(t, tt.before)
			before := lookUp(t, f.initial)
			if err := f.reload(tt.after); err != nil {
				t.Fatalf("reload: %v", err)
			}
			after := lookUp(t, f.al.GetConfig())
			if after.binance == before.binance || after.bitkub == before.bitkub ||
				after.binanceEx == before.binanceEx || after.bitkubEx == before.bitkubEx {
				t.Error("a client outlived a reload with the sandbox involved")
			}
		})
	}
}
