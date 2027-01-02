package sources

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// fakeModel is the owner's model with a web search of its own.
type fakeModel struct {
	off   bool
	links map[string][]string
	err   error
	asked []string
}

func (m *fakeModel) Available() bool { return !m.off }

func (m *fakeModel) SearchNews(_ context.Context, symbol, kind, eventType string) ([]string, error) {
	if kind != "" {
		symbol += " " + kind
	}
	if eventType != "" {
		symbol += " " + eventType
	}
	m.asked = append(m.asked, symbol)
	return m.links[symbol], m.err
}

func modelRig(t *testing.T, assets []NewsAsset, mut func(*NewsOptions)) (*rig, *fakeModel) {
	t.Helper()
	m := &fakeModel{links: map[string][]string{}}
	return newRig(t, assets, func(o *NewsOptions) {
		o.Model = m
		if mut != nil {
			mut(o)
		}
	}), m
}

func noEngine(o *NewsOptions) { o.Search = nil }

var threeAssets = []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}, {Symbol: "ETH", Weight: 0.3, Held: true}, {Symbol: "SOL", Watched: true}}

// The model is asked for one asset a run, in turn, and what it cites is read like any
// result. Our own engine is not needed for that.
func TestNewsModel_OneSearchARunInTurn(t *testing.T) {
	r, m := modelRig(t, threeAssets, noEngine)
	m.links["BTC"] = []string{"https://a.example.com/1", "http://10.0.0.1/x", "https://b.sample.org/2"}
	r.fetch.pages = map[string]string{"https://a.example.com/1": "one", "https://b.sample.org/2": "two"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "down", "high", "hack", "Exchange hacked"), nil }
	for range 4 {
		r.src.Run(context.Background(), r.out)
	}
	if want := []string{"BTC", "ETH", "SOL", "BTC"}; !slices.Equal(m.asked, want) {
		t.Errorf("asked %v, want %v", m.asked, want)
	}
	items := r.out.items()
	if len(items) != 2 || items[1].Corroboration != 2 {
		t.Fatalf("items = %+v: want the two sites, the second confirming the first", items)
	}
	if !slices.Equal(r.fetch.calls, []string{"https://a.example.com/1", "https://b.sample.org/2"}) {
		t.Errorf("fetched %v", r.fetch.calls)
	}
}

// The model first, then our engine: for the asset the model failed or found nothing for, and
// for the assets it was not asked about.
func TestNewsModel_TheEngineCoversTheRest(t *testing.T) {
	for name, set := range map[string]func(*fakeModel){
		"the model has it":   func(m *fakeModel) { m.links["BTC"] = []string{"https://m.example.com/1"} },
		"the model fails":    func(m *fakeModel) { m.err = errors.New("timeout") },
		"the model has none": func(*fakeModel) {},
		"no budget for it":   func(m *fakeModel) { m.err = fmt.Errorf("%w (budget)", proactive.ErrTurnSkipped) },
		"the model cannot":   func(m *fakeModel) { m.off = true },
	} {
		t.Run(name, func(t *testing.T) {
			r, m := modelRig(t, threeAssets, nil)
			set(m)
			r.article("BTC", "https://e.example.com/btc", "x")
			r.article("ETH", "https://e.example.com/eth", "x")
			if got := r.healthOf(t); got != "ok" {
				t.Errorf("health %q", got)
			}
			want := []string{"BTC news|5", "ETH news|5", "SOL news|5"}
			if name == "the model has it" {
				want = want[1:]
			}
			if !slices.Equal(r.search.queries, want) {
				t.Errorf("our engine was asked %v, want %v", r.search.queries, want)
			}
			if wantAsked := map[bool]int{true: 0, false: 1}[m.off]; len(m.asked) != wantAsked {
				t.Errorf("the model was asked %v", m.asked)
			}
		})
	}
}

// The searches of a day are bounded by the parse limit of the day, counted apart from the
// parses and across restarts. A search the budget refused made no call and is not counted.
func TestNewsModel_BoundedByTheDay(t *testing.T) {
	r, m := modelRig(t, threeAssets, func(o *NewsOptions) { o.Search = nil; o.MaxParsesPerDay = 2 })
	m.err = proactive.ErrTurnSkipped
	for range 3 {
		r.src.Run(context.Background(), r.out)
	}
	if !slices.Equal(m.asked, []string{"BTC", "BTC", "BTC"}) {
		t.Fatalf("asked %v while the budget was spent, want the same asset until it had its turn", m.asked)
	}
	m.err, m.asked = nil, nil
	r.src.Run(context.Background(), r.out)
	again, m2 := modelRig(t, threeAssets, func(o *NewsOptions) { o.Search = nil; o.MaxParsesPerDay = 2; o.Seen = r.seen })
	for range 3 {
		again.src.Run(context.Background(), again.out)
	}
	if len(m.asked) != 1 || len(m2.asked) != 1 {
		t.Errorf("searches: %d, then %d after a restart; want 1 and 1", len(m.asked), len(m2.asked))
	}
	if n, _ := r.seen.Parses(context.Background(), "2026-10-19"); n != 0 {
		t.Errorf("the searches took %d of the day's parses", n)
	}
	again.clock.Advance(24 * time.Hour)
	again.src.Run(context.Background(), again.out)
	if len(m2.asked) != 2 {
		t.Error("the next day did not start again")
	}
}

// A way that fails is no outage while the other works, or was not tried.
func TestNewsModel_Health(t *testing.T) {
	links := []string{"https://a.example.com/1"}
	skipped := fmt.Errorf("%w (budget)", proactive.ErrTurnSkipped)
	for _, tc := range []struct {
		name   string
		engine bool
		refuse error // our engine's
		model  fakeModel
		want   []string // run by run
	}{
		{"the engine refuses, the model works", true, ErrNewsSearchRefused,
			fakeModel{links: map[string][]string{"BTC": links, "ETH": links, "SOL": links}}, []string{"ok", "ok"}},
		{"the engine refuses, the model has no budget", true, ErrNewsSearchRefused, fakeModel{err: skipped}, []string{"", "", "", ""}},
		{"both fail", true, ErrNewsSearchRefused, fakeModel{err: errors.New("SECRET")},
			[]string{"", perception.NewsModelSearchFailed, perception.NewsModelSearchFailed}},
		{"no engine, the model fails", false, nil, fakeModel{err: errors.New("SECRET")}, []string{"", perception.NewsModelSearchFailed}},
		{"the engine refuses, the model names no links", true, ErrNewsSearchRefused, fakeModel{},
			[]string{"", "", perception.NewsModelSearchEmpty}},
		{"the engine finds nothing, the model fails", true, nil, fakeModel{err: errors.New("x")}, []string{"", "", perception.NewsSearchEmpty}},
		{"the engine refuses, the model cannot search", true, ErrNewsSearchRefused, fakeModel{off: true}, []string{perception.NewsSearchRefused}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tap := tapNews(t)
			r := newRig(t, threeAssets, func(o *NewsOptions) {
				o.Model = &tc.model
				if !tc.engine {
					o.Search = nil
				}
			})
			r.search.err = tc.refuse
			for i, want := range tc.want {
				if got := r.healthOf(t); got != want {
					t.Errorf("run %d: health %q, want %q", i+1, got, want)
				}
			}
			if tap.count("SECRET") != 0 {
				t.Error("the provider's text is in the log")
			}
		})
	}
}

// A model whose backend refused the search is not asked again, and with no engine a run then
// asks nothing. That is an outage the owner is told of, not a quiet source.
func TestNewsModel_NothingLeftToSearchWith(t *testing.T) {
	r, m := modelRig(t, threeAssets, noEngine)
	m.err = errors.New("refused")
	if got := r.healthOf(t); got != "" {
		t.Errorf("the refusal itself: health %q", got)
	}
	m.off = true
	if got := r.healthOf(t); got != perception.NewsNoSearch {
		t.Errorf("health %q, want %q", got, perception.NewsNoSearch)
	}
	m.off, m.err = false, nil
	m.links["ETH"] = []string{"https://a.example.com/1"}
	if got := r.healthOf(t); got != "ok" {
		t.Errorf("after it came back: health %q", got)
	}
	// Nothing held and nothing watched is nothing to search for.
	idle, m2 := modelRig(t, nil, noEngine)
	m2.off = true
	if got := idle.healthOf(t); got != "" {
		t.Errorf("no assets: health %q", got)
	}
}

// With many assets the model is asked for one a run, so "no links" is said only once every
// asset had its turn.
func TestNewsModel_NoLinksIsJudgedOverAllAssets(t *testing.T) {
	var many []NewsAsset
	for i := range 5 {
		many = append(many, NewsAsset{Symbol: fmt.Sprintf("A%d", i), Weight: 0.1, Held: true})
	}
	r, _ := modelRig(t, many, noEngine)
	for i := 1; i <= 5; i++ {
		if got, want := r.healthOf(t), map[bool]string{true: perception.NewsModelSearchEmpty}[i == 5]; got != want {
			t.Errorf("run %d: health %q, want %q", i, got, want)
		}
	}
}

// An engine that refused is not asked again in the same run.
func TestNews_ARefusalEndsTheEngineForTheRun(t *testing.T) {
	r := newRig(t, threeAssets, nil)
	r.search.err = ErrNewsSearchRefused
	r.src.Run(context.Background(), r.out)
	if len(r.search.queries) != 1 {
		t.Errorf("asked %s after a refusal", strings.Join(r.search.queries, ", "))
	}
}

func TestNewsModel_ReadyWithoutAnEngine(t *testing.T) {
	r, _ := modelRig(t, nil, noEngine)
	if !r.src.ready() {
		t.Error("a source whose model can search is idle")
	}
}
