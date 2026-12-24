package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex/sqlitextest"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// partialRun drives the real portfolio source, world model and portfolio triggers,
// delivering events in the order the source emits them.
type partialRun struct {
	t      *testing.T
	clock  *perceptiontest.Clock
	src    *sources.Portfolio
	store  *worldmodel.Store
	trs    []triggers.Trigger
	states map[string][]byte

	// prices per asset and venue, and the accounts that fail
	btc, btcOKX, eth float64
	fail             map[string]bool
	errText          map[string]string // the error of a failing account, when not the default
	fourth           bool              // also hold settrade/SET Main
	thai             bool
	removed          string // an account that is no longer configured
	only             string // the one configured account, when there is only one

	cands    []proactive.Candidate // candidates since the last call of notices
	keys     []string              // candidates since the last call of take
	payloads []sources.PortfolioSnapshotPayload
	health   []sources.SourceHealthPayload
}

var partialStart = time.Date(2026, 3, 10, 1, 0, 0, 0, time.UTC)

func newPartialRun(t *testing.T, store *worldmodel.Store, clock *perceptiontest.Clock) *partialRun {
	t.Helper()
	r := &partialRun{
		t: t, clock: clock, store: store, states: map[string][]byte{},
		btc: 60000, btcOKX: 60030, eth: 3000, fail: map[string]bool{}, errText: map[string]string{},
	}
	if r.clock == nil {
		r.clock = perceptiontest.NewClock(partialStart)
	}
	var err error
	if r.store == nil {
		if r.store, err = worldmodel.NewStore(context.Background(), nil, r.clock); err != nil {
			t.Fatal(err)
		}
	}
	r.src = sources.NewPortfolio(sources.PortfolioOptions{Cfg: &config.Config{}, Collect: r.collect, Clock: r.clock})
	pc := portfolioConfig(assemblyDeps{Cfg: config.DefaultConfig()})
	// The whole portfolio's own weights: only a part of it is off target.
	pc.Targets = func() map[string]float64 { return map[string]float64{"crypto": 74, "cash": 26} }
	pc.SnapshotEvery = 15 * time.Minute
	pc.Language = func() string {
		if r.thai {
			return "th"
		}
		return "en"
	}
	pc.StaleSources = func() []triggers.StaleSource {
		return []triggers.StaleSource{{Name: "portfolio", ExpectedEvery: 15 * time.Minute}}
	}
	for kind, f := range triggers.PortfolioFactories(pc) {
		if kind == triggers.KindLiquidationDistance {
			continue
		}
		tr, err := f(triggers.Spec{ID: "pf", Kind: kind, Mode: triggers.ModeLive, Origin: "test", Params: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		r.trs = append(r.trs, tr)
	}
	return r
}

// collect answers for three accounts: bitkub/1 (about 36% of the value), okx/OKX Main
// (about 40%, BTC at a slightly different price) and okx/b (the rest).
func (r *partialRun) collect(context.Context, *config.Config, snapshot.CollectOptions) (*snapshot.CollectResult, error) {
	res := &snapshot.CollectResult{
		Snapshot:      &snapshot.Snapshot{TakenAt: r.clock.Now(), Quote: "USDT"},
		QuoteRates:    map[string]float64{"USDT": 1},
		AccountTotals: map[string]float64{},
	}
	add := func(source, account, asset string, qty, price float64) {
		label := source + "/" + account
		if r.fail[label] || r.removed == label || (r.only != "" && r.only != label) {
			return
		}
		res.Snapshot.Positions = append(res.Snapshot.Positions, snapshot.Position{
			Source: source, Account: account, Category: "spot", Asset: asset, Quantity: qty, Quote: "USDT",
			Price: price, Value: qty * price,
		})
		res.AccountTotals[label] += qty * price
		res.Snapshot.TotalValue += qty * price
	}
	add("bitkub", "1", "BTC", 0.05, r.btc)
	add("bitkub", "1", "USDT", 600, 1)
	add("okx", "OKX Main", "BTC", 0.04, r.btcOKX)
	add("okx", "OKX Main", "USDT", 1600, 1)
	add("okx", "b", "ETH", 0.3, r.eth)
	labels := []string{"bitkub/1", "okx/OKX Main", "okx/b"}
	if r.fourth {
		add("settrade", "SET Main", "USDT", 500, 1)
		labels = append(labels, "settrade/SET Main")
	}
	for _, label := range labels {
		if r.fail[label] && (r.only == "" || r.only == label) {
			msg := "get wallet balances: SECRET-KEY 51000"
			if m, ok := r.errText[label]; ok {
				msg = m
			}
			res.Errors = append(res.Errors, label+": "+msg)
			if res.ErrorsByAccount == nil {
				res.ErrorsByAccount = map[string]string{}
			}
			res.ErrorsByAccount[label] = msg
		}
	}
	return res, nil
}

func (r *partialRun) Emit(ev events.Event)       { r.deliver(ev) }
func (r *partialRun) EmitLatest(ev events.Event) { r.deliver(ev) }

func (r *partialRun) EmitNonBlocking(ev events.Event) bool {
	r.deliver(ev)
	return true
}

func (r *partialRun) deliver(ev events.Event) {
	r.t.Helper()
	switch p := ev.Payload.(type) {
	case sources.PortfolioSnapshotPayload:
		r.payloads = append(r.payloads, p)
	case sources.SourceHealthPayload:
		r.health = append(r.health, p)
	}
	ev.ID = fmt.Sprintf("e%d", len(r.payloads)+len(r.health))
	d, err := r.store.Apply(context.Background(), ev)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, tr := range r.trs {
		if !slices.Contains(tr.Kinds(), ev.Kind) {
			continue
		}
		st := &triggers.State{Raw: r.states[tr.ID()]}
		cs, err := tr.Evaluate(context.Background(), r.store.View(), d, st)
		if err != nil {
			r.t.Fatal(err)
		}
		if st.Dirty {
			r.states[tr.ID()] = st.Raw
		}
		for _, c := range cs {
			r.keys = append(r.keys, c.DedupKey)
			r.cands = append(r.cands, c)
		}
	}
}

// cycle runs one collection, 15 minutes after the last.
func (r *partialRun) cycle(n int) {
	r.t.Helper()
	for range n {
		r.clock.Advance(15 * time.Minute)
		_ = r.src.Reconcile(context.Background(), r)
	}
}

func (r *partialRun) take() []string {
	k := r.keys
	r.keys = nil
	return k
}

// stale is the notices about the source as a whole, not those about single accounts.
func stale(keys []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool {
		return !strings.HasPrefix(k, "data_stale:") || strings.HasPrefix(k, "data_stale:accounts:")
	})
}

// changes of one kind: candidates that are about a loss, a move or a drift.
func alarming(keys []string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(k string) bool {
		return !strings.HasPrefix(k, "drawdown:") && !strings.HasPrefix(k, "move_vs_vol:") &&
			!strings.HasPrefix(k, "allocation_drift:")
	})
}

func (r *partialRun) view() worldmodel.PortfolioView {
	r.t.Helper()
	pf, ok := r.store.View().Portfolio()
	if !ok {
		r.t.Fatal("no portfolio")
	}
	return pf
}

func TestPortfolioPartial_AccountsLeftOutAfterThreeFailures(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true
	r.cycle(2)
	if len(r.payloads) != 0 || len(r.health) != 2 {
		t.Fatalf("after two failures: %d snapshots, %d reports", len(r.payloads), len(r.health))
	}
	r.cycle(1)
	if len(r.payloads) != 1 {
		t.Fatalf("after the third: %d snapshots", len(r.payloads))
	}
	raw, _ := json.Marshal(r.payloads[0])
	if !strings.Contains(string(raw), `"missing_accounts":["okx/OKX Main","okx/b"]`) {
		t.Fatalf("payload = %s", raw)
	}
	sum := 0.0
	for _, p := range r.payloads[0].Positions {
		sum += p.Value
	}
	if r.payloads[0].TotalValueUSD != 3600 || sum != 3600 {
		t.Fatalf("total %v, rows %v", r.payloads[0].TotalValueUSD, sum)
	}
	for _, ev := range [][]byte{raw, []byte(fmt.Sprint(r.health))} {
		if strings.Contains(string(ev), "SECRET") {
			t.Fatalf("exchange text in an event: %s", ev)
		}
	}
}

func TestPortfolioPartial_AShortFailureMovesNothing(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.cycle(2)
	start := r.view()
	for _, n := range []int{1, 2} {
		r.fail["okx/OKX Main"] = true
		r.cycle(n)
		r.fail["okx/OKX Main"] = false
		r.cycle(1)
	}
	for _, p := range r.payloads {
		if p.TotalValueUSD != r.payloads[0].TotalValueUSD {
			t.Fatalf("a partial snapshot: %+v", p)
		}
	}
	pf := r.view()
	if !pf.DayStartAt.Equal(start.DayStartAt) || pf.DayStartRebased {
		t.Fatalf("rebased: %+v", pf)
	}
}

// An asset held at two venues at slightly different prices: whichever venue
// leaves, nothing moved.
func TestPortfolioPartial_AnAccountLeavingAndReturningIsNoNews(t *testing.T) {
	for _, account := range []string{"okx/OKX Main", "bitkub/1"} {
		t.Run(account, func(t *testing.T) { leaveAndReturn(t, account) })
	}
}

func leaveAndReturn(t *testing.T, account string) {
	r := newPartialRun(t, nil, nil)
	r.cycle(8)
	if got := alarming(r.take()); len(got) != 0 {
		t.Fatalf("on the whole portfolio: %v", got)
	}

	r.fail[account] = true
	r.cycle(8)
	if got := alarming(r.take()); len(got) != 0 {
		t.Fatalf("on leaving: %v", got)
	}
	r.fail[account] = false
	r.cycle(8)
	got := r.take()
	if s := stale(got); len(s) != 0 {
		t.Fatalf("notices about the source: %v", s)
	}
	if got := alarming(got); len(got) != 0 {
		t.Fatalf("on returning: %v", got)
	}
}

func TestPortfolioPartial_RealLossesStillFire(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.cycle(8)
	// Without the account the weights are 13 points off target.
	if got := alarming(r.take()); len(got) != 0 {
		t.Fatalf("drift judged on part of the portfolio: %v", got)
	}
	// bitkub/1 and okx/b: BTC and ETH fall 8%, more than 6% of what is readable.
	r.btc, r.eth = 60000*0.92, 3000*0.92
	r.cycle(1)
	got := r.take()
	for _, want := range []string{"drawdown:portfolio:", "move_vs_vol:BTC:", "move_vs_vol:ETH:"} {
		if !slices.ContainsFunc(got, func(k string) bool { return strings.HasPrefix(k, want) }) {
			t.Errorf("no %s candidate in %v", want, got)
		}
	}
	if slices.ContainsFunc(got, func(k string) bool { return strings.HasPrefix(k, "allocation_drift:") }) {
		t.Errorf("drift judged on part of the portfolio: %v", got)
	}
}

// One account is already left out when another fails twice and recovers.
func TestPortfolioPartial_StaggeredFailures(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["okx/OKX Main"] = true
	r.cycle(4)
	start, reports := r.view(), len(r.payloads)
	r.fail["okx/b"] = true
	r.cycle(2)
	if len(r.payloads) != reports {
		t.Fatal("a snapshot while the second account was still failing")
	}
	if sv, _ := r.store.View().SourceState("portfolio"); sv.ConsecutiveDegraded >= 3 {
		t.Fatalf("the source counts as unreadable: %+v", sv)
	}
	r.fail["okx/b"] = false
	r.cycle(1)
	pf := r.view()
	if len(r.payloads) != reports+1 || !pf.DayStartAt.Equal(start.DayStartAt) {
		t.Fatalf("snapshots %d, view %+v", len(r.payloads)-reports, pf)
	}
	got := r.take()
	if s := stale(got); len(s) != 0 {
		t.Fatalf("notices about the source: %v", s)
	}
	if got := alarming(got); len(got) != 0 {
		t.Fatalf("candidates: %v", got)
	}
}

// Nothing readable is an outage; one account coming back ends it, the others still
// missing.
func TestPortfolioPartial_AnOutageEndsWithAPartialSnapshot(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true, true
	r.cycle(4)
	r.fail["bitkub/1"] = false
	r.cycle(12)
	want := []string{triggers.StaleKey("portfolio", 1), triggers.StaleClearKey("portfolio", 1)}
	if got := stale(r.take()); !slices.Equal(got, want) {
		t.Fatalf("notices = %v, want %v", got, want)
	}
	if sv, _ := r.store.View().SourceState("portfolio"); !sv.Degraded || !sv.Partial {
		t.Fatalf("source = %+v", sv)
	}
}

func TestPortfolioPartial_NothingReadableIsAsBefore(t *testing.T) {
	r := newPartialRun(t, nil, nil)
	r.fail["bitkub/1"], r.fail["okx/OKX Main"], r.fail["okx/b"] = true, true, true
	r.cycle(5)
	if len(r.payloads) != 0 || len(r.health) != 5 {
		t.Fatalf("%d snapshots, %d reports", len(r.payloads), len(r.health))
	}
}

// After a restart the stored partial snapshot is not judged as the whole portfolio,
// and the same accounts missing again rebase nothing.
func TestPortfolioPartial_Restart(t *testing.T) {
	db := sqlitextest.Open(t)
	clock := perceptiontest.NewClock(partialStart)
	store, err := worldmodel.NewStore(context.Background(), db, clock)
	if err != nil {
		t.Fatal(err)
	}
	r := newPartialRun(t, store, clock)
	expr, err := worldmodel.CompileExpr(`weight("crypto") >= 0`)
	if err != nil {
		t.Fatal(err)
	}
	known := func(s *worldmodel.Store) bool {
		_, known, evalErr := expr.Eval(context.Background(), worldmodel.ExprEnv(s.View()))
		if evalErr != nil {
			t.Fatal(evalErr)
		}
		return known
	}
	r.cycle(1)
	if !known(store) {
		t.Fatal("the control: a weight of the whole, fresh portfolio is unknown")
	}
	r.fail["okx/OKX Main"] = true
	r.cycle(4)
	before := r.view()
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	store, err = worldmodel.NewStore(context.Background(), db, clock)
	if err != nil {
		t.Fatal(err)
	}
	r2 := newPartialRun(t, store, clock)
	r2.fail["okx/OKX Main"] = true
	clock.Advance(time.Minute)
	if known(store) {
		t.Error("a weight of part of the portfolio is read as the portfolio's")
	}
	r2.cycle(3)
	if len(r2.payloads) != 1 {
		t.Fatalf("%d snapshots after the restart, want one", len(r2.payloads))
	}
	if pf := r2.view(); !pf.DayStartAt.Equal(before.DayStartAt) {
		t.Fatalf("rebased after the restart: %+v, before %+v", pf, before)
	}
}
