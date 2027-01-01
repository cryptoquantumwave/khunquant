package attention

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// The timing constants are chosen so that a message delivered after the longest
// wait in the lane, the longest composition and the longest delivery is still
// inside its pendingLease. A compose call is bounded as a whole (composeTimeout),
// so waiting for the model slot (proactive.ComposeQueueWait) does not lengthen it.
func TestLeaseMath_LongestDeliveryStaysInsideThePendingLease(t *testing.T) {
	if composeTimeout != proactive.ComposeTotal {
		t.Errorf("composeTimeout = %s, want the agent's ComposeTotal %s", composeTimeout, proactive.ComposeTotal)
	}
	if proactive.ComposeQueueWait >= proactive.ComposeTotal ||
		proactive.ComposeTotal-proactive.ComposeQueueWait < proactive.ComposeTotal/2 {
		t.Errorf("a note that waited the whole %s has %s left of %s: less than half",
			proactive.ComposeQueueWait, proactive.ComposeTotal-proactive.ComposeQueueWait, proactive.ComposeTotal)
	}
	worst := maxQueueAge + composeTimeout + deliverTimeout
	if worst+time.Minute > pendingLease {
		t.Errorf("maxQueueAge %s + composeTimeout %s + deliverTimeout %s = %s leaves %s of the %s lease, want at least 1m",
			maxQueueAge, composeTimeout, deliverTimeout, worst, pendingLease-worst, pendingLease)
	}
	// A retry does not compose and is scheduled only for a message younger than
	// maxQueueAge; the whole ordinary schedule (first try at the end of the default
	// 60s group window, then the delays) must fit under it (see retry.go).
	var sum time.Duration
	for _, d := range retryDelays {
		sum += d
	}
	if got := time.Minute + sum; got >= maxQueueAge {
		t.Errorf("the last ordinary try is at age %s, which is not under maxQueueAge %s", got, maxQueueAge)
	}
	if end := maxQueueAge + deliverTimeout + bookkeepTimeout; end >= pendingLease {
		t.Errorf("a retry started at maxQueueAge %s can run to %s, past the %s lease", maxQueueAge, end, pendingLease)
	}
	// The figures in the PR body: 6m + 1m30s + 1m30s = 9m.
	if worst != 9*time.Minute {
		t.Errorf("longest decision-to-delivery is %s, was 9m0s", worst)
	}
}

// A digest that waits as long as it may for its words, and then takes the longest delivery,
// is done well before it would be handed out again.
func TestLeaseMath_TheDigestIsNotHandedOutTwice(t *testing.T) {
	if worst := proactive.DigestVoiceTotal + deliverTimeout + bookkeepTimeout; worst+time.Minute > digestRetry {
		t.Errorf("the digest can take %s of the %s before it is handed out again", worst, digestRetry)
	}
}
