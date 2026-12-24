package gateway

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive/sweep"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
)

// Four accounts, three broken: the readable one is saved, emitted and reaches the
// news and the sweep, with the others named.
func TestPortfolioPartial_OneReadableAccountOfFour(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fourth = true
	saved, err := snapshot.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	r.src = sources.NewPortfolio(sources.PortfolioOptions{
		Cfg: &config.Config{}, Collect: r.collect, Clock: r.clock, Store: saved,
	})

	var prompt string
	sweeper := sweep.New(sweep.Config{
		World: r.store, Topics: noTopics{}, Now: r.clock.Now, State: &sweep.State{},
		Portfolio: r.store.View().Portfolio,
		Turn: func(_ context.Context, p string) (sweep.Outcome, error) {
			prompt = p
			return sweep.Outcome{}, nil
		},
	})
	r.cycle(1)
	sweeper.Run(context.Background(), "p") // creates the mark

	r.fail["okx/OKX Main"], r.fail["okx/b"], r.fail["settrade/SET Main"] = true, true, true
	r.cycle(3)
	last, err := saved.LatestAuto(context.Background())
	if err != nil || last == nil {
		t.Fatalf("latest = %v, %v", last, err)
	}
	missing := []string{"okx/OKX Main", "okx/b", "settrade/SET Main"}
	if got := snapshot.MissingFromNote(last.Note); !slices.Equal(got, missing) || last.TotalValue != 3600 {
		t.Fatalf("saved %v, missing %q", last.TotalValue, got)
	}

	rt := &perceptionRuntime{worldModel: &worldModelRuntime{store: r.store}}
	var held []string
	for _, a := range rt.newsAssets(nil)(context.Background()) {
		held = append(held, a.Symbol)
	}
	slices.Sort(held)
	if !slices.Equal(held, []string{"BTC", "USDT"}) {
		t.Fatalf("news assets = %v", held)
	}

	if res := sweeper.Run(context.Background(), "p"); res.Outcome != sweep.ResultCompleted {
		t.Fatalf("sweep = %+v", res)
	}
	for _, want := range []string{"BTC 3000", "okx/OKX Main, okx/b, settrade/SET Main"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the sweep prompt lacks %q:\n%s", want, prompt)
		}
	}
}
