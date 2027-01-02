package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/config"
	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/perceptiontest"
	"github.com/cryptoquantumwave/khunquant/pkg/perception/sources"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
	"github.com/cryptoquantumwave/khunquant/pkg/tools"
	"github.com/cryptoquantumwave/khunquant/pkg/triggers"
	"github.com/cryptoquantumwave/khunquant/pkg/worldmodel"
)

// newsRun drives the real news source, search adapter, world model and data_stale trigger.
type newsRun struct {
	t      *testing.T
	clock  *perceptiontest.Clock
	store  *worldmodel.Store
	src    *sources.News
	tr     triggers.Trigger
	state  []byte
	thai   bool
	answer *tools.ToolResult // of every search by our engine; nil: there is no engine
	model  *newsRunModel     // the owner's model, when it can search
	cands  []proactive.Candidate

	searches int // the day's limit, 1 when unset
}

func newsOnConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.DefaultConfig()
	compose(liveWithPerception(), withTriggers(config.ProactiveModeLive), withCognitionOn, withNews)(cfg)
	if e := cfg.Proactive.Effective(); !e.News {
		t.Fatalf("news is not in effect: %+v", e)
	}
	return cfg
}

func newNewsRun(t *testing.T) *newsRun {
	t.Helper()
	r := &newsRun{t: t, clock: perceptiontest.NewClock(partialStart)}
	r.restart()
	return r
}

// restart builds everything again, as a restart of the gateway does: only the trigger's own
// state is kept.
func (r *newsRun) restart() {
	r.t.Helper()
	var err error
	if r.store, err = worldmodel.NewStore(context.Background(), nil, r.clock); err != nil {
		r.t.Fatal(err)
	}
	pc := portfolioConfig(assemblyDeps{Cfg: newsOnConfig(r.t)})
	pc.Language = func() string {
		if r.thai {
			return "th"
		}
		return "en"
	}
	if r.tr, err = triggers.PortfolioFactories(pc)[triggers.KindDataStale](triggers.Spec{
		ID: "pf", Kind: triggers.KindDataStale, Mode: triggers.ModeLive, Origin: "test", Params: []byte(`{}`),
	}); err != nil {
		r.t.Fatal(err)
	}
	r.src = sources.NewNews(sources.NewsOptions{
		Model: r.model, Search: newsSearcher{t: r}, Fetch: newsFetcher{}, Complete: &recordingCompleter{},
		Seen: &memNewsSeen{seen: map[string]bool{}}, Clock: r.clock,
		Assets:          func(context.Context) []sources.NewsAsset { return []sources.NewsAsset{{Symbol: "BTC", Weight: 1}} },
		MaxParsesPerRun: 1, MaxParsesPerDay: max(r.searches, 1),
	})
}

// newsRunModel answers every news search of the owner's model; nil cannot search.
type newsRunModel struct {
	links []string
	err   error
}

func (m *newsRunModel) Available() bool { return m != nil }

func (m *newsRunModel) SearchNews(context.Context, string, string, string) ([]string, error) {
	return m.links, m.err
}

// Execute is the web_search tool.
func (r *newsRun) Execute(context.Context, map[string]any) *tools.ToolResult { return r.answer }

func (r *newsRun) Emit(ev events.Event) {
	d, err := r.store.Apply(context.Background(), ev)
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.Contains(r.tr.Kinds(), ev.Kind) {
		return
	}
	st := &triggers.State{Raw: r.state}
	cs, err := r.tr.Evaluate(context.Background(), r.store.View(), d, st)
	if err != nil {
		r.t.Fatal(err)
	}
	if st.Dirty {
		r.state = st.Raw
	}
	r.cands = append(r.cands, cs...)
}
func (r *newsRun) EmitLatest(ev events.Event)           { r.Emit(ev) }
func (r *newsRun) EmitNonBlocking(ev events.Event) bool { r.Emit(ev); return true }

// other is an event of another source: data_stale is evaluated on those too.
func (r *newsRun) other() {
	r.Emit(events.Event{
		ID: "e", Kind: events.KindPerceptionClockSession, Time: r.clock.Now(),
		Source: events.Source{Component: "perception", Name: "clock"}, Payload: map[string]any{},
		Trust: events.TrustPtr(proactive.TrustSystem),
	})
}

// runs makes n runs, 3 hours apart, with events of other sources in between.
func (r *newsRun) runs(n int) []proactive.Candidate {
	r.cands = nil
	for range n {
		r.src.Run(context.Background(), r)
		for range 12 {
			r.clock.Advance(15 * time.Minute)
			r.other()
		}
	}
	return r.cands
}

var (
	searchRefused = tools.ErrorResult("search failed: SECRET").WithError(fmt.Errorf("SECRET: %w", tools.ErrSearchRefused))
	searchDown    = tools.ErrorResult("search failed: SECRET").WithError(errors.New("SECRET"))
	searchEmpty   = &tools.ToolResult{ForLLM: "No results for: BTC news"}
	searchWorks   = &tools.ToolResult{ForLLM: "Results for: BTC news\n1. T\n   http://10.0.0.1/refused-by-the-source"}
)

const newsStep = "\nWhat to try: "

func TestNewsNotice_ARefusedSearchIsToldOnce(t *testing.T) {
	r := newNewsRun(t)
	r.other()
	r.answer = searchRefused
	wantNotices(t, r.runs(5), golden{
		"News isn't working: the search provider refused automated searches.",
		"No news search has worked since I started." + newsStep +
			"Set up another search provider, such as Brave or Tavily, in the console under Config, Raw Config (tools.web)." +
			"\nYou won't get news about your assets until it works again.",
	})

	// A restart does not say it again, nor that the news is back before a search worked.
	r.restart()
	r.cands = nil
	r.other()
	wantNotices(t, r.runs(3))

	r.answer = searchWorks
	wantNotices(t, r.runs(3), golden{title: "News is back."})

	// The next outage is a new one.
	r.answer = searchRefused
	got := r.runs(2)
	if len(got) != 1 || !strings.HasPrefix(got[0].Detail, "It last worked at ") || !strings.HasSuffix(got[0].DedupKey, ":stale2") {
		t.Errorf("second outage: %+v", got)
	}
}

func TestNewsNotice_OtherReasons(t *testing.T) {
	const check = "Check the search provider's key and quota, or set up another one such as Brave or Tavily, " +
		"in the console under Config, Raw Config (tools.web)."
	for name, c := range map[string]struct {
		answer *tools.ToolResult
		after  int
		title  string
	}{
		"failing": {searchDown, 2, "News isn't working: the web searches keep failing."},
		"empty":   {searchEmpty, 3, "News isn't working: the web searches find no links for any of your assets."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNewsRun(t)
			r.answer = c.answer
			wantNotices(t, r.runs(c.after-1))
			wantNotices(t, r.runs(4), golden{
				c.title, "No news search has worked since I started." + newsStep + check +
					"\nYou won't get news about your assets until it works again.",
			})
		})
	}
}

// With a model that searches by itself, a refused engine is no outage while the model works
// or was not asked, and the advice when nothing works does not send the owner for a key.
func TestNewsNotice_WithAModelThatSearches(t *testing.T) {
	const lost = "\nYou won't get news about your assets until it works again."
	r := newNewsRun(t)
	r.model = &newsRunModel{links: []string{"http://10.0.0.1/refused-by-the-source"}}
	r.restart()
	r.answer = searchRefused
	wantNotices(t, r.runs(1)) // one search a day is all this rig allows
	r.clock.Advance(24 * time.Hour)
	wantNotices(t, r.runs(4))

	for name, c := range map[string]struct {
		model newsRunModel
		after int
		title string
		step  string
	}{
		"it fails": {newsRunModel{err: errors.New("SECRET")}, 2, "News isn't working: your model's own web search keeps failing.",
			"The search runs on the model account I answer you with, so it needs no search key. Check that I still answer in chat; " +
				"if I don't, check that account's usage limit, and its login in the console under Credentials."},
		"it names no links": {newsRunModel{}, 3, "News isn't working: your model searches the web but names no links for any of your assets.",
			"Your model needs no search key, but a search provider can serve as a second way: set one up, such as Brave or Tavily, " +
				"in the console under Config, Raw Config (tools.web)."},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNewsRun(t)
			r.model = &c.model
			r.searches = 100
			r.restart()
			r.answer = searchRefused
			wantNotices(t, r.runs(c.after-1))
			wantNotices(t, r.runs(4), golden{c.title, "No news search has worked since I started." + newsStep + c.step + lost})
		})
	}
}

func TestNewsNotice_InThai(t *testing.T) {
	r := newNewsRun(t)
	r.thai = true
	r.answer = searchRefused
	wantNotices(t, r.runs(2), golden{
		"ข่าวใช้งานไม่ได้ครับ ผู้ให้บริการค้นหาไม่รับการค้นหาอัตโนมัติ",
		"ตั้งแต่เริ่มระบบยังค้นหาข่าวไม่สำเร็จเลยครับ" +
			"\nสิ่งที่ลองทำได้: ตั้งค่าผู้ให้บริการค้นหาเจ้าอื่น เช่น Brave หรือ Tavily ในคอนโซลที่ Config, Raw Config (tools.web)" +
			"\nระหว่างนี้จะยังไม่มีข่าวเกี่ยวกับสินทรัพย์ของคุณครับ",
	})
}

// News searches only in the owner's active hours: a night without a word is not an outage.
func TestNewsNotice_SilenceIsNotAnOutage(t *testing.T) {
	r := newNewsRun(t)
	r.answer = searchWorks
	wantNotices(t, r.runs(1))
	r.cands = nil
	for range 4 * 48 {
		r.clock.Advance(15 * time.Minute)
		r.other()
	}
	wantNotices(t, r.cands)
}

func TestPortfolioConfig_WatchesNewsOnlyWhenItIsOn(t *testing.T) {
	cfg := newsOnConfig(t)
	cfg.Proactive.News.IntervalMinutes = 180
	srcs := portfolioConfig(assemblyDeps{Cfg: cfg}).StaleSources()
	i := slices.IndexFunc(srcs, func(s triggers.StaleSource) bool { return s.Name == sources.NewsName })
	if i < 0 || !srcs[i].FailuresOnly || srcs[i].UnreadableAfter != 1 || srcs[i].ExpectedEvery != 3*time.Hour {
		t.Fatalf("stale sources %+v", srcs)
	}
	cfg.Proactive.News.Enabled = false
	if got := staleNames(portfolioConfig(assemblyDeps{Cfg: cfg}).StaleSources()); slices.Contains(got, sources.NewsName) {
		t.Errorf("news is watched while it is off: %v", got)
	}
}
