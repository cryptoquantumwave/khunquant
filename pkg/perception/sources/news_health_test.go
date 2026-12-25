package sources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// newsWarnings collects the log lines about the news searches.
type newsWarnings struct {
	mu sync.Mutex
	sb strings.Builder
}

func (l *newsWarnings) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sb.Write(p)
}

func (l *newsWarnings) count(what string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.sb.String(), what)
}

func tapNews(t *testing.T) *newsWarnings {
	t.Helper()
	prev := logger.GetLevel()
	logger.SetLevel(logger.INFO)
	tap := &newsWarnings{}
	logger.SetAdditionalWriter(tap)
	t.Cleanup(func() {
		logger.SetAdditionalWriter(nil)
		logger.SetLevel(prev)
	})
	return tap
}

// healthOf runs the source once and returns what it said of its health: "", "ok" or the
// reason it is degraded.
func (r *rig) healthOf(t *testing.T) string {
	t.Helper()
	before := len(r.out.health)
	r.src.Run(context.Background(), r.out)
	said := ""
	for _, ev := range r.out.health[before:] {
		p, ok := ev.Payload.(SourceHealthPayload)
		if !ok || p.Source != NewsName || ev.Source.Name != NewsName || ev.TrustLevel() != proactive.TrustSystem || said != "" {
			t.Fatalf("health event %+v", ev)
		}
		if said = p.State; said == "degraded" {
			said = p.Reason
		}
	}
	return said
}

var twoAssets = []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}, {Symbol: "ETH", Weight: 0.3, Held: true}}

func TestNews_ARefusedSearchIsReportedAtOnceAndLoggedOnce(t *testing.T) {
	tap := tapNews(t)
	r := newRig(t, twoAssets, nil)
	r.search.err = fmt.Errorf("wrapped, with SECRET page text: %w", ErrNewsSearchRefused)
	for i := 1; i <= 4; i++ {
		if got := r.healthOf(t); got != perception.NewsSearchRefused {
			t.Fatalf("run %d: health %q, want the refusal", i, got)
		}
		if h := r.src.Health(); h.ConsecutiveErrors != i || h.LastError != perception.NewsSearchRefused {
			t.Fatalf("run %d: %+v", i, h)
		}
	}
	if n := tap.count(perception.NewsSearchRefused); n != 1 || tap.count("WRN") != 1 {
		t.Errorf("%d log lines with the reason, want one WARN", n)
	}
	if tap.count("SECRET") != 0 {
		t.Error("the provider's text is in the log")
	}

	r.search.err = nil
	r.article("BTC", "https://news.example.com/a", "x")
	if got := r.healthOf(t); got != "ok" {
		t.Errorf("health after a search that worked = %q", got)
	}
	if h := r.src.Health(); h.ConsecutiveErrors != 0 {
		t.Errorf("health = %+v", h)
	}
	// A new outage is said again.
	r.search.err = ErrNewsSearchRefused
	r.healthOf(t)
	if n := tap.count(perception.NewsSearchRefused); n != 2 {
		t.Errorf("%d log lines after a second outage, want 2", n)
	}
}

func TestNews_OneFailedRunIsNotAnOutage(t *testing.T) {
	tap := tapNews(t)
	r := newRig(t, twoAssets, nil)
	r.search.err = errors.New("timeout")
	if got := r.healthOf(t); got != "" {
		t.Errorf("one failed run was reported: %q", got)
	}
	for range 2 {
		if got := r.healthOf(t); got != perception.NewsSearchFailed {
			t.Errorf("failed runs in a row: health %q", got)
		}
	}
	if n := tap.count(perception.NewsSearchFailed); n != 1 {
		t.Errorf("%d log lines, want 1", n)
	}
}

func TestNews_NoLinksRunAfterRunIsNotWorking(t *testing.T) {
	r := newRig(t, twoAssets, nil)
	for i, want := range []string{"", "", perception.NewsSearchEmpty, perception.NewsSearchEmpty} {
		if got := r.healthOf(t); got != want {
			t.Errorf("run %d without links: health %q, want %q", i+1, got, want)
		}
	}
	// One asset with a link is enough, and so is a link that was read before.
	r.article("ETH", "https://news.example.com/a", "x")
	for range 2 {
		if got := r.healthOf(t); got != "ok" {
			t.Errorf("health with a link = %q", got)
		}
	}
	delete(r.search.results, "ETH")
	if got := r.healthOf(t); got != "" {
		t.Errorf("the count did not start again: %q", got)
	}
}

// A run that asked nothing proves nothing: it neither ends an outage nor starts one.
func TestNews_ARunThatAsksNothingLeavesTheHealth(t *testing.T) {
	assets := twoAssets
	r := newRig(t, nil, func(o *NewsOptions) { o.Assets = func(context.Context) []NewsAsset { return assets } })
	r.search.err = ErrNewsSearchRefused
	r.healthOf(t)
	assets = nil
	if got := r.healthOf(t); got != "" || r.src.Health().ConsecutiveErrors != 1 {
		t.Errorf("a run without assets said %q (%+v)", got, r.src.Health())
	}
}

// Stopping the gateway in the middle of a run is not a failure of the searches.
func TestNews_AStoppedRunIsNotJudged(t *testing.T) {
	r := newRig(t, twoAssets, nil)
	ctx, cancel := context.WithCancel(context.Background())
	r.src.o.Search = newsSearchFunc(func(context.Context, string, int) ([]string, error) {
		cancel()
		return nil, ErrNewsSearchRefused
	})
	r.src.Run(ctx, r.out)
	if len(r.out.health) != 0 || r.src.Health().ConsecutiveErrors != 0 {
		t.Errorf("a stopped run was judged: %+v, %d events", r.src.Health(), len(r.out.health))
	}
}

type newsSearchFunc func(context.Context, string, int) ([]string, error)

func (f newsSearchFunc) Search(ctx context.Context, q string, n int) ([]string, error) {
	return f(ctx, q, n)
}
