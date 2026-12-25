package dca

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A database written by the schema before the total cap existed opens with every
// plan uncapped and otherwise as it was.
func TestNewStore_MigratesDatabaseWithoutCaps(t *testing.T) {
	ws := t.TempDir()
	dir := filepath.Join(ws, "memory", "dca")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy, err := sql.Open("sqlite", filepath.Join(dir, "dca.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append([]string{schema}, mandateSchema) {
		if _, err := legacy.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := legacy.Exec(`INSERT INTO dca_plans (name, provider, symbol, amount_per_order, frequency_expr, start_date,
		enabled, total_invested, created_at, updated_at) VALUES ('old', 'bitkub', 'BTC/THB', 500, '0 9 * * 1',
		'2026-01-01T00:00:00Z', 1, 1500, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := NewStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	p, err := s.GetPlan(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if p.MaxTotalExec != 0 || p.Done != 0 || !p.Enabled || p.Finished() || p.TotalInvested != 1500 {
		t.Fatalf("plan = %+v", p)
	}
	if err := s.UpdatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.GetPlan(ctx, 1); !p.Enabled {
		t.Fatal("an uncapped plan was turned off")
	}
	if id, err := s.Claim(ctx, 1, 0); err != nil || id != 0 {
		t.Fatalf("an uncapped plan was claimed: %d %v", id, err)
	}
}

func cappedPlan(t *testing.T, s *Store, name string, max int) int64 {
	t.Helper()
	p := minimalPlan(name)
	p.MaxTotalExec = max
	id, err := s.SavePlan(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestStore_ClaimsNeverPassTheCapAcrossHandles(t *testing.T) {
	ws := t.TempDir()
	var stores []*Store
	for range 2 {
		s, err := NewStore(ws)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		stores = append(stores, s)
	}
	id := cappedPlan(t, stores[0], "capped", 3)
	var wg sync.WaitGroup
	var mu sync.Mutex
	taken := 0
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claim, err := stores[i%2].Claim(context.Background(), id, 0)
			if err != nil {
				t.Error(err)
			}
			if claim != 0 {
				mu.Lock()
				taken++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if taken != 3 {
		t.Fatalf("claims = %d, want 3", taken)
	}
	p, _ := stores[1].GetPlan(context.Background(), id)
	if p.Enabled || p.Done != 3 || !p.Finished() {
		t.Fatalf("plan = %+v", p)
	}
	// A stale write cannot turn a finished plan on again.
	p.Enabled = true
	if err := stores[1].UpdatePlan(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if p, _ = stores[1].GetPlan(context.Background(), id); p.Enabled {
		t.Fatal("a finished plan was turned on")
	}
}

func TestStore_ReleaseKeepsTheOwnersChoice(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	release := func(planID, claim int64) {
		t.Helper()
		e := minimalExecution(planID)
		e.Status, e.ClaimID, e.ReleaseClaim = "failed", claim, true
		if _, err := s.SaveExecutionTx(ctx, e, nil); err != nil {
			t.Fatal(err)
		}
	}

	id := cappedPlan(t, s, "released", 1)
	claim, _ := s.Claim(ctx, id, 0)
	release(id, claim)
	if p, _ := s.GetPlan(ctx, id); !p.Enabled || p.Done != 0 {
		t.Fatalf("released plan = %+v", p)
	}

	// The owner switches the plan off while its order is in flight.
	claim, _ = s.Claim(ctx, id, 0)
	p, _ := s.GetPlan(ctx, id)
	if err := s.ResetTurnOff(ctx, id); err != nil {
		t.Fatal(err)
	}
	p.Enabled = false
	if err := s.UpdatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	release(id, claim)
	if p, _ := s.GetPlan(ctx, id); p.Enabled {
		t.Fatal("release turned on a plan the owner had switched off")
	}
}

func TestStore_UnfinishedClaimsAreOldAndUntold(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 11, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	id := cappedPlan(t, s, "crashed", 2)
	claim, _ := s.Claim(ctx, id, 0)
	if got, _ := s.UnfinishedClaims(ctx, id, true); len(got) != 0 {
		t.Fatalf("a running claim is reported: %v", got)
	}
	now = now.Add(ClaimStaleAfter)
	if got, _ := s.UnfinishedClaims(ctx, id, true); len(got) != 1 || got[0] != claim {
		t.Fatalf("unfinished = %v", got)
	}
	if err := s.MarkClaimTold(ctx, claim); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.UnfinishedClaims(ctx, id, true); len(got) != 0 {
		t.Fatalf("told twice: %v", got)
	}
}

// A run without a claim keeps its receipt on its row until it was sent, and only
// says when it was once that is a while ago. A claim's is another receipt.
func TestReceiptOfARunWithoutAClaim(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Date(2026, 3, 11, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	id, err := s.SavePlan(ctx, minimalPlan("daily"))
	if err != nil {
		t.Fatal(err)
	}
	e := minimalExecution(id)
	e.ExecutedAt, e.Receipt = now, &Receipt{Kind: "filled", Side: "buy", Symbol: "BTC/USDT", Qty: 1, Price: 2, OrderID: "a"}
	if _, err := s.SaveExecutionTx(ctx, e, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveExecutionTx(ctx, minimalExecution(id), nil); err != nil { // one nobody is owed
		t.Fatal(err)
	}
	pending := func() []PendingReceipt {
		t.Helper()
		got, err := s.PendingReceipts(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := s.OwedMessages(ctx, id); err != nil || n != len(got) {
			t.Fatalf("owed = %d, %v, want %d", n, err, len(got))
		}
		return got
	}
	want := PendingReceipt{ExecID: e.ID, Receipt: *e.Receipt}
	if got := pending(); len(got) != 1 || got[0] != want {
		t.Fatalf("pending = %+v", got)
	}
	want.Late = now
	now = now.Add(receiptLateAfter)
	if got := pending(); len(got) != 1 || got[0] != want {
		t.Fatalf("later = %+v", got)
	}

	// The plan is given a cap, and its next run a claim with the row's own number.
	p, err := s.GetPlan(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p.MaxTotalExec = 9
	if err := s.UpdatePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	claim, err := s.Claim(ctx, id, 0)
	if err != nil || claim == 0 {
		t.Fatalf("claim = %d, %v", claim, err)
	}
	c := minimalExecution(id)
	c.ClaimID, c.Receipt = claim, &Receipt{Kind: "pending", OrderID: "b"}
	if _, err := s.SaveExecutionTx(ctx, c, nil); err != nil {
		t.Fatal(err)
	}
	got := pending()
	if len(got) != 2 || got[0].OrderID != "a" || got[1].ClaimID != claim || got[1].OrderID != "b" {
		t.Fatalf("both = %+v", got)
	}
	if err := s.ClearReceipt(ctx, got[0]); err != nil {
		t.Fatal(err)
	}
	if got = pending(); len(got) != 1 || got[0].OrderID != "b" {
		t.Fatalf("after the first = %+v", got)
	}
	if err := s.ClearReceipt(ctx, got[0]); err != nil {
		t.Fatal(err)
	}
	if got = pending(); len(got) != 0 {
		t.Fatalf("after both = %+v", got)
	}
}

// The rows of an earlier version owe nobody a receipt.
func TestNewStore_OldExecutionsOweNoReceipt(t *testing.T) {
	ctx, ws := context.Background(), t.TempDir()
	s, err := NewStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.SavePlan(ctx, minimalPlan("old"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveExecution(ctx, minimalExecution(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE dca_executions DROP COLUMN receipt`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = NewStore(ws); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if n, err := s.OwedMessages(ctx, id); err != nil || n != 0 {
		t.Fatalf("owed = %d, %v", n, err)
	}
	if rows, err := s.GetExecutions(ctx, QueryFilter{PlanID: &id}); err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
}
