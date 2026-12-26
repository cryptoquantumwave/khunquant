package triggers

import (
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// A source judged by its reports alone has a long period of its own; a two-hour gap in the
// gateway is still a gap of the gateway, not the silence of the other sources.
func TestDataStale_FailuresOnlyDoesNotHideASuspension(t *testing.T) {
	r := sleepRig(t, func(c *PortfolioConfig) {
		inner := c.StaleSources
		c.StaleSources = func() []StaleSource {
			return append(inner(), StaleSource{Name: newsSource, ExpectedEvery: 3 * time.Hour, UnreadableAfter: 1, FailuresOnly: true})
		}
	})
	if cs := r.runAwake(noon, noon.Add(time.Hour)); len(cs) != 0 {
		t.Fatalf("a notice while running fine: %v", keys(cs))
	}
	wake := noon.Add(3 * time.Hour)
	if cs := r.eval(events.KindPerceptionClockSession, wake); len(cs) != 0 {
		t.Fatalf("the gap was counted as silence: %v", keys(cs))
	}
	// Its own report is an outage at once, also right after the gap.
	r.v.src[newsSource] = perception.SourceHealth{LastEventAt: wake}
	r.v.srcState[newsSource] = worldmodel.SourceView{
		Name: newsSource, Degraded: true, ConsecutiveDegraded: 1, Reason: perception.NewsSearchRefused, LastEventAt: wake, LastErrorAt: wake,
	}
	if c := mustOne(t, r.eval(events.KindPerceptionSourceHealth, wake.Add(time.Minute))); c.DedupKey != "data_stale:news:stale1" {
		t.Fatalf("%+v", c)
	}
}
