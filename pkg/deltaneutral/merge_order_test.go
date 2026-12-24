package deltaneutral

import "testing"

// The placement's "nothing filled yet" is not a fill report for an order a later
// read says is done without saying how much filled.
func TestMergeOrder_DoneWithoutAQuantityIsUnknown(t *testing.T) {
	ack := Order{ID: "1", Status: "open", FilledKnown: true}
	if got := mergeOrder(ack, Order{Status: "closed", Done: true}); got.FilledKnown || !got.Done {
		t.Errorf("done, no quantity: %+v", got)
	}
	if got := mergeOrder(ack, Order{Status: "canceled", Done: true, FilledKnown: true}); !got.FilledKnown || got.Filled != 0 {
		t.Errorf("done, proven empty: %+v", got)
	}
}
