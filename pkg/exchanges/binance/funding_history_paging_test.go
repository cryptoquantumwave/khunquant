package binance

import (
	"errors"
	"testing"

	ccxt "github.com/ccxt/ccxt/go/v4"
)

// fakeFundingEndpoint answers like /fapi/v1/fundingRate does against the public endpoint
// (measured): oldest first; with no startTime the latest rows up to endTime, at most 500
// whatever limit says; with a startTime the first rows from it, at most 1000.
type fakeFundingEndpoint struct {
	times    []int64 // ascending
	requests int
}

func newFakeFundingEndpoint(n int, periodMs, newest int64) *fakeFundingEndpoint {
	f := &fakeFundingEndpoint{}
	for i := n - 1; i >= 0; i-- {
		f.times = append(f.times, newest-int64(i)*periodMs)
	}
	return f
}

func (f *fakeFundingEndpoint) fetch(since *int64, until int64, limit int) ([]ccxt.FundingRateHistory, error) {
	f.requests++
	limit = min(limit, 1000)
	if since == nil {
		limit = min(limit, 500)
	}
	var in []int64
	for _, ts := range f.times {
		if (since != nil && ts < *since) || (until > 0 && ts > until) {
			continue
		}
		in = append(in, ts)
	}
	if len(in) > limit {
		if since == nil {
			in = in[len(in)-limit:]
		} else {
			in = in[:limit]
		}
	}
	out := make([]ccxt.FundingRateHistory, 0, len(in))
	for _, ts := range in {
		ts, rate := ts, 0.0001
		out = append(out, ccxt.FundingRateHistory{Timestamp: &ts, FundingRate: &rate})
	}
	return out, nil
}

const (
	eightHours = int64(8 * 3600 * 1000)
	newestRow  = int64(1_800_000_000_000)
)

func assertAscendingUnique(t *testing.T, rows []ccxt.FundingRateHistory) {
	t.Helper()
	for i := 1; i < len(rows); i++ {
		if *rows[i].Timestamp <= *rows[i-1].Timestamp {
			t.Fatalf("row %d (%d) is not after row %d (%d)", i, *rows[i].Timestamp, i-1, *rows[i-1].Timestamp)
		}
	}
}

// The defect: a first page of 500 rows was taken for the end of the history, so every
// request for more than 500 rows with no startTime stopped at 500 (166 days of an 8h symbol).
func TestPageFundingRateHistory_ReturnsMoreThanTheNoStartPage(t *testing.T) {
	for _, c := range []struct {
		name         string
		have, limit  int
		wantRows     int
		wantRequests int
	}{
		{"549 rows (6M scan) of a long history", 3000, 549, 549, 2},
		{"1100 rows (summary, monitor) of a long history", 3000, 1100, 1100, 3},
		{"800 rows (default scan stage)", 3000, 800, 800, 2},
		{"exactly one page", 3000, 500, 500, 1},
		{"a 1h-interval 12M fetch, 8832 rows", 20000, 8832, 8832, 18},
		{"a 300-row new listing asked for 1100", 300, 1100, 300, 2},
		{"a listing of exactly 500 asked for 1100", 500, 1100, 500, 2},
		{"a listing shorter than a page", 20, 549, 20, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeFundingEndpoint(c.have, eightHours, newestRow)
			rows, err := pageFundingRateHistory(f.fetch, nil, c.limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != c.wantRows {
				t.Fatalf("rows = %d, want %d", len(rows), c.wantRows)
			}
			if f.requests != c.wantRequests {
				t.Errorf("requests = %d, want %d", f.requests, c.wantRequests)
			}
			assertAscendingUnique(t, rows)
			if got := *rows[len(rows)-1].Timestamp; got != newestRow {
				t.Errorf("newest row = %d, want %d (the latest rows are the ones asked for)", got, newestRow)
			}
			if want := newestRow - int64(c.wantRows-1)*eightHours; *rows[0].Timestamp != want {
				t.Errorf("oldest row = %d, want %d (no gap between pages)", *rows[0].Timestamp, want)
			}
		})
	}
}

func TestPageFundingRateHistory_NeverMoreRequestsThanTheBudget(t *testing.T) {
	// An endpoint that answers one row a page still ends the walk within ceil(limit/100)+2.
	calls := 0
	fetch := func(since *int64, until int64, limit int) ([]ccxt.FundingRateHistory, error) {
		calls++
		ts := newestRow - int64(calls)*eightHours
		rate := 0.0001
		return []ccxt.FundingRateHistory{{Timestamp: &ts, FundingRate: &rate}}, nil
	}
	if _, err := pageFundingRateHistory(fetch, nil, 1100); err != nil {
		t.Fatal(err)
	}
	if want := (1100+99)/100 + 2; calls != want {
		t.Errorf("requests = %d, want the budget %d", calls, want)
	}
}

// An endpoint that ignores endTime answers the same rows again: no progress ends the walk and
// no row is counted twice.
func TestPageFundingRateHistory_NoProgressEndsTheWalk(t *testing.T) {
	f := newFakeFundingEndpoint(500, eightHours, newestRow)
	calls := 0
	fetch := func(since *int64, until int64, limit int) ([]ccxt.FundingRateHistory, error) {
		calls++
		return f.fetch(nil, 0, limit) // ignores endTime
	}
	rows, err := pageFundingRateHistory(fetch, nil, 1100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 500 || calls != 2 {
		t.Fatalf("rows = %d in %d requests, want 500 in 2", len(rows), calls)
	}
	assertAscendingUnique(t, rows)
}

func TestPageFundingRateHistory_SinceReadsForwardFromIt(t *testing.T) {
	f := newFakeFundingEndpoint(3000, eightHours, newestRow)
	since := newestRow - 1599*eightHours
	rows, err := pageFundingRateHistory(f.fetch, &since, 1500)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1500 || *rows[0].Timestamp != since {
		t.Fatalf("rows = %d from %d, want 1500 from %d (the first rows from since, none before it)", len(rows), *rows[0].Timestamp, since)
	}
	assertAscendingUnique(t, rows)
	if f.requests != 2 {
		t.Errorf("requests = %d, want 2 (1000, then 500)", f.requests)
	}

	// Fewer rows since than asked: everything since, in a bounded number of calls.
	f = newFakeFundingEndpoint(3000, eightHours, newestRow)
	since = newestRow - 89*eightHours
	rows, err = pageFundingRateHistory(f.fetch, &since, 1000)
	if err != nil || len(rows) != 90 || f.requests != 2 {
		t.Fatalf("rows = %d in %d requests (%v), want 90 in 2", len(rows), f.requests, err)
	}
}

func TestPageFundingRateHistory_ErrorAndDefaults(t *testing.T) {
	boom := errors.New("boom")
	if _, err := pageFundingRateHistory(func(*int64, int64, int) ([]ccxt.FundingRateHistory, error) { return nil, boom }, nil, 10); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
	f := newFakeFundingEndpoint(300, eightHours, newestRow)
	if rows, _ := pageFundingRateHistory(f.fetch, nil, 0); len(rows) != 100 {
		t.Errorf("limit 0: %d rows, want the default 100", len(rows))
	}
	empty := newFakeFundingEndpoint(0, eightHours, newestRow)
	if rows, err := pageFundingRateHistory(empty.fetch, nil, 549); err != nil || len(rows) != 0 || empty.requests != 1 {
		t.Errorf("empty history: %d rows, %d requests, %v; want 0 rows after 1 request", len(rows), empty.requests, err)
	}
}
