package worldmodel

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func candleClosed(at time.Time, trust proactive.Trust) events.Event {
	return events.Event{
		ID: "c", Kind: events.KindPerceptionMarketCandleClosed, Time: at,
		Source:  events.Source{Component: "perception", Name: "market"},
		Payload: "bars",
		Trust:   events.TrustPtr(trust),
	}
}

// A closed candle is the market source speaking, though the model keeps no candle.
func TestApply_ClosedCandleMarksTheSourceHeard(t *testing.T) {
	s := newMemStore(t, newClock())
	apply(t, s, candleClosed(t0, proactive.TrustUntrusted))
	if _, ok := s.View().Source("market"); ok {
		t.Fatal("an untrusted candle counted")
	}
	d := apply(t, s, candleClosed(t0, proactive.TrustExchange))
	if !d.Empty() || d.Payload != "bars" {
		t.Fatalf("diff = %+v", d)
	}
	sv, ok := s.View().SourceState("market")
	if !ok || !sv.LastEventAt.Equal(t0) || !sv.LastOKAt.Equal(t0) {
		t.Fatalf("source = %+v, %v", sv, ok)
	}
}
