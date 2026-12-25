package worldmodel

import (
	"context"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
)

// A model stored before snapshots could name missing accounts loads, and the next
// snapshot with nothing missing is comparable with it.
func TestPersist_StateFromBeforeMissingAccountsDoesNotRebase(t *testing.T) {
	db, clk := openDB(t), newClock()
	newDBStore(t, db, clk) // creates the tables
	const old = `{"At":"2026-03-10T05:00:00Z","SnapshotID":1,"TotalUSD":1000,"ByClass":{"crypto":750,"cash":250},` +
		`"Positions":[],"Truncated":false,"Key":"","UnpricedN":0,"UnpricedTruncated":false,"DayDate":"2026-03-10",` +
		`"DayStartUSD":1000,"DayStartAt":"2026-03-10T05:00:00Z","DayKey":"","DayStartRebased":false,` +
		`"Peaks":[{"date":"2026-03-10","max":1000}],"PeakKey":"","Trust":3,"Src":"portfolio"}`
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO wm_facts (subject, key, value_json, at_ms, source, trust) VALUES ('portfolio', 'state', ?, ?, 'portfolio', 3)`,
		old, t0.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	s := newDBStore(t, db, clk)
	apply(t, s, snapshotEvent(t0.Add(15*time.Minute), 900))
	pf, ok := s.View().Portfolio()
	if !ok || pf.DayStartUSD != 1000 || pf.DayStartRebased || len(pf.Missing) != 0 || s.Stats().SnapshotsRebased != 0 {
		t.Fatalf("view = %+v, %v; rebased %d", pf, ok, s.Stats().SnapshotsRebased)
	}
}

// Another account missing, the count unchanged, is still a change and a re-base.
func TestApply_MissingAccountSetChanges(t *testing.T) {
	s := newMemStore(t, newClock())
	ev := func(at time.Time, missing ...string) Diff {
		e := snapshotEvent(at, 1000)
		p := e.Payload.(PortfolioPayload)
		p.MissingAccounts = missing
		e.Payload = p
		return apply(t, s, e)
	}
	ev(t0, "okx/a")
	d := ev(t0.Add(time.Minute), "okx/b")
	if len(d.Changes) == 0 || d.Changes[0].Key != "missing_accounts" || s.Stats().SnapshotsRebased != 1 {
		t.Fatalf("diff = %+v", d.Changes)
	}
	if d = ev(t0.Add(2*time.Minute), "okx/b"); s.Stats().SnapshotsRebased != 1 {
		t.Fatalf("an unchanged set re-based: %+v", d.Changes)
	}
}

// AccountSince dates the changes that were seen, survives a restart and claims nothing else.
func TestPortfolio_AccountSince(t *testing.T) {
	db, clk := openDB(t), newClock()
	s := newDBStore(t, db, clk)
	snap := func(min int, read, missing []string, classes map[string]perception.FailureClass) map[string]time.Time {
		e := snapshotEvent(t0.Add(time.Duration(min)*time.Minute), 1000)
		p := e.Payload.(PortfolioPayload)
		p.ReadAccounts, p.MissingAccounts, p.MissingClasses = read, missing, classes
		e.Payload = p
		apply(t, s, e)
		pf, _ := s.View().Portfolio()
		return pf.AccountSince
	}
	want := func(got map[string]time.Time, mins map[string]int) {
		t.Helper()
		if len(got) != len(mins) {
			t.Fatalf("since = %v, want %v", got, mins)
		}
		for a, m := range mins {
			if !got[a].Equal(t0.Add(time.Duration(m) * time.Minute)) {
				t.Fatalf("since[%s] = %v, want +%dm", a, got[a], m)
			}
		}
	}
	a, b := "okx/a", "settrade/b"
	want(snap(0, []string{a, b}, nil, nil), nil) // nobody saw them begin
	want(snap(1, []string{b}, []string{a}, nil), map[string]int{a: 1})
	want(snap(2, []string{b}, []string{a}, nil), map[string]int{a: 1})
	want(snap(3, []string{a}, []string{b}, map[string]perception.FailureClass{b: perception.FailMarketClosed}), map[string]int{a: 3, b: 3})
	want(snap(4, []string{a}, []string{b}, nil), map[string]int{a: 3, b: 4})
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	s = newDBStore(t, db, clk)
	want(snap(5, []string{a}, []string{b}, nil), map[string]int{a: 3, b: 4})
	want(snap(6, []string{a}, nil, nil), map[string]int{a: 3}) // b is no longer configured
}
