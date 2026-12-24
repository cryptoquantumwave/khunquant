package sources_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/snapshot"
)

// accounts answers a collection of two accounts, a/1 and b/2, of which those in
// down fail.
func accounts(down ...string) (*snapshot.CollectResult, error) {
	r := &snapshot.CollectResult{
		Snapshot:      &snapshot.Snapshot{TakenAt: epoch, Quote: "USDT"},
		QuoteRates:    map[string]float64{"USDT": 1},
		AccountTotals: map[string]float64{},
	}
	failed := map[string]bool{}
	for _, d := range down {
		failed[d] = true
		r.Errors = append(r.Errors, d+": refused")
		if r.ErrorsByAccount == nil {
			r.ErrorsByAccount = map[string]string{}
		}
		r.ErrorsByAccount[d] = "refused"
	}
	for _, a := range [][2]string{{"a", "1"}, {"b", "2"}} {
		if !failed[a[0]+"/"+a[1]] {
			r.Snapshot.Positions = append(r.Snapshot.Positions, snapshot.Position{
				Source: a[0], Account: a[1], Asset: "USDT", Quantity: 100, Quote: "USDT", Value: 100,
			})
			r.Snapshot.TotalValue += 100
			r.AccountTotals[a[0]+"/"+a[1]] = 100
		}
	}
	return r, nil
}

// retryRun runs the source on a manual clock and notes the minute of every
// collection. down says which accounts fail in collection n (from 0).
type retryRun struct {
	clock *perceptiontest.Clock
	out   *collector
	src   *sources.Portfolio
	at    []int
}

func newRetryRun(t *testing.T, interval time.Duration, total time.Duration, down func(n int) []string) *retryRun {
	t.Helper()
	r := &retryRun{clock: perceptiontest.NewClock(epoch), out: &collector{}}
	r.src = sources.NewPortfolio(sources.PortfolioOptions{
		Cfg: &config.Config{}, Clock: r.clock, InitialDelay: -1, Interval: interval,
		Collect: func(context.Context, *config.Config, snapshot.CollectOptions) (*snapshot.CollectResult, error) {
			n := len(r.at)
			r.at = append(r.at, int(r.clock.Now().Sub(epoch)/time.Minute))
			return accounts(down(n)...)
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = r.src.Start(ctx, r.out)
	}()
	stop := func() {
		cancel()
		<-done
	}
	for range int(total / time.Minute) {
		if !r.clock.WaitForTimers(1, 5*time.Second) {
			t.Fatal("the source is not waiting")
		}
		r.clock.Advance(time.Minute)
	}
	if !r.clock.WaitForTimers(1, 5*time.Second) {
		t.Fatal("the source is not waiting")
	}
	stop() // r.at is read only after this
	return r
}

func (r *retryRun) snapshots() (full, partial int) {
	for _, ev := range r.out.events() {
		if p, ok := ev.Payload.(sources.PortfolioSnapshotPayload); ok {
			if len(p.MissingAccounts) > 0 {
				partial++
			} else {
				full++
			}
		}
	}
	return full, partial
}

func TestPortfolioSource_DeadAccountIsLeftOutWithinMinutes(t *testing.T) {
	r := newRetryRun(t, 4*time.Hour, 10*time.Minute, func(int) []string { return []string{"b/2"} })
	if _, partial := r.snapshots(); partial != 1 || !slices.Equal(r.at, []int{0, 5, 10}) {
		t.Fatalf("collections at %v, %d partial snapshots", r.at, partial)
	}
	// Then the plain interval, not a backed-off one.
	r = newRetryRun(t, 4*time.Hour, 8*time.Hour+15*time.Minute, func(int) []string { return []string{"b/2"} })
	if !slices.Equal(r.at, []int{0, 5, 10, 250, 490}) {
		t.Fatalf("collections at %v", r.at)
	}
}

func TestPortfolioSource_NothingReadableBacksOffAsBefore(t *testing.T) {
	r := newRetryRun(t, 15*time.Minute, 150*time.Minute, func(int) []string { return []string{"a/1", "b/2"} })
	if !slices.Equal(r.at, []int{0, 30, 90, 150}) {
		t.Fatalf("collections at %v", r.at)
	}
}

func TestPortfolioSource_FlappingAccountsStayBounded(t *testing.T) {
	for name, down := range map[string]func(int) []string{
		"one":       func(n int) []string { return [][]string{{"b/2"}, nil}[n%2] },
		"two turns": func(n int) []string { return [][]string{{"b/2"}, {"a/1"}}[n%2] },
	} {
		t.Run(name, func(t *testing.T) {
			// Four fast retries at most per interval, or per hour when the interval is
			// shorter, on top of the scheduled collections (1 in 4h, 4 in an hour).
			for interval, most := range map[time.Duration]int{4 * time.Hour: (1+4)*6 + 1, 15 * time.Minute: (4+4)*24 + 1} {
				r := newRetryRun(t, interval, 24*time.Hour, down)
				if len(r.at) > most {
					t.Errorf("every %v: %d collections in a day: %v", interval, len(r.at), r.at)
				}
			}
		})
	}
}

func TestPortfolioSource_OneTimeoutIsRetriedSoonAndMovesNothing(t *testing.T) {
	// The first collection is good, the second (at the interval) times out.
	r := newRetryRun(t, 4*time.Hour, 4*time.Hour+30*time.Minute, func(n int) []string {
		if n == 1 {
			return []string{"b/2"}
		}
		return nil
	})
	full, partial := r.snapshots()
	if !slices.Equal(r.at, []int{0, 240, 245}) || full != 2 || partial != 0 {
		t.Fatalf("collections at %v, %d full and %d partial snapshots", r.at, full, partial)
	}
}
