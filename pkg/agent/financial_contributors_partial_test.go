package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
	"github.com/cryptoquantumwave/khunquant/pkg/sqlitex"
)

const partialNote = snapshot.AutoNote + "; missing=bitkub/main,okx/OKX Main"

func TestPortfolioContributor_PartialAutomaticSnapshotIsNamed(t *testing.T) {
	s := newPortfolioStore(t)
	saveAutoRow(t, s, time.Date(2026, 10, 14, 11, 0, 0, 0, time.UTC), partialNote)
	got := sectionAt(t, s)
	if !strings.Contains(got, "PARTIAL") || !strings.Contains(got, "bitkub/main, okx/OKX Main") {
		t.Fatalf("section = %q", got)
	}
}

// The owner's snapshot covers bitkub/main: a newer automatic one without it does
// not replace it, and the section says what cannot be read.
func TestPortfolioContributor_PartialDoesNotReplaceAFullerSnapshot(t *testing.T) {
	s := newPortfolioStore(t)
	saveOwn(t, s, time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC))
	saveAutoRow(t, s, time.Date(2026, 10, 14, 11, 0, 0, 0, time.UTC), partialNote)
	got := sectionAt(t, s)
	want := "Portfolio (THB, as of 2026-10-14 09:00): 4321.00\n" +
		"Cannot be read now (checked 2026-10-14 11:00 UTC): bitkub/main, okx/OKX Main\n" +
		"- main BTC: 1 (4000.00 THB)\n" +
		"- ETH: 2.5 (321.00 THB)"
	if got != want {
		t.Fatalf("section = %q\nwant      %q", got, want)
	}
}

// Missing only accounts the owner's snapshot does not cover: the newer one is used.
func TestPortfolioContributor_PartialThatCoversTheOwnersIsUsed(t *testing.T) {
	s := newPortfolioStore(t)
	saveOwn(t, s, time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC))
	saveAutoRow(t, s, time.Date(2026, 10, 14, 11, 0, 0, 0, time.UTC), snapshot.AutoNote+"; missing=okx/OKX Main")
	got := sectionAt(t, s)
	if !strings.Contains(got, "1234.50") || !strings.Contains(got, "PARTIAL") || !strings.Contains(got, "okx/OKX Main") {
		t.Fatalf("section = %q", got)
	}
}

// An owner snapshot newer than the automatic one renders as it always has.
func TestPortfolioContributor_NewerOwnSnapshotIsUnchanged(t *testing.T) {
	s := newPortfolioStore(t)
	saveAutoRow(t, s, time.Date(2026, 10, 14, 8, 0, 0, 0, time.UTC), partialNote)
	saveOwn(t, s, time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC))
	if got := sectionAt(t, s); got != ownGolden {
		t.Fatalf("section = %q", got)
	}
}

// An owner snapshot that cannot be loaded does not take the section with it when
// an automatic one can be shown, older or not.
func TestPortfolioContributor_UnreadableOwnSnapshotFallsBackToTheAutomaticOne(t *testing.T) {
	dir := t.TempDir()
	s, err := snapshot.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	saveOwn(t, s, time.Date(2026, 10, 14, 11, 30, 0, 0, time.UTC))
	db, err := sqlitex.Open(filepath.Join(dir, "memory", "snapshots", "snapshots.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE positions SET quantity = 'broken'`); err != nil {
		t.Fatal(err)
	}
	c := &portfolioContributor{store: s, maxAssets: 5, now: func() time.Time { return snapNow }}
	if _, err := c.Section(context.Background()); err == nil {
		t.Fatal("with no automatic snapshot the failure is still reported")
	}

	saveAutoRow(t, s, time.Date(2026, 10, 14, 11, 0, 0, 0, time.UTC), partialNote)
	got := sectionAt(t, s)
	if !strings.Contains(got, "1234.50") || !strings.Contains(got, "automatic snapshot") ||
		!strings.Contains(got, "PARTIAL") || !strings.Contains(got, "okx/OKX Main") {
		t.Fatalf("section = %q", got)
	}
}
