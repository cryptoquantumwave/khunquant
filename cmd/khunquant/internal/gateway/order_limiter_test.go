package gateway

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/providers/broker"
)

// ownOrderLimiter gives the test an unused order limiter in place of the process-wide
// one, whose buckets outlive a test and refill by wall time. Call it before anything that
// may trade is started: cleanups run last in, first out, so the old limiter is then put
// back after that has stopped.
func ownOrderLimiter(t *testing.T) {
	t.Helper()
	prev := broker.DefaultLimiter
	broker.DefaultLimiter = broker.NewTokenBucketLimiter(5, time.Minute)
	t.Cleanup(func() { broker.DefaultLimiter = prev })
}
