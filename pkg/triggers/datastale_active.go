package triggers

import (
	"sync"
	"time"
)

// activeSince remembers, per source, when data_stale first saw something depend on it.
//
// A source that makes no request while nothing demands it (the market source) is quiet
// by design until the first demand. Silence is therefore counted from when it became
// active, not from the process start: with an alert created fifteen minutes into a
// run, the first evaluation after it read "nothing received for 15 minutes" and
// announced an outage that had not begun. A source that stops being active forgets, so
// a later demand starts a new count.
//
// It is kept apart from the evaluation so that the resume rules of data_stale (which
// move t0) and this rule stay two separate lines in Evaluate.
type activeSince struct {
	mu sync.Mutex
	at map[string]time.Time
}

// note records the source's state at now and returns when it became active: the zero
// time for a source that is not active, and for one that has no Active func (always
// active: its silence counts from t0 only).
func (a *activeSince) note(name string, hasActive, active bool, now time.Time) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !hasActive || !active {
		delete(a.at, name)
		return time.Time{}
	}
	if a.at == nil {
		a.at = map[string]time.Time{}
	}
	since, ok := a.at[name]
	if !ok {
		since = now
		a.at[name] = since
	}
	return since
}

// notQuietBefore is the moment a source's silence may be counted from: the later of t0
// and when the source became active.
func notQuietBefore(t0, since time.Time) time.Time {
	if since.After(t0) {
		return since
	}
	return t0
}
