package providers

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

const (
	// MaxRetries is how many times one model call is made again after it failed.
	MaxRetries = 2
	// maxRetryAfter is the longest wait a provider may ask for that a turn sits out.
	maxRetryAfter = 15 * time.Second
	// minCallTime is the time a try must have left before the context's deadline: with
	// less, the turn is better ended while its caller can still do something else.
	minCallTime = 10 * time.Second

	// What a turn nobody is waiting on (WithPatience) sits out instead: more tries, a
	// longer wait a provider asks for, and a limit on all its waits together.
	patientRetries    = 4
	patientRetryAfter = 2 * time.Minute
	patientWaitBudget = 6 * time.Minute
)

// The waits before each new try, before jitter. Only a patient turn gets past the second.
var (
	momentaryWaits = [patientRetries]time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}
	timeoutWaits   = [patientRetries]time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}
)

type patienceKey struct{}

// patience counts what a patient turn has waited so far, over all its model calls.
type patience struct{ waited atomic.Int64 }

// WithPatience marks ctx as that of a turn nobody is waiting on, such as a scheduled
// job's: NextTry then waits longer for a busy model. Retry does not take it.
func WithPatience(ctx context.Context) context.Context {
	return context.WithValue(ctx, patienceKey{}, &patience{})
}

// Patient reports whether ctx was marked by WithPatience.
func Patient(ctx context.Context) bool { return patienceOf(ctx) != nil }

func patienceOf(ctx context.Context) *patience {
	p, _ := ctx.Value(patienceKey{}).(*patience)
	return p
}

// NextTry decides whether a model call that failed with err is made again under ctx, and
// after what wait. retries is how many times it has been made again already. reason is why
// the call failed, "" when that is not known; it is set whatever the decision.
//
// A momentary failure and a timeout are tried again. A fallback chain is run again only when
// at least one of its candidates failed for a moment: the others are in cooldown by then,
// and the chain skips them.
func NextTry(ctx context.Context, err error, retries int) (wait time.Duration, reason FailoverReason, ok bool) {
	p := patienceOf(ctx)
	tries, limit := MaxRetries, maxRetryAfter
	if p != nil {
		tries, limit = patientRetries, patientRetryAfter
	}
	reason, retryAfter, ok := worthAnother(err, limit)
	if !ok || ctx.Err() != nil || retries >= tries {
		return 0, reason, false
	}
	wait = momentaryWaits[retries]
	if reason == FailoverTimeout {
		wait = timeoutWaits[retries]
	}
	wait = max(wait, retryAfter)
	wait += rand.N(wait / 4) // never sooner than the provider asked
	if p != nil && time.Duration(p.waited.Load())+wait > patientWaitBudget {
		return 0, reason, false
	}
	if deadline, has := ctx.Deadline(); has && time.Until(deadline) < wait+minCallTime {
		return 0, reason, false
	}
	return wait, reason, true
}

// agentRunError marks the error of a provider whose one call is a whole run of another agent,
// which may have used tools of its own (a shell, files) before it failed. Such a call is
// never made again.
type agentRunError struct{ error }

func (e agentRunError) Unwrap() error { return e.error }

// markAgentRun is deferred by the Chat of such a provider.
func markAgentRun(err *error) {
	if *err != nil {
		*err = agentRunError{*err}
	}
}

func isAgentRun(err error) bool {
	var run agentRunError
	return errors.As(err, &run)
}

// waitsOut reports whether fe is worth another try for a caller that sits out a wait of
// up to limit: a momentary failure, or a busy model that asks for no longer than that. A
// spent allowance never is.
func waitsOut(fe *FailoverError, limit time.Duration) bool {
	if fe.Momentary {
		return true
	}
	busy := fe.Reason == FailoverOverloaded || fe.Reason == FailoverRateLimit
	if !busy || fe.RetryAfter <= maxRetryAfter || fe.RetryAfter > limit || fe.Wrapped == nil {
		return false
	}
	return !isAgentRun(fe.Wrapped) && !matchesAny(strings.ToLower(fe.Wrapped.Error()), spentPatterns)
}

func worthAnother(err error, limit time.Duration) (reason FailoverReason, retryAfter time.Duration, ok bool) {
	var fx *FallbackExhaustedError
	if errors.As(err, &fx) {
		for _, a := range fx.Attempts {
			after, why := a.Cooldown, a.Reason
			if a.Skipped {
				// Only a patient caller waits for a cooldown, its own or another turn's.
				if limit <= maxRetryAfter || after <= 0 || after > limit {
					continue
				}
			} else {
				var fe *FailoverError
				if !errors.As(a.Error, &fe) || !waitsOut(fe, limit) {
					continue
				}
				after, why = fe.RetryAfter, fe.Reason
			}
			if !ok || after < retryAfter {
				reason, retryAfter, ok = why, after, true
			}
		}
		if !ok {
			reason, _, _ = fx.DominantReason()
		}
		return reason, retryAfter, ok
	}
	var fe *FailoverError
	if !errors.As(err, &fe) {
		if fe = ClassifyError(err, "", ""); fe == nil {
			return "", 0, false
		}
	}
	timedOut := fe.Reason == FailoverTimeout && fe.RetryAfter <= limit && !isAgentRun(err)
	return fe.Reason, fe.RetryAfter, waitsOut(fe, limit) || timedOut
}

// WaitToRetry waits for d, or until ctx is done, whose error it then returns.
func WaitToRetry(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		if p := patienceOf(ctx); p != nil {
			p.waited.Add(int64(d))
		}
		return nil
	}
}

// Retry makes a model call, and makes it again after a momentary failure (NextTry), but not
// after a timeout, which has cost the caller enough. It is for a caller other than the agent
// loop, which has more to decide between two tries, and not for one that has tries of its own
// (the summaries of pkg/seahorse). component names the caller in the log.
//
// It takes no patience from ctx: it is called from inside a turn, with what the turn holds.
func Retry(ctx context.Context, component string, call func() (*LLMResponse, error)) (*LLMResponse, error) {
	ctx = context.WithValue(ctx, patienceKey{}, (*patience)(nil))
	for retries := 0; ; retries++ {
		resp, err := call()
		if err == nil {
			return resp, nil
		}
		wait, reason, ok := NextTry(ctx, err, retries)
		if !ok || reason == FailoverTimeout {
			return nil, err
		}
		LogRetry(component, err, reason, retries, wait)
		if werr := WaitToRetry(ctx, wait); werr != nil {
			return nil, werr
		}
	}
}

// LogRetry writes the one line a new try gets.
func LogRetry(component string, err error, reason FailoverReason, retries int, wait time.Duration) {
	logger.WarnCF(component, "Model call failed, trying again", map[string]any{
		"error":  err.Error(),
		"reason": string(reason),
		"retry":  retries + 1,
		"wait":   wait.Round(100 * time.Millisecond).String(),
	})
}
