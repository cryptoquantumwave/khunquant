package providers

import (
	"context"
	"errors"
	"math/rand/v2"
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
)

// The waits before the first and the second new try, before jitter.
var (
	momentaryWaits = [MaxRetries]time.Duration{2 * time.Second, 5 * time.Second}
	timeoutWaits   = [MaxRetries]time.Duration{5 * time.Second, 10 * time.Second}
)

// NextTry decides whether a model call that failed with err is made again under ctx, and
// after what wait. retries is how many times it has been made again already. reason is why
// the call failed, "" when that is not known; it is set whatever the decision.
//
// A momentary failure and a timeout are tried again. A fallback chain is run again only when
// at least one of its candidates failed for a moment: the others are in cooldown by then,
// and the chain skips them.
func NextTry(ctx context.Context, err error, retries int) (wait time.Duration, reason FailoverReason, ok bool) {
	reason, retryAfter, ok := worthAnother(err)
	if !ok || ctx.Err() != nil || retries >= MaxRetries {
		return 0, reason, false
	}
	wait = momentaryWaits[retries]
	if reason == FailoverTimeout {
		wait = timeoutWaits[retries]
	}
	wait = max(wait, retryAfter)
	wait += rand.N(wait / 4) // never sooner than the provider asked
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

func worthAnother(err error) (reason FailoverReason, retryAfter time.Duration, ok bool) {
	var fx *FallbackExhaustedError
	if errors.As(err, &fx) {
		for _, a := range fx.Attempts {
			var fe *FailoverError
			if a.Skipped || !errors.As(a.Error, &fe) || !fe.Momentary {
				continue
			}
			if !ok || fe.RetryAfter < retryAfter {
				reason, retryAfter, ok = fe.Reason, fe.RetryAfter, true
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
	timedOut := fe.Reason == FailoverTimeout && fe.RetryAfter <= maxRetryAfter && !isAgentRun(err)
	return fe.Reason, fe.RetryAfter, fe.Momentary || timedOut
}

// WaitToRetry waits for d, or until ctx is done, whose error it then returns.
func WaitToRetry(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Retry makes a model call, and makes it again after a momentary failure (NextTry), but not
// after a timeout, which has cost the caller enough. It is for a caller other than the agent
// loop, which has more to decide between two tries, and not for one that has tries of its own
// (the summaries of pkg/seahorse). component names the caller in the log.
func Retry(ctx context.Context, component string, call func() (*LLMResponse, error)) (*LLMResponse, error) {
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
