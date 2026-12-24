package dca

import "testing"

// The placement's "nothing filled yet" is not a fill report for an order a later
// read says is done without saying how much filled.
func TestMergeFill_DoneWithoutAQuantityIsUnknown(t *testing.T) {
	ack := Fill{OrderID: "1", Status: "open", Known: true}
	if got := mergeFill(ack, Fill{Status: "closed", Done: true}); got.Known || !got.Done {
		t.Errorf("done, no quantity: %+v", got)
	}
	if got := mergeFill(ack, Fill{Status: "canceled", Done: true, Known: true}); !got.Known || got.Filled != 0 {
		t.Errorf("done, proven empty: %+v", got)
	}
	part := Fill{Status: "open", Known: true, Filled: 2}
	if got := mergeFill(part, Fill{Status: "closed", Done: true}); !got.Known || got.Filled != 2 {
		t.Errorf("a fill already seen: %+v", got)
	}
}
