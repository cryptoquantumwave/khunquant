package triggers

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

// Creates made at the same moment leave one spec.
func TestRegistry_AddUnlessIsOneStep(t *testing.T) {
	ctx := context.Background()
	r := newEnv(t, tickFactory(fires(testKind))).r
	spec := Spec{Kind: testKind, Mode: ModeLive, Origin: "tool:test"}
	var added atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok, err := r.AddUnless(ctx, spec, func(s Spec) bool { return s.Origin == spec.Origin })
			if err != nil {
				t.Error(err)
			}
			if ok {
				added.Add(1)
			}
		}()
	}
	wg.Wait()
	list, err := r.List(ctx, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if added.Load() != 1 || len(list) != 1 {
		t.Fatalf("added %d, stored %d, want 1", added.Load(), len(list))
	}
}
