package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/attention"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// heldRunner keeps a turn that may wait until its context ends, and answers any other.
type heldRunner struct {
	reqs    chan TurnRequest
	release chan struct{} // when closed, a waiting turn answers too
}

func (r *heldRunner) RunProactiveTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	r.reqs <- req
	if req.QueueWait > 0 {
		select {
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		case <-r.release:
		}
	}
	return notifyText("Something for you."), nil
}

func patient() attention.Message {
	m := template()
	m.Digest, m.QueueWait, m.TurnDeadline = true, proactive.DigestQueueWait, proactive.DigestTurnDeadline
	return m
}

// A turn that may wait is asked for with its limits, and gives way at once to any other:
// one already running, and one that holds the composer before it.
func TestComposer_TheDigestGivesWay(t *testing.T) {
	r := &heldRunner{reqs: make(chan TurnRequest, 8), release: make(chan struct{})}
	c := NewComposer(r)
	gone := make(chan error, 1)
	go func() {
		_, err := c.Compose(context.Background(), patient(), escalateItems())
		gone <- err
	}()
	if req := <-r.reqs; req.QueueWait != proactive.DigestQueueWait || req.Deadline != proactive.DigestTurnDeadline {
		t.Fatalf("limits = %s, %s", req.QueueWait, req.Deadline)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	m, err := c.Compose(ctx, template(), escalateItems())
	if err != nil || m.Note == "" {
		t.Fatalf("the other message: %v, %+v", err, m)
	}
	if req := <-r.reqs; req.QueueWait != 0 || req.Deadline != 0 {
		t.Errorf("the other message was given the digest's limits: %+v", req)
	}
	if err := <-gone; !errors.Is(err, proactive.ErrGaveWay) {
		t.Errorf("the digest's turn: %v", err)
	}
	// Alone again, it is written.
	close(r.release)
	if m, err := c.Compose(context.Background(), patient(), escalateItems()); err != nil || m.Note == "" {
		t.Errorf("%v, %+v", err, m)
	}
}
