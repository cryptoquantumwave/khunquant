package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
)

func TestSnapshotTools_PartialAutomaticRowsAreMarked(t *testing.T) {
	store := newTestSnapshotStore(t)
	now := time.Now().UTC()
	for _, row := range []struct {
		ago   time.Duration
		total float64
		note  string
	}{
		{3 * time.Hour, 10000, snapshot.AutoNote},
		{2 * time.Hour, 6000, snapshot.AutoNote + "; missing=okx/OKX Main"},
		{time.Hour, 5900, snapshot.AutoNote + "; missing=okx/OKX Main; unpriced=bitkub/1:ZZZ"},
	} {
		if _, err := store.SaveAutoSnapshot(context.Background(), &snapshot.Snapshot{
			TakenAt: now.Add(-row.ago), Quote: "USDT", TotalValue: row.total, Note: row.note,
		}); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()

	res := NewQuerySnapshotsTool(store).Execute(ctx, map[string]any{"label": "auto"})
	if strings.Count(res.ForLLM, "PARTIAL") < 2 || !strings.Contains(res.ForLLM, "okx/OKX Main") {
		t.Errorf("listing: %s", res.ForLLM)
	}

	s := NewSnapshotSummaryTool(store)
	res = s.Execute(ctx, map[string]any{"label": "auto"})
	for _, want := range []string{
		"PARTIAL: 2 of 3 snapshots", "okx/OKX Main",
		"Change from start:    not comparable", "Change from previous: -100.00 USDT",
		"mix snapshots that cover different accounts",
	} {
		if !strings.Contains(res.ForLLM, want) {
			t.Errorf("summary lacks %q: %s", want, res.ForLLM)
		}
	}
	if strings.Contains(res.ForLLM, "-4100.00") {
		t.Errorf("a missing account is shown as a loss: %s", res.ForLLM)
	}
}
