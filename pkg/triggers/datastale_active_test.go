package triggers

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// The market source makes no request until something demands a price, so its silence
// before the first demand is not an outage. An alert created two hours into the run
// must not be met with "nothing received for 2 hours": the count starts at the first
// evaluation that sees the demand. (Observed: an alert made 15 minutes after start was
// answered 40 seconds later with a notice of a 15-minute silence.) A source that stays
// quiet after that is still called quiet, once the allowed silence has passed.
func TestDataStale_MarketSilenceCountsFromTheFirstDemand(t *testing.T) {
	d := perception.NewStaticDemands()
	r := marketRig(t, d)
	// The source has never spoken: no health record at all.
	r.eval(events.KindPerceptionClockSession, noon) // t0, nothing demanded
	if cs := r.eval(events.KindPerceptionClockSession, noon.Add(2*time.Hour)); len(cs) != 0 {
		t.Fatalf("a notice with nothing demanded: %v", keys(cs))
	}
	d.Set([]perception.Demand{btcAlert()})
	first := noon.Add(2*time.Hour + 40*time.Second)
	if cs := r.eval(events.KindPerceptionClockSession, first); len(cs) != 0 {
		t.Fatalf("a notice 40 seconds after the first demand, for silence that began before it: %v", keys(cs))
	}
	if cs := r.eval(events.KindPerceptionClockSession, first.Add(3*time.Minute)); len(cs) != 0 {
		t.Fatalf("a notice inside the allowed silence (3 periods) of the first demand: %v", keys(cs))
	}
	c := mustOne(t, r.eval(events.KindPerceptionClockSession, first.Add(4*time.Minute)))
	if c.Evidence["reason"] != "quiet" || c.Evidence["silent_seconds"] != int64(4*60) {
		t.Fatalf("a source that stays quiet after its first demand is called quiet from there: %+v", c.Evidence)
	}
}

// The same with a source that has spoken before: its last event is from before the
// demand went away, and the new demand starts a new count.
func TestDataStale_MarketSilenceRestartsWhenTheDemandReturns(t *testing.T) {
	d := perception.NewStaticDemands(btcAlert())
	r := marketRig(t, d)
	r.v.src = map[string]perception.SourceHealth{"market": {LastEventAt: noon}}
	r.eval(events.KindPerceptionClockSession, noon)
	d.Set(nil)
	r.eval(events.KindPerceptionClockSession, noon.Add(time.Minute)) // not active: forgotten
	d.Set([]perception.Demand{btcAlert()})
	back := noon.Add(time.Hour)
	if cs := r.eval(events.KindPerceptionClockSession, back); len(cs) != 0 {
		t.Fatalf("a notice at the moment the demand returned: %v", keys(cs))
	}
	mustOne(t, r.eval(events.KindPerceptionClockSession, back.Add(4*time.Minute)))
}

// A source with no Active func (portfolio) is always active: its silence still counts
// from the start of the build and nothing else.
func TestDataStale_ActiveSinceDoesNotTouchAlwaysActiveSources(t *testing.T) {
	var a activeSince
	t0 := noon
	if got := notQuietBefore(t0, a.note("portfolio", false, true, noon.Add(time.Hour))); !got.Equal(t0) {
		t.Fatalf("an always-active source's base = %v, want t0", got)
	}
	if got := notQuietBefore(t0, a.note("market", true, true, noon.Add(time.Hour))); !got.Equal(noon.Add(time.Hour)) {
		t.Fatalf("an activated source's base = %v, want the time it became active", got)
	}
	if got := notQuietBefore(t0, a.note("market", true, true, noon.Add(2*time.Hour))); !got.Equal(noon.Add(time.Hour)) {
		t.Fatalf("the base moved while the source stayed active: %v", got)
	}
	_ = worldmodel.SourceView{}
}
