package triggers

import (
	"maps"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

func statesByName(v proactive.DataView, accounts bool) map[string]proactive.DataState {
	out := map[string]proactive.DataState{}
	for _, s := range v.States {
		if s.Account == accounts {
			name := s.Name
			s.Name, s.Account = "", false
			out[name] = s
		}
	}
	return out
}

func TestDataStates_Accounts(t *testing.T) {
	at, since := noon.Add(-10*time.Minute), noon.Add(-6*time.Hour)
	const okx, set, wb = "okx/OKX Main", "settrade/SET Main", "webull/main"
	snapshot := func(at time.Time) *worldmodel.PortfolioView {
		return &worldmodel.PortfolioView{
			At: at, Read: []string{okx}, Missing: []string{set, wb},
			MissingClasses: map[string]perception.FailureClass{set: perception.FailMarketClosed},
			AccountSince:   map[string]time.Time{okx: since},
		}
	}
	failing := worldmodel.SourceView{
		Degraded: true, Failed: []string{okx, wb}, LastErrorAt: noon.Add(-time.Minute), ConsecutiveDegraded: 3,
		FailedClasses: map[string]perception.FailureClass{okx: perception.FailUnreachable},
	}
	partial, someRead, once := failing, failing, failing
	partial.Partial = true
	someRead.SomeRead, someRead.ConsecutiveDegraded = true, 0
	once.ConsecutiveDegraded = 1
	asSaved := map[string]proactive.DataState{
		okx: {Health: proactive.DataOK, Current: true, Since: since, Seen: at},
		set: {Health: proactive.DataClosed, Current: true, Seen: at},
		wb:  {Health: proactive.DataUnreadable, Current: true, Seen: at},
	}
	for _, tc := range []struct {
		name string
		pf   *worldmodel.PortfolioView
		sv   worldmodel.SourceView
		want map[string]proactive.DataState
	}{
		{"a partial snapshot", snapshot(at), partial, asSaved},
		{"an account failed once in a collection that read another", snapshot(at), someRead, asSaved},
		{"one collection read nothing", snapshot(at), once, asSaved},
		{"nothing can be read since the snapshot", snapshot(at), failing, map[string]proactive.DataState{
			okx: {Health: proactive.DataUnreadable, Current: true, Seen: failing.LastErrorAt},
			set: {Health: proactive.DataClosed, Current: true, Seen: at},
			wb:  {Health: proactive.DataUnreadable, Current: true, Seen: failing.LastErrorAt},
		}},
		{"a snapshot from before the gateway stopped", snapshot(noon.Add(-9 * time.Hour)), worldmodel.SourceView{}, map[string]proactive.DataState{
			okx: {Health: proactive.DataOK, Since: since, Seen: noon.Add(-9 * time.Hour)},
			set: {Health: proactive.DataClosed, Seen: noon.Add(-9 * time.Hour)},
			wb:  {Health: proactive.DataUnreadable, Seen: noon.Add(-9 * time.Hour)},
		}},
		{"nothing read yet", nil, worldmodel.SourceView{}, map[string]proactive.DataState{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := &pfView{now: noon, pf: tc.pf, srcState: map[string]worldmodel.SourceView{worldmodel.PortfolioSource: tc.sv}}
			view := PortfolioConfig{SnapshotEvery: 15 * time.Minute}.DataStates(v)
			if got := statesByName(view, true); !maps.Equal(got, tc.want) {
				t.Fatalf("got  %+v\nwant %+v", got, tc.want)
			}
			if got := view.Label(okx); got != "OKX Main (OKX)" {
				t.Fatalf("label %q", got)
			}
		})
	}
}

func TestDataStates_Sources(t *testing.T) {
	ago := func(d time.Duration) time.Time { return noon.Add(-d) }
	every := 15 * time.Minute
	for _, tc := range []struct {
		name string
		src  StaleSource
		sv   worldmodel.SourceView
		want *proactive.DataState
	}{
		{"working", StaleSource{}, worldmodel.SourceView{LastOKAt: ago(5 * time.Minute)},
			&proactive.DataState{Health: proactive.DataOK, Current: true, Seen: ago(5 * time.Minute)}},
		{"quiet", StaleSource{}, worldmodel.SourceView{LastOKAt: ago(2 * time.Hour), LastEventAt: ago(2 * time.Hour)},
			&proactive.DataState{Health: proactive.DataQuiet, Current: true, Since: ago(2 * time.Hour), Seen: ago(2 * time.Hour)}},
		{"unreadable", StaleSource{}, worldmodel.SourceView{Degraded: true, ConsecutiveDegraded: 3, LastOKAt: ago(time.Hour), LastErrorAt: ago(time.Minute)},
			&proactive.DataState{Health: proactive.DataUnreadable, Current: true, Since: ago(time.Hour), Seen: ago(time.Minute)}},
		{"too few failures to say", StaleSource{}, worldmodel.SourceView{Degraded: true, ConsecutiveDegraded: 1, LastOKAt: ago(time.Hour), LastErrorAt: ago(time.Minute)}, nil},
		{"one report stands until the source says otherwise", StaleSource{UnreadableAfter: 1},
			worldmodel.SourceView{Degraded: true, ConsecutiveDegraded: 1, LastErrorAt: ago(9 * time.Hour)},
			&proactive.DataState{Health: proactive.DataUnreadable, Current: true, Seen: ago(9 * time.Hour)}},
		{"partial is working", StaleSource{}, worldmodel.SourceView{Degraded: true, Partial: true, LastOKAt: ago(5 * time.Minute)},
			&proactive.DataState{Health: proactive.DataOK, Current: true, Seen: ago(5 * time.Minute)}},
		{"a source with no rhythm of its own", StaleSource{FailuresOnly: true}, worldmodel.SourceView{LastOKAt: ago(9 * time.Hour), LastEventAt: ago(9 * time.Hour)},
			&proactive.DataState{Health: proactive.DataOK, Current: true, Seen: ago(9 * time.Hour)}},
		{"nothing depends on it", StaleSource{Active: func(worldmodel.View) bool { return false }}, worldmodel.SourceView{LastOKAt: ago(time.Minute)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.src.Name, tc.src.ExpectedEvery = "s", every
			cfg := PortfolioConfig{StaleSources: func() []StaleSource { return []StaleSource{tc.src} }}
			v := &pfView{now: noon, srcState: map[string]worldmodel.SourceView{"s": tc.sv}}
			got, ok := statesByName(cfg.DataStates(v), false)["s"]
			if ok != (tc.want != nil) || ok && got != *tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, ok, tc.want)
			}
		})
	}
}
