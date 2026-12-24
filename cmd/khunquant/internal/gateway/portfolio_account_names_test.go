package gateway

import (
	"context"
	"sync"
	"testing"
	"time"

	ccxt "github.com/ccxt/ccxt/go/v4"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

type nearLiquidation struct{ broker.FuturesProvider }

func (nearLiquidation) FetchFuturesPositions(context.Context, []string) ([]ccxt.Position, error) {
	str := func(v string) *string { return &v }
	num := func(v float64) *float64 { return &v }
	return []ccxt.Position{{
		Symbol: str("BTC/USDT:USDT"), Side: str("long"), Contracts: num(1), ContractSize: num(0.01),
		MarkPrice: num(100), LiquidationPrice: num(97),
	}}, nil
}

func (nearLiquidation) LoadFuturesMarkets(context.Context) (map[string]ccxt.MarketInterface, error) {
	size := 0.01
	return map[string]ccxt.MarketInterface{"BTC/USDT:USDT": {ContractSize: &size}}, nil
}

type firstEvent struct {
	perception.Emitter
	once sync.Once
	ch   chan events.Event
}

func (e *firstEvent) EmitLatest(ev events.Event) { e.once.Do(func() { e.ch <- ev }) }

// A configured account with a space in its name reaches the liquidation trigger:
// the futures source, the gateway's account list and the world model use one key.
func TestLiquidation_AccountWithSpaceEndToEnd(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Exchanges.OKX = config.OKXExchangeConfig{Enabled: true, Accounts: []config.OKXExchangeAccount{
		{ExchangeAccount: config.ExchangeAccount{Name: "OKX Main"}},
	}}
	pc := portfolioConfig(assemblyDeps{Cfg: cfg})
	if got := pc.FuturesAccounts(); len(got) != 1 || got[0] != "okx/OKX Main" {
		t.Fatalf("futures accounts = %v", got)
	}

	src := sources.NewFutures(sources.FuturesOptions{
		Cfg:      cfg,
		Provider: func(context.Context, string, string) (broker.FuturesProvider, error) { return nearLiquidation{}, nil },
		Permit:   func(string, string) error { return nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	out := &firstEvent{ch: make(chan events.Event, 1)}
	done := make(chan struct{})
	go func() { defer close(done); _ = src.Start(ctx, out) }()
	defer func() { cancel(); <-done }()
	var ev events.Event
	select {
	case ev = <-out.ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no positions event")
	}
	if key := ev.Attrs["subject"]; key != "okx/OKX Main" {
		t.Fatalf("the source's key is %q", key)
	}

	store, err := worldmodel.NewStore(context.Background(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.Apply(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := triggers.PortfolioFactories(pc)[triggers.KindLiquidationDistance](triggers.Spec{
		ID: "pf", Kind: triggers.KindLiquidationDistance, Mode: triggers.ModeLive, Origin: "test", Params: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := tr.Evaluate(context.Background(), store.View(), d, &triggers.State{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].Evidence["account"] != "okx/OKX Main" {
		t.Fatalf("candidates = %+v", cs)
	}
}
