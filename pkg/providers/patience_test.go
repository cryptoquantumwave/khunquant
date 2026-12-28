package providers

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

var errBusyForAMinute = errors.New("API request failed:\n  Status: 503 (retry after 60s)\n  Body:   later")

// The body OpenRouter sends once the free requests of the day are used up.
const spentDayBody = `{"error":{"message":"Rate limit exceeded: free-models-per-day. Add 10 credits to unlock ` +
	`1000 free model requests per day","code":429,"metadata":{"headers":{"X-RateLimit-Limit":"50",` +
	`"X-RateLimit-Remaining":"0","X-RateLimit-Reset":"1798416000000"}}}}`

func TestNextTry_APatientTurnWaitsForABusyModel(t *testing.T) {
	plain, patient := context.Background(), WithPatience(context.Background())
	for name, tc := range map[string]struct {
		err            error
		plain, patient bool
	}{
		"busy, a minute":  {errBusyForAMinute, false, true},
		"limit, a minute": {errors.New("429 rate limit (retry after 60s)"), false, true},
		"two minutes":     {errors.New("status: 503 (retry after 120s)"), false, true},
		"longer":          {errors.New("status: 503 (retry after 121s)"), false, false},
		"usage limit":     {errors.New("429 usage_limit_reached (retry after 60s)"), false, false},
		"day spent":       {errors.New("Status: 429\n  Body: " + spentDayBody), false, false},
		"day spent, says when": {errors.New("Status: 429 (retry after 60s)\n  Body: " + spentDayBody), false, false},
		"limit per minute": {errors.New("429 Rate limit exceeded: free-models-per-min (retry after 10s)"), true, true},
		"auth":             {errors.New("authentication failed (401)"), false, false},
	} {
		for label, ctx := range map[string]context.Context{"plain": plain, "patient": patient} {
			want := tc.plain
			if label == "patient" {
				want = tc.patient
			}
			if _, _, ok := NextTry(ctx, tc.err, 0); ok != want {
				t.Errorf("%s, %s: again = %v, want %v", name, label, ok, want)
			}
		}
	}
}

func TestNextTry_APatientTurnHasFourTries(t *testing.T) {
	busy := errors.New("status: 503")
	ctx := WithPatience(context.Background())
	for retries := range 4 {
		if _, _, ok := NextTry(ctx, busy, retries); !ok {
			t.Errorf("patient try %d refused", retries+1)
		}
	}
	if _, _, ok := NextTry(ctx, busy, 4); ok {
		t.Error("a fifth try")
	}
	if _, _, ok := NextTry(context.Background(), busy, MaxRetries); ok {
		t.Error("a third try for a person's turn")
	}
}

func TestNextTry_PatienceHasAnEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := WithPatience(context.Background())
		busy := errors.New("status: 503 (retry after 120s)")
		var all time.Duration
		for range 10 {
			wait, _, ok := NextTry(ctx, busy, 0) // each model call of the turn starts at 0
			if !ok {
				break
			}
			if err := WaitToRetry(ctx, wait); err != nil {
				t.Fatal(err)
			}
			all += wait
		}
		if all < 4*time.Minute || all > 6*time.Minute {
			t.Errorf("waited %s in all, want at most 6m", all)
		}
	})
}

func TestNextTry_PatienceKeepsToTheDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(WithPatience(context.Background()), 65*time.Second)
	defer cancel()
	if _, _, ok := NextTry(ctx, errBusyForAMinute, 0); ok {
		t.Error("a wait that leaves no time for the call")
	}
}

func TestRetry_TakesNoPatience(t *testing.T) {
	calls := 0
	_, err := Retry(WithPatience(context.Background()), "test", func() (*LLMResponse, error) {
		calls++
		return nil, errBusyForAMinute
	})
	if err == nil || calls != 1 {
		t.Errorf("%d calls, %v; want the one call", calls, err)
	}
}

// The chain must not put a candidate in cooldown that the patient caller then waits for.
func TestFallbackChain_APatientTurnFindsTheCandidateAgain(t *testing.T) {
	for name, patient := range map[string]bool{"patient": true, "plain": false} {
		ctx := context.Background()
		if patient {
			ctx = WithPatience(ctx)
		}
		chain := NewFallbackChain(NewCooldownTracker())
		calls := 0
		run := func(context.Context, string, string) (*LLMResponse, error) {
			calls++
			if calls == 1 {
				return nil, errBusyForAMinute
			}
			return &LLMResponse{Content: "ok"}, nil
		}
		candidates := []FallbackCandidate{{Provider: "a", Model: "m"}}
		_, err := chain.Execute(ctx, candidates, run)
		if _, _, again := NextTry(ctx, err, 0); again != patient {
			t.Errorf("%s: again = %v", name, again)
		}
		_, err = chain.Execute(ctx, candidates, run)
		if (err == nil) != patient {
			t.Errorf("%s: the second run of the chain: %v", name, err)
		}
	}
}
