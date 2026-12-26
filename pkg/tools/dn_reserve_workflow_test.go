package tools

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/deltaneutral"
	"github.com/cryptoquantumwave/khunquant/pkg/journal"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex"
)

// holdPlan writes an execution of another workflow in state: an operation that is
// under way on the plan.
func (r *dnRig) holdPlan(n *dnNode, attempt string, state deltaneutral.ExecutionState) {
	r.t.Helper()
	now := time.Now()
	e := &deltaneutral.Execution{PlanID: r.planID, AttemptID: attempt, State: string(state), RequestedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := n.store.ReserveExecution(context.Background(), e); err != nil {
		r.t.Fatal(err)
	}
}

// duel makes two workflows on one plan really collide, however the goroutines are
// scheduled. They wait for each other inside validate, and the one that gets the plan waits
// with its first order until the other workflow has ended: a fast one would otherwise be
// done, and the plan free again, before the other asks for it. Every wait is bounded, so a
// mistake cannot hang the suite.
type duel struct {
	mu      sync.Mutex
	arrived int
	met     chan struct{} // both are inside validate
	ended   chan struct{} // one of the two workflows has ended
	endOnce sync.Once
}

const duelWait = 10 * time.Second

func (d *duel) wait(c chan struct{}) {
	select {
	case <-c:
	case <-time.After(duelWait):
	}
}

func (d *duel) meet() {
	d.mu.Lock()
	d.arrived++
	if d.arrived == 2 {
		close(d.met)
	}
	d.mu.Unlock()
	d.wait(d.met)
}

// duelExchange is the exchange of one of the two. Its first Gate comes after validate's
// busy() look and before its reservation.
type duelExchange struct {
	deltaneutral.Exchange
	d    *duel
	once *sync.Once // the meeting
}

func (e duelExchange) Exits() deltaneutral.Exchange {
	return duelExchange{e.Exchange.Exits(), e.d, e.once}
}

func (e duelExchange) Gate(ctx context.Context, p *deltaneutral.Plan, sz deltaneutral.Sizing, o deltaneutral.LegOrder) error {
	e.once.Do(e.d.meet)
	return e.Exchange.Gate(ctx, p, sz, o)
}

func (e duelExchange) Place(ctx context.Context, p *deltaneutral.Plan, sz deltaneutral.Sizing, o deltaneutral.LegOrder, key string, attempt int, first time.Time) (deltaneutral.Order, error) {
	e.d.wait(e.d.ended)
	return e.Exchange.Place(ctx, p, sz, o, key, attempt, first)
}

// runDuel drives workflow ida on a and idb on b at once. An open takes the plan before its
// first Gate, so with atTag the two meet where validate begins (the Tag hook) instead.
func (r *dnRig) runDuel(a *dnNode, ida string, b *dnNode, idb string, atTag bool) {
	r.t.Helper()
	d := &duel{met: make(chan struct{}), ended: make(chan struct{})}
	for _, n := range []*dnNode{a, b} {
		once := &sync.Once{}
		n.deps.Exchange = duelExchange{n.deps.Exchange, d, once}
		if tag := n.deps.Tag; atTag {
			n.deps.Tag = func(ctx context.Context, origin, sender string) context.Context {
				once.Do(d.meet)
				return tag(ctx, origin, sender)
			}
		}
	}
	var wg sync.WaitGroup
	for id, n := range map[string]*dnNode{ida: a, idb: b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer d.endOnce.Do(func() { close(d.ended) })
			r.drive(n, id, true)
		}()
	}
	wg.Wait()
}

func busyMessage(msg string) bool {
	return strings.Contains(msg, "already has an execution in progress")
}

// A plan held by another operation is refused by every kind of operation, with nothing placed.
func TestDNReserve_RefusesWhileAnotherOperationHoldsThePlan(t *testing.T) {
	t.Run("open", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		r.holdPlan(n, "open_other", deltaneutral.ExecutionStatePlacingFirstLeg)
		id := r.start(n, deltaneutral.LegTypeFutures)
		r.drive(n, id, true)
		res := finalizeOf(t, n, id)
		if res.Result != deltaneutral.ResultRefused || !busyMessage(res.Message) {
			t.Fatalf("result: %+v", res)
		}
		if r.world.placed("futures")+r.world.placed("spot") != 0 {
			t.Error("an order was placed on a plan another operation holds")
		}
	})
	t.Run("unwind", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		r.seedHeld(n)
		r.holdPlan(n, "resize_other", deltaneutral.ExecutionStatePlacingSecondLeg)
		id := r.startUnwind(n)
		r.drive(n, id, true)
		if res := r.unwindResult(n, id); res.Result != deltaneutral.ResultRefused || !busyMessage(res.Message) {
			t.Fatalf("result: %+v", res)
		}
		if closed, sold, _, _ := r.world.totals(); closed != 0 || sold != 0 {
			t.Errorf("closed %v, sold %v on a held plan", closed, sold)
		}
	})
	t.Run("resize", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		r.seedHeld(n)
		r.holdPlan(n, "unwind_other", deltaneutral.ExecutionStateUnwinding)
		id := r.startResize(n, deltaneutral.DirIncrease, exIncreaseUSD)
		r.drive(n, id, true)
		if res := r.resizeResult(n, id); res.Result != deltaneutral.ResultRefused || !busyMessage(res.Message) {
			t.Fatalf("result: %+v", res)
		}
		if r.world.placed("futures")+r.world.placed("spot") != 0 {
			t.Error("an order was placed on a held plan")
		}
	})
}

// Two open_delta_neutral_position calls in one assistant message are two workflows with
// two attempt ids. Both are inside validate at once; exactly one places its legs.
func TestDNReserve_TwoConcurrentOpensPlaceOnce(t *testing.T) {
	r := newDNRig(t, true)
	a, b := r.node(), r.node()
	ida, idb := r.start(a, deltaneutral.LegTypeFutures), r.start(b, deltaneutral.LegTypeFutures)
	r.runDuel(a, ida, b, idb, true)
	ra, rb := finalizeOf(t, a, ida), finalizeOf(t, b, idb)
	opened, refused := 0, 0
	for _, res := range []deltaneutral.OpenResult{ra, rb} {
		switch res.Result {
		case deltaneutral.ResultOpened:
			opened++
		case deltaneutral.ResultRefused:
			refused++
			if !busyMessage(res.Message) {
				t.Errorf("the loser must be told the plan is in use: %+v", res)
			}
		default:
			t.Errorf("result: %+v", res)
		}
	}
	if opened != 1 || refused != 1 {
		t.Fatalf("results: %+v / %+v", ra, rb)
	}
	if f, s := r.world.placed("futures"), r.world.placed("spot"); f != 1 || s != 1 {
		t.Fatalf("legs placed: futures %d spot %d, want one each", f, s)
	}
	if c, _ := r.world.pos(); c != dnFirstContracts {
		t.Errorf("position %v contracts, want %v (one open)", c, dnFirstContracts)
	}
}

func TestDNReserve_TwoConcurrentUnwindsCloseOnce(t *testing.T) {
	r := newDNRig(t, true)
	a, b := r.node(), r.node()
	r.seedHeld(a)
	ida, idb := r.startUnwind(a), r.startUnwind(b)
	r.runDuel(a, ida, b, idb, false)
	ra, rb := r.unwindResult(a, ida), r.unwindResult(b, idb)
	closed, refused := 0, 0
	for _, res := range []deltaneutral.UnwindResult{ra, rb} {
		switch res.Result {
		case deltaneutral.ResultClosed:
			closed++
		case deltaneutral.ResultRefused:
			refused++
			if !busyMessage(res.Message) {
				t.Errorf("the loser must be told the plan is in use: %+v", res)
			}
		default:
			t.Errorf("result: %+v", res)
		}
	}
	if closed != 1 || refused != 1 {
		t.Fatalf("results: %+v / %+v", ra, rb)
	}
	if c, s, _, _ := r.world.totals(); !near(c, exShareContracts) || !near(s, exShareSpot) {
		t.Errorf("closed %v contracts, sold %v: the plan's share, once", c, s)
	}
}

func TestDNReserve_TwoConcurrentResizesResizeOnce(t *testing.T) {
	r := newDNRig(t, true)
	a, b := r.node(), r.node()
	r.seedHeld(a)
	ida, idb := r.startResize(a, deltaneutral.DirIncrease, exIncreaseUSD), r.startResize(b, deltaneutral.DirIncrease, exIncreaseUSD)
	r.runDuel(a, ida, b, idb, false)
	resized, refused := 0, 0
	for _, res := range []deltaneutral.ResizeResult{r.resizeResult(a, ida), r.resizeResult(b, idb)} {
		switch res.Result {
		case deltaneutral.ResultResized:
			resized++
		case deltaneutral.ResultRefused:
			refused++
			if !busyMessage(res.Message) {
				t.Errorf("the loser must be told the plan is in use: %+v", res)
			}
		default:
			t.Errorf("result: %+v", res)
		}
	}
	if resized != 1 || refused != 1 {
		t.Fatalf("resized %d refused %d", resized, refused)
	}
	if f, s := r.world.placed("futures"), r.world.placed("spot"); f != 1 || s != 1 {
		t.Fatalf("legs placed: futures %d spot %d, want one each", f, s)
	}
}

// A workflow that crashed after it took the plan (its row exists, its validate output
// was never committed) finds its own row when it runs again and is not refused by it.
func TestDNReserve_ResumedWorkflowIsNotRefusedByItsOwnReservation(t *testing.T) {
	t.Run("open", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		id := r.start(n, deltaneutral.LegTypeFutures)
		r.holdPlan(n, deltaneutral.AttemptID(r.planID, id), deltaneutral.ExecutionStateValidating)
		if w := r.drive(n, id, true); w.Status != journal.StatusSucceeded {
			t.Fatalf("workflow: %+v", w)
		}
		if res := finalizeOf(t, n, id); res.Result != deltaneutral.ResultOpened {
			t.Fatalf("result: %+v", res)
		}
		if ex := r.exec(n); len(ex) != 1 || ex[0].State != string(deltaneutral.ExecutionStateBothLegsFilled) {
			t.Fatalf("a resumed workflow must reuse its row: %+v", ex)
		}
	})
	t.Run("unwind", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		r.seedHeld(n)
		id := r.startUnwind(n)
		r.holdPlan(n, deltaneutral.UnwindAttemptID(r.planID, id), deltaneutral.ExecutionStateUnwinding)
		if w := r.drive(n, id, true); w.Status != journal.StatusSucceeded {
			t.Fatalf("workflow: %+v", w)
		}
		if res := r.unwindResult(n, id); res.Result != deltaneutral.ResultClosed {
			t.Fatalf("result: %+v", res)
		}
	})
	t.Run("resize", func(t *testing.T) {
		r := newDNRig(t, true)
		n := r.node()
		r.seedHeld(n)
		id := r.startResize(n, deltaneutral.DirIncrease, exIncreaseUSD)
		r.holdPlan(n, deltaneutral.ResizeAttemptID(r.planID, id), deltaneutral.ExecutionStateValidating)
		if w := r.drive(n, id, true); w.Status != journal.StatusSucceeded {
			t.Fatalf("workflow: %+v", w)
		}
		if res := r.resizeResult(n, id); res.Result != deltaneutral.ResultResized {
			t.Fatalf("result: %+v", res)
		}
	})
}

// Once an operation has finished it no longer holds the plan: an unwind after an open,
// and a refused open, leave it free.
func TestDNReserve_ReleasedWhenTheOperationEnds(t *testing.T) {
	r := newDNRig(t, true)
	n := r.node()
	id := r.start(n, deltaneutral.LegTypeFutures)
	if w := r.drive(n, id, true); w.Status != journal.StatusSucceeded {
		t.Fatalf("workflow: %+v", w)
	}
	un := r.startUnwind(n)
	r.drive(n, un, true)
	if res := r.unwindResult(n, un); res.Result != deltaneutral.ResultClosed {
		t.Fatalf("an unwind right after an open must not be held by it: %+v", res)
	}
}

// hookExchange runs fn once, inside the first Gate: after validateResize read the
// plan's legs and before it takes the reservation.
type hookExchange struct {
	deltaneutral.Exchange
	fn   func()
	once sync.Once
}

func (h *hookExchange) Gate(ctx context.Context, p *deltaneutral.Plan, sz deltaneutral.Sizing, o deltaneutral.LegOrder) error {
	h.once.Do(h.fn)
	return h.Exchange.Gate(ctx, p, sz, o)
}

// An operation that finished between validate's reads and its reservation has left the
// recorded legs different, so the sizing is stale: the late one places nothing, and the
// row it just created does not keep the plan.
func TestDNReserve_PlanChangedBeforeTheReservationIsRefused(t *testing.T) {
	r := newDNRig(t, true)
	n := r.node()
	r.seedHeld(n)
	n.deps.Exchange = &hookExchange{Exchange: n.deps.Exchange, fn: func() {
		seedDNOpenLegs(t, n.store, r.planID, deltaneutral.ExecutionStateBothLegsFilled, 10, 0)
	}}
	id := r.startResize(n, deltaneutral.DirIncrease, exIncreaseUSD)
	r.drive(n, id, true)
	res := r.resizeResult(n, id)
	if res.Result != deltaneutral.ResultRefused || !strings.Contains(res.Message, "changed while this operation was being validated") {
		t.Fatalf("result: %+v", res)
	}
	if r.world.placed("futures")+r.world.placed("spot") != 0 {
		t.Error("an order was placed from stale sizing")
	}
	if e := r.opExec(n, "resize_"); e.State != string(deltaneutral.ExecutionStateFailed) {
		t.Errorf("the refused operation must release the plan: execution %q", e.State)
	}
}

// laterQuote is an Exchange that runs fn once, when validateResize has its quote and before
// it goes on.
type laterQuote struct {
	deltaneutral.Exchange
	fn   func()
	once sync.Once
}

func (h *laterQuote) QuoteDelta(ctx context.Context, p *deltaneutral.Plan, usd float64, decrease bool) (deltaneutral.Sizing, error) {
	sz, err := h.Exchange.QuoteDelta(ctx, p, usd, decrease)
	h.once.Do(h.fn)
	return sz, err
}

// A whole other resize that runs while a resize is being validated leaves its quote and the
// notional it read stale: it would add its amount to the old notional, and the plan would
// show one resize where the exchange has two. It is refused and places nothing.
func TestDNReserve_ResizeValidatedAcrossAnotherResizeIsRefused(t *testing.T) {
	r := newDNRig(t, true)
	a, b := r.node(), r.node()
	r.seedHeld(a)
	b.deps.Exchange = &laterQuote{Exchange: b.deps.Exchange, fn: func() {
		id := r.startResize(a, deltaneutral.DirIncrease, exIncreaseUSD)
		r.drive(a, id, true)
		if res := r.resizeResult(a, id); res.Result != deltaneutral.ResultResized {
			t.Errorf("the other resize: %+v", res)
		}
	}}
	id := r.startResize(b, deltaneutral.DirIncrease, exIncreaseUSD)
	r.drive(b, id, true)
	if res := r.resizeResult(b, id); res.Result != deltaneutral.ResultRefused || !strings.Contains(res.Message, "changed while this operation was being validated") {
		t.Errorf("result: %+v", res)
	}
	if n := r.world.placed("futures"); n != 1 {
		t.Errorf("%d futures orders, want the other resize's one", n)
	}
	if p := r.plan(b); !near(p.FuturesNotionalUSDT, 5000+exIncreaseUSD) {
		t.Errorf("plan notional %v after %d resizes of %v", p.FuturesNotionalUSDT, r.world.placed("futures"), exIncreaseUSD)
	}
}

// The same when validate saw the legs of the other resize but not yet the notional it set.
func TestDNReserve_ResizeFromAStaleNotionalIsRefused(t *testing.T) {
	r := newDNRig(t, true)
	n := r.node()
	r.seedHeld(n)
	n.deps.Exchange = &laterQuote{Exchange: n.deps.Exchange, fn: func() {
		p := r.plan(n)
		p.FuturesNotionalUSDT += 100
		if err := n.store.UpdatePlan(context.Background(), p); err != nil {
			t.Error(err)
		}
	}}
	id := r.startResize(n, deltaneutral.DirIncrease, exIncreaseUSD)
	r.drive(n, id, true)
	if res := r.resizeResult(n, id); res.Result != deltaneutral.ResultRefused || r.world.placed("futures") != 0 {
		t.Errorf("result: %+v, %d orders", res, r.world.placed("futures"))
	}
	if e := r.opExec(n, "resize_"); e.State != string(deltaneutral.ExecutionStateFailed) {
		t.Errorf("the refused operation must release the plan: execution %q", e.State)
	}
}

// The end of a resize releases the plan, so the new notional is on it by then: a resize that
// takes the plan right after must not find the old one.
func TestDNReserve_ResizeSetsTheNotionalBeforeItReleasesThePlan(t *testing.T) {
	r := newDNRig(t, true)
	n := r.node()
	r.seedHeld(n)
	db, err := sqlitex.Open(filepath.Join(r.dir, "memory", "delta_neutral", "delta_neutral.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE seen (notional REAL)`,
		`CREATE TRIGGER at_release AFTER UPDATE ON delta_neutral_executions WHEN NEW.state = 'both_legs_filled' AND OLD.state != NEW.state
		 BEGIN INSERT INTO seen SELECT futures_notional_usdt FROM delta_neutral_plans WHERE id = NEW.plan_id; END`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	id := r.startResize(n, deltaneutral.DirIncrease, exIncreaseUSD)
	r.drive(n, id, true)
	if res := r.resizeResult(n, id); res.Result != deltaneutral.ResultResized {
		t.Fatalf("result: %+v", res)
	}
	var got float64
	if err := db.QueryRow(`SELECT notional FROM seen`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !near(got, 5000+exIncreaseUSD) {
		t.Errorf("the plan was released with the notional %v, want %v", got, 5000+exIncreaseUSD)
	}
}
