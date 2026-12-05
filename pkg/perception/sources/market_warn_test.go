package sources_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
)

const warnLine = "Market series not read"

// logTap collects what the logger writes while a test runs.
type logTap struct {
	mu sync.Mutex
	sb strings.Builder
}

func (l *logTap) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sb.Write(p)
}

func (l *logTap) lines(contains ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
outer:
	for _, ln := range strings.Split(l.sb.String(), "\n") {
		if !strings.Contains(ln, warnLine) {
			continue
		}
		for _, c := range contains {
			if !strings.Contains(ln, c) {
				continue outer
			}
		}
		n++
	}
	return n
}

func tapLogs(t *testing.T) *logTap {
	t.Helper()
	prev := logger.GetLevel()
	logger.SetLevel(logger.INFO)
	tap := &logTap{}
	logger.SetAdditionalWriter(tap)
	t.Cleanup(func() {
		logger.SetAdditionalWriter(nil)
		logger.SetLevel(prev)
	})
	return tap
}

// A price the source drops as too old is said once, as a WARN naming the series and the
// reason, and again only after warnEvery (10 minutes), not on every poll. Before the
// fix the drop was only a counter: an alert on that series never fired and the log was
// silent.
func TestMarketSource_StalePriceWarnsOncePerSeriesAndReasonThenAgain(t *testing.T) {
	tap := tapLogs(t)
	r := newRig(t, sources.MarketOptions{}, tickDemand("binance", "", "BTC/USDT", time.Minute))
	r.reader.tickers["BTC/USDT"] = tk(98000, r.clock.Now().Add(-time.Hour))
	r.start()
	for i := 0; i < 5; i++ {
		r.step(poll)
	}
	if st := r.src.Stats(); st.DroppedStale < 5 || st.TicksEmitted != 0 {
		t.Fatalf("stats = %+v, want a stale drop on every poll and no tick", st)
	}
	if n := tap.lines("stale_price", "BTC/USDT", "binance"); n != 1 {
		t.Fatalf("%d WARN lines in 6 polls, want exactly 1", n)
	}
	for i := 0; i < 8; i++ { // 13 minutes in
		r.step(poll)
	}
	if n := tap.lines("stale_price"); n != 2 {
		t.Fatalf("%d WARN lines after 13 minutes, want 2 (one per 10 minutes)", n)
	}
}

// A demand that no account can serve (the account may not read market data) is a WARN
// per series, not only the one INFO line per account.
func TestMarketSource_UnreadableDemandWarnsPerSeries(t *testing.T) {
	tap := tapLogs(t)
	clk := newRig(t, sources.MarketOptions{}).clock
	rd := newReader(clk)
	rs := &fakeReaders{
		byAcct: map[string]sources.MarketReader{},
		errs:   map[string]error{"": fmt.Errorf("account %q: %w", "Spot", sources.ErrNotPermitted)},
	}
	r := newRigWith(t, clk, rd, rs, sources.MarketOptions{},
		tickDemand("binance", "", "BTC/USDT", time.Minute), tickDemand("binance", "", "ETH/USDT", time.Minute))
	r.start()
	r.step(poll)
	r.step(poll)
	if rd.requests() != 0 {
		t.Fatalf("%d reads through an account that may not read", rd.requests())
	}
	if n := tap.lines("no_reader", "BTC/USDT", "market_data"); n != 1 {
		t.Fatalf("%d WARN lines for BTC/USDT, want 1", n)
	}
	if n := tap.lines("no_reader", "ETH/USDT"); n != 1 {
		t.Fatalf("%d WARN lines for ETH/USDT, want 1", n)
	}
}

// A failed read and the back-off that follows it are each said, for the series.
func TestMarketSource_FailedReadAndBackoffWarn(t *testing.T) {
	tap := tapLogs(t)
	r := newRig(t, sources.MarketOptions{}, tickDemand("binance", "", "BTC/USDT", time.Minute))
	r.reader.setFailure(fmt.Errorf("%w: HTTP 429", sources.ErrRateLimited))
	r.start()
	r.step(poll)
	if n := tap.lines("read_failed", "BTC/USDT"); n != 1 {
		t.Fatalf("%d read_failed lines, want 1", n)
	}
	if n := tap.lines("provider_backoff", "BTC/USDT"); n != 1 {
		t.Fatalf("%d provider_backoff lines, want 1", n)
	}
}
