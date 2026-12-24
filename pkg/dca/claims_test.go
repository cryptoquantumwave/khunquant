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
