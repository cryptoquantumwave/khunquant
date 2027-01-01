package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/providers"
)

// The source is told a class alone; a call that was not made keeps its own error.
func TestNewsFailures_TheSourceIsToldTheClass(t *testing.T) {
	clock := perceptiontest.NewClock(partialStart)
	f := &newsFailures{now: clock.Now, window: 5 * time.Minute}
	for want, err := range map[string]error{
		"deadline":   fmt.Errorf("call: %w", context.DeadlineExceeded),
		"rate_limit": errors.New("API request failed: status: 429 SECRET"),
		"auth":       &providers.FailoverError{Reason: providers.FailoverAuth, Wrapped: errors.New("SECRET")},
		"failed":     errors.New("SECRET"),
		"cut":        fmt.Errorf("antigravity: %w", providers.ErrAnswerCut),
	} {
		var call *sources.NewsCallError
		got := f.classify(turnNewsSearch, err)
		if !errors.As(got, &call) || call.Class != want || strings.Contains(got.Error(), "SECRET") {
			t.Errorf("%v: %v, want class %s", err, got, want)
		}
	}
	skipped := fmt.Errorf("%w (budget)", proactive.ErrTurnSkipped)
	if got := f.classify(turnNewsParse, skipped); got != skipped || f.classify(turnNewsParse, nil) != nil {
		t.Errorf("skipped: %v", got)
	}
	// One warning in a window.
	if f.due() {
		t.Error("warned twice in one run")
	}
	clock.Advance(5 * time.Minute)
	if !f.due() || f.due() {
		t.Error("the next run is warned about once")
	}
}
