package bitkub

import (
	"slices"
	"strconv"
	"sync"
	"testing"
)

func TestSideMemory_Bounded(t *testing.T) {
	b := &BitkubExchange{apiKey: "bounded"}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range sideMemorySize {
				id := strconv.Itoa(w*sideMemorySize + i)
				b.rememberSide("SUI_THB", id, "sell")
				b.sidesFor("SUI_THB", id)
			}
		})
	}
	wg.Wait()
	b.rememberSide("SUI_THB", "last", "sell")
	placedSides.Lock()
	kept, queued := len(placedSides.m), len(placedSides.order)
	placedSides.Unlock()
	if kept != sideMemorySize || queued != sideMemorySize {
		t.Errorf("kept %d, queued %d, want %d", kept, queued, sideMemorySize)
	}
	if got := b.sidesFor("sui_thb", "last"); !slices.Equal(got, []string{"sell"}) {
		t.Errorf("the newest: %v", got)
	}
}
