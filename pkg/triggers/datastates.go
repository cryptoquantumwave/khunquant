package triggers

import (
	"slices"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception/calendar"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// dataStateSlack is how long after its period a portfolio read may still come: two early
// retries of an account that fails, and the time of the reads themselves.
const dataStateSlack = 12 * time.Minute

// DataStates says what v knows now of the sources data_stale watches and of the accounts of
// the portfolio. data_stale tells the owner about an account once a day at most, so what it
// last said is not what is so; this is. A source it cannot judge is left out.
func (c PortfolioConfig) DataStates(v worldmodel.View) proactive.DataView {
	out := proactive.DataView{Label: accountText}
	if c.StaleSources != nil {
		for _, src := range c.StaleSources() {
			if s, ok := c.sourceState(v, src); ok {
				out.States = append(out.States, s)
			}
		}
	}
	out.States = append(out.States, c.accountStates(v)...)
	return out
}

func (c PortfolioConfig) sourceState(v worldmodel.View, src StaleSource) (proactive.DataState, bool) {
	now := v.Now()
	market := src.Market
	if market == "" {
		market = calendar.Crypto
	}
	sv, ok := v.SourceState(src.Name)
	if !ok || src.ExpectedEvery <= 0 || src.Active != nil && !src.Active(v) || !c.open(market, now) {
		return proactive.DataState{}, false
	}
	out := proactive.DataState{Name: cleanKeyToken(src.Name)}
	limit := time.Duration(float64(src.ExpectedEvery) * DefaultStaleParams().Factor)
	need := staleUnreadableAfter
	if src.UnreadableAfter > 0 {
		need = src.UnreadableAfter
	}
	broken := sv.Degraded && !sv.Partial
	switch {
	case broken && sv.ConsecutiveDegraded >= need:
		out.Health, out.Since, out.Seen = proactive.DataUnreadable, sv.LastOKAt, sv.LastErrorAt
		// A source that reports a failure once is failing until it says otherwise.
		out.Current = src.UnreadableAfter > 0 || now.Sub(sv.LastErrorAt) <= limit
	case broken:
		return out, false // too few failures to say
	case !sv.LastOKAt.IsZero() && (src.FailuresOnly || now.Sub(sv.LastOKAt) <= limit):
		out.Health, out.Seen, out.Current = proactive.DataOK, sv.LastOKAt, true
	case !src.FailuresOnly && !sv.LastEventAt.IsZero() && now.Sub(sv.LastEventAt) > limit:
		out.Health, out.Since, out.Seen, out.Current = proactive.DataQuiet, sv.LastEventAt, sv.LastEventAt, true
	default:
		return out, false
	}
	return out, true
}

// accountStates reads the last snapshot, and over it the failures of the collections since
// that read no account at all, once there are as many as make the source unreadable. A
// collection that read some account and was discarded changes nothing: one failed read is
// not yet an account that cannot be read, and the next snapshot tells.
func (c PortfolioConfig) accountStates(v worldmodel.View) []proactive.DataState {
	now := v.Now()
	limit := c.snapshotEvery() + dataStateSlack
	state := func(name string, h proactive.DataHealth, since, seen time.Time) proactive.DataState {
		return proactive.DataState{
			Account: true, Name: name, Health: h, Since: since, Seen: seen,
			Current: !seen.IsZero() && now.Sub(seen) <= limit,
		}
	}
	byName := map[string]proactive.DataState{}
	if pf, ok := v.Portfolio(); ok {
		for _, a := range pf.Read {
			byName[a] = state(a, proactive.DataOK, pf.AccountSince[a], pf.At)
		}
		faults := notClosed(pf.Missing, pf.MissingClasses)
		for _, a := range pf.Missing {
			h := proactive.DataClosed
			if slices.Contains(faults, a) {
				h = proactive.DataUnreadable
			}
			byName[a] = state(a, h, pf.AccountSince[a], pf.At)
		}
	}
	if sv, ok := v.SourceState(worldmodel.PortfolioSource); ok && sv.Degraded && !sv.Partial &&
		!sv.SomeRead && sv.ConsecutiveDegraded >= staleUnreadableAfter {
		faults := failedAccounts(sv)
		for _, a := range sv.Failed {
			h := proactive.DataClosed
			if slices.Contains(faults, a) {
				h = proactive.DataUnreadable
			}
			var since time.Time
			if was, ok := byName[a]; ok && was.Health == h {
				since = was.Since
			}
			byName[a] = state(a, h, since, sv.LastErrorAt)
		}
	}
	out := make([]proactive.DataState, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b proactive.DataState) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	return out
}
