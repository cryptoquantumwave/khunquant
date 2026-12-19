package sources

import (
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

// The reasons a demanded series is not read, in the WARN line's "reason" field. They are
// fixed words so that a log search finds them.
const (
	warnNoReader   = "no_reader"          // no demanded account may read market data, or the provider cannot
	warnBackoff    = "provider_backoff"   // the exchange pushed back and the provider is left alone
	warnBudget     = "read_budget"        // the source's own read budget ran out
	warnReadFailed = "read_failed"        // the exchange or the adapter returned an error
	warnStalePrice = "stale_price"        // the exchange's timestamp is too old for the price to be used
	warnBadPrice   = "bad_price"          // a missing, non-finite or non-positive number, or a timestamp from the future
	warnMissing    = "missing_from_batch" // a batch answer left the symbol out
)

// warnKey is one series and one reason: what warnSeries rate-limits on.
type warnKey struct {
	series seriesKey
	reason string
}

// warnSeries logs one WARN line saying that a series somebody demands was not read (or
// its price was not used), and why. It says it again for the same series and reason at
// most once in warnEvery, on the source's clock, so a price alert that cannot be
// watched is visible in the log without a line per poll. Before this the cases were
// counted and, except for one INFO line about a permission, never said: an owner whose
// alert never fired had nothing to read.
//
// The text it logs is the source's own wording plus, for a failed read, the bounded
// error label; it never carries a price or a credential.
func (s *MarketSource) warnSeries(k seriesKey, reason, detail string) {
	now := s.clock.Now()
	wk := warnKey{series: k, reason: reason}
	s.mu.Lock()
	last, seen := s.warned[wk]
	if seen && now.Sub(last) < warnEvery {
		s.mu.Unlock()
		return
	}
	s.warned[wk] = now
	s.mu.Unlock()
	fields := map[string]any{"provider": k.provider, "symbol": k.symbol, "reason": reason, "detail": detail}
	if k.kind == kindOHLCV {
		fields["timeframe"] = k.timeframe
	}
	logger.WarnCF("perception", "Market series not read: whatever waits on this price is not being judged", fields)
}

// warnEach is warnSeries for every target of a batch.
func (r *providerRun) warnEach(ts []target, reason, detail string) {
	for _, t := range ts {
		r.s.warnSeries(t.key, reason, detail)
	}
}
