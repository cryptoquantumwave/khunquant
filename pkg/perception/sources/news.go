package sources

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/cryptoquantumwave/khunquant/pkg/events"
	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/perception"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

// NewsName is the news source's name.
const NewsName = "news"

// Bounds that are not configuration.
const (
	// NewsSearchCount is how many results of "<asset> news" are looked at, and
	// NewsFetchPerAsset how many of them are fetched.
	NewsSearchCount   = 5
	NewsFetchPerAsset = 3
	// NewsArticleChars is the longest article text handed to the parser.
	NewsArticleChars = 20 << 10
	// NewsSeenKeep is how long a read article is remembered, and NewsCorroborationWindow
	// how long a report counts towards corroboration.
	NewsSeenKeep            = 7 * 24 * time.Hour
	NewsCorroborationWindow = 24 * time.Hour
	newsMaxURLLen           = 2048
	newsMaxGroups           = 256
	newsMaxEntriesPerGroup  = 16
	// newsRefusedKeep is how long a page that refused to be read is left alone.
	newsRefusedKeep = 24 * time.Hour
	newsMaxRefused  = 1024
	// newsFollowupTries is how many follow-up searches one group gets while it waits.
	newsFollowupTries   = 3
	newsDefaultInterval = time.Hour
	newsDefaultRunLimit = 5 * time.Minute
	newsDefaultAssets   = 8
	newsMinInterval     = 10 * time.Minute
	newsStoreTimeout    = 10 * time.Second
	// newsFirstRunCheck is how often the source looks whether it can make its first run
	// with the holdings known.
	newsFirstRunCheck = time.Minute
	// newsFailedRuns and newsEmptyRuns are how many runs in a row without one link are
	// reported as "not working", when the searches failed and when they came back empty.
	// A refusal is reported at once: it does not pass by itself.
	newsFailedRuns = 2
	newsEmptyRuns  = 3
	// NewsModelSearchesPerRun is how many assets of a run the owner's model searches for.
	// A search is a model call that wakes the budget like an article does: with it, and the
	// default three articles, a run takes four of the six wakes an hour has, which is what
	// is left when notices keep their share. It takes the assets in turn. The searches of a
	// day are bounded by MaxParsesPerDay, counted apart from the articles. A follow-up
	// search by the model (followUp) takes one of the run's articles instead of adding to it.
	NewsModelSearchesPerRun = 1
	newsModelDaySuffix      = " search" // after the day, in the day counter of NewsSeen
)

// ErrNewsSearchRefused is the error of a NewsSearcher whose provider refused the search
// because it was automated.
var ErrNewsSearchRefused = errors.New("news: " + perception.NewsSearchRefused)

// NewsReportRecord is one site's report of an event, as it is kept for corroboration:
// closed enumerations, the asset's symbol, the domain and address code computed, and the
// time. Nothing of the page.
type NewsReportRecord struct {
	Asset, Direction, EventType, Domain, URL, Magnitude string
	At                                                  time.Time
}

// NewsAsset is an asset the source looks for news about: a symbol (upper-case letters
// and digits), what kind it is (a perception.NewsKind word, "" when not known), its share
// of the portfolio (0 when unknown), whether it is held and
// whether one of the owner's active watches names it. All of it is computed by code
// from the owner's own data.
type NewsAsset struct {
	Symbol  string
	Kind    string
	Weight  float64
	Held    bool
	Watched bool
}

// NewsSearcher returns the URLs of the top results of a web search, best first. It
// returns links and nothing else: a title or snippet is somebody else's text. An error that
// wraps ErrNewsSearchRefused means that the provider does not take automated searches.
type NewsSearcher interface {
	Search(ctx context.Context, query string, count int) ([]string, error)
}

// NewsModelSearcher searches with the owner's own model, when that one can search the web by
// itself. It is given the asset's symbol, the word for its kind when that is known and, in a
// follow-up, one word of perception.NewsEventTypes, and nothing else, and returns the addresses the
// model's API says were cited, never one from the model's words. An error that wraps
// proactive.ErrTurnSkipped means the cognition budget is spent.
type NewsModelSearcher interface {
	// Available says whether the model in use can search now; it is asked on every run.
	Available() bool
	// kind is "" when the asset's kind is not known; eventType is "" for news of any kind.
	SearchNews(ctx context.Context, symbol, kind, eventType string) ([]string, error)
}

// NewsCallError is a NewsModelSearcher's or NewsCompleter's error for a model call that
// failed. Class is one word of the caller's own for why, such as "rate_limit" or
// "deadline". Its text holds nothing of what the provider said; Cause is there to be matched
// with errors.Is and is never printed here.
type NewsCallError struct {
	Class string
	Cause error
}

func (e *NewsCallError) Error() string { return "news: the model call failed (" + e.Class + ")" }

func (e *NewsCallError) Unwrap() error { return e.Cause }

// NewsPageError is a NewsFetcher's error for a page that answered, but not with something
// to read. It holds the status and nothing of the page.
type NewsPageError struct{ Status int }

func (e *NewsPageError) Error() string {
	return fmt.Sprintf("news: not a readable page (status %d)", e.Status)
}

// newsRefused says whether err is a page's own no: asking again soon gets the same, so the
// address is left alone for newsRefusedKeep and its place goes to the next result.
func newsRefused(err error) bool {
	var page *NewsPageError
	if !errors.As(err, &page) {
		return false
	}
	switch page.Status {
	case 401, 403, 404, 410, 429, 451:
		return true
	}
	return false
}

// NewsFetcher returns the readable text of an http(s) page, at most maxChars of it. It
// is the web_fetch tool's own client in production, with its private-address and
// redirect refusals; the source adds no network code of its own.
type NewsFetcher interface {
	Fetch(ctx context.Context, rawURL string, maxChars int) (string, error)
}

// NewsCompleter is the tool-less model call that reads one article: a fixed system
// prompt, the article as data in the user message, a small reply. An error that wraps
// proactive.ErrTurnSkipped means the cognition budget is spent.
type NewsCompleter interface {
	Complete(ctx context.Context, system, prompt string, maxTokens int) (string, error)
}

// NewsSeen is the memory of what was read, kept across restarts.
type NewsSeen interface {
	Seen(ctx context.Context, hash string) (bool, error)
	Mark(ctx context.Context, hash string, at time.Time) error
	Prune(ctx context.Context, before time.Time) error
	Parses(ctx context.Context, day string) (int, error)
	AddParse(ctx context.Context, day string) error
	// AddReport keeps r, replacing the entry of the same asset, direction, event type and
	// domain. Reports returns those after since and forgets the older ones.
	AddReport(ctx context.Context, r NewsReportRecord) error
	Reports(ctx context.Context, since time.Time) ([]NewsReportRecord, error)
}

// NewsOptions configure the source. Fetch, Complete, Seen, Assets and one of Model and
// Search are required: a source without them is idle.
type NewsOptions struct {
	// Model is asked first, Search for what Model does not cover or does not find.
	Model    NewsModelSearcher
	Search   NewsSearcher
	Fetch    NewsFetcher
	Complete NewsCompleter
	Seen     NewsSeen
	// Assets says what to look for, on every run.
	Assets func(ctx context.Context) []NewsAsset
	// HoldingsKnown says whether Assets can name the holdings yet: at start-up they are
	// unknown until the first portfolio snapshot. Nil is always.
	HoldingsKnown func() bool
	// Active says whether the owner is in their active hours; a run happens only then.
	// Nil is always.
	Active func(now time.Time) bool
	// Thai says whether the owner's language is Thai, which the parser's summary is then
	// written in. It is asked for every article. Nil is no.
	Thai func() bool
	// Location is the owner's zone, which the per-day parse count is kept in. Nil is UTC.
	Location func() *time.Location

	Clock perception.Clock
	// Interval between runs (1 h, at least 10 min); RunLimit is the wall time of one
	// run (5 min).
	Interval, RunLimit time.Duration
	// MaxAssets, MaxParsesPerRun and MaxParsesPerDay bound a run and a day. A parse
	// limit of 0 allows no parsing.
	MaxAssets, MaxParsesPerRun, MaxParsesPerDay int
	// Nonce makes the fence marker; nil uses a random one (tests inject).
	Nonce func() string
}

// NewsStats are the source's counters. Counts only: no URL, no text.
type NewsStats struct {
	Runs          uint64 `json:"runs"`
	Searched      uint64 `json:"searched"`
	SearchFailed  uint64 `json:"search_failed"`
	Seen          uint64 `json:"seen"`
	Fetched       uint64 `json:"fetched"`
	FetchFailed   uint64 `json:"fetch_failed"`
	Parsed        uint64 `json:"parsed"`
	Discarded     uint64 `json:"discarded"`
	Irrelevant    uint64 `json:"irrelevant"`
	Emitted       uint64 `json:"emitted"`
	BudgetSkipped uint64 `json:"budget_skipped"`
	DayLimited    uint64 `json:"day_limited"`
	RunLimited    uint64 `json:"run_limited"`
	RejectedURL   uint64 `json:"rejected_url"`
	StoreFailed   uint64 `json:"store_failed"`
	// ListPages is the results not read because their address is a list of headlines.
	ListPages uint64 `json:"list_pages"`
	// Refused is the replies refused by each rule; Discarded counts them too.
	Refused NewsRefusals `json:"refused"`
	// Followups is the searches made to find a second site for a report.
	Followups uint64 `json:"followups"`
}

// NewsRefusals counts the parser's replies refused, by rule.
type NewsRefusals struct {
	NotJSON uint64 `json:"not_json"`
	Asset   uint64 `json:"asset"`
	Enum    uint64 `json:"enum"`
	NoDate  uint64 `json:"no_date"`
	Old     uint64 `json:"old"`
	Future  uint64 `json:"future"`
	Summary uint64 `json:"summary"`
}

// News finds articles about the owner's holdings and watches, has a tool-less model
// read each into a fixed schema, validates the answer in code and emits
// perception.news.item events that are untrusted end to end.
//
// It is the quarantine for text anyone can write: the model that reads an article has
// no tools and cannot act; its answer is a few enumerations, a number and one cleaned
// line; an article is read once; and what comes out can at most become a digest or
// notice-level message after two independent sites said the same thing (the
// news_relevant trigger). It runs on the Manager's goroutine; it starts none of its
// own.
type News struct {
	o      NewsOptions
	clock  perception.Clock
	health healthTracker

	mu     sync.Mutex // recent
	recent map[newsGroup][]newsReport

	runMu     sync.Mutex // one run at a time; guards what is below
	linkless  int        // runs in a row that asked and got no link
	warned    map[string]bool
	turn      uint64               // counts the model's searches
	modelTurn map[string]uint64    // asset -> turn of its last search by the model
	refused   map[string]time.Time // URL hash -> when the page refused
	waits     map[newsGroup]newsWait
	inflight  perception.InFlight

	runs, searched, searchFailed, seen, fetched, fetchFailed, parsed, discarded atomic.Uint64
	irrelevant, emitted, budgetSkipped, dayLimited, runLimited, rejectedURL     atomic.Uint64
	storeFailed, listPages                                                      atomic.Uint64
	refusedBy                                                                   [newsRules]atomic.Uint64
	followups                                                                   atomic.Uint64
}

type newsGroup struct{ asset, direction, eventType string }

type newsReport struct {
	domain, url, magnitude string
	at                     time.Time
}

// newsWait is what was done for a waiting group: when it was last put first in a
// run, and how many follow-up searches it has had.
type newsWait struct {
	picked   time.Time
	searches int
}

// NewNews builds the source.
func NewNews(o NewsOptions) *News {
	if o.Clock == nil {
		o.Clock = perception.RealClock{}
	}
	if o.Interval <= 0 {
		o.Interval = newsDefaultInterval
	}
	o.Interval = max(o.Interval, newsMinInterval)
	if o.RunLimit <= 0 {
		o.RunLimit = newsDefaultRunLimit
	}
	if o.MaxAssets <= 0 {
		o.MaxAssets = newsDefaultAssets
	}
	if o.Nonce == nil {
		o.Nonce = newsNonce
	}
	n := &News{o: o, clock: o.Clock, recent: map[newsGroup][]newsReport{}, warned: map[string]bool{}, modelTurn: map[string]uint64{}, refused: map[string]time.Time{}, waits: map[newsGroup]newsWait{}}
	n.health.expected = o.Interval
	return n
}

// Name is "news".
func (n *News) Name() string { return NewsName }

// Health reports the failure streak and the last failure.
func (n *News) Health() perception.SourceHealth { return n.health.report() }

// Idle is true when no run is in progress (perception.Idler). The next run, an Interval
// away, is a timer, not busy.
func (n *News) Idle() bool { return n.inflight.Idle() }

// Reconcile does nothing: news is not state to re-read.
func (n *News) Reconcile(context.Context, perception.Emitter) error { return nil }

// Stats returns the counters.
func (n *News) Stats() NewsStats {
	return NewsStats{
		Runs: n.runs.Load(), Searched: n.searched.Load(), SearchFailed: n.searchFailed.Load(), Seen: n.seen.Load(),
		Fetched: n.fetched.Load(), FetchFailed: n.fetchFailed.Load(), Parsed: n.parsed.Load(), Discarded: n.discarded.Load(),
		Irrelevant: n.irrelevant.Load(), Emitted: n.emitted.Load(), BudgetSkipped: n.budgetSkipped.Load(),
		DayLimited: n.dayLimited.Load(), RunLimited: n.runLimited.Load(), RejectedURL: n.rejectedURL.Load(),
		StoreFailed: n.storeFailed.Load(), ListPages: n.listPages.Load(),
		Refused: NewsRefusals{
			NotJSON: n.refusedBy[newsRuleNotJSON].Load(), Asset: n.refusedBy[newsRuleAsset].Load(),
			Enum: n.refusedBy[newsRuleEnum].Load(), NoDate: n.refusedBy[newsRuleNoDate].Load(),
			Old: n.refusedBy[newsRuleOld].Load(), Future: n.refusedBy[newsRuleFuture].Load(),
			Summary: n.refusedBy[newsRuleSummary].Load(),
		},
		Followups: n.followups.Load(),
	}
}

func (n *News) ready() bool {
	o := n.o
	return (o.Search != nil || o.Model != nil) && o.Fetch != nil && o.Complete != nil && o.Seen != nil && o.Assets != nil
}

// Start runs once an Interval, in the owner's active hours, until ctx is done. A run made
// before the holdings are known, or not made because the owner was not active yet, is made
// up for as soon as both are so: the first useful run does not wait a whole Interval.
func (n *News) Start(ctx context.Context, out perception.Emitter) error {
	if !n.ready() {
		logger.InfoCF("perception", "News source idle: it needs a way to search the web, the fetch tool and a cognition budget", nil)
		return nil
	}
	served := false // a run was made with the holdings known
	for {
		known := n.holdingsKnown()
		if n.active() {
			n.Run(ctx, out)
			served = served || known
		}
		next := n.clock.After(n.o.Interval)
		for waiting := true; waiting; {
			var first <-chan time.Time
			if !served {
				first = n.clock.After(newsFirstRunCheck)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-next:
				waiting = false
			case <-first:
				waiting = !n.holdingsKnown() || !n.active()
			}
		}
	}
}

func (n *News) active() bool { return n.o.Active == nil || n.o.Active(n.clock.Now()) }

func (n *News) holdingsKnown() bool { return n.o.HoldingsKnown == nil || n.o.HoldingsKnown() }

var newsSymbolRe = regexp.MustCompile(`^[A-Z0-9]{1,12}$`)

// pickAssets keeps the valid, distinct symbols, held ones first by weight, then the
// watched, at most MaxAssets of them.
func (n *News) pickAssets(in []NewsAsset) []NewsAsset {
	byTicker := map[string]NewsAsset{}
	for _, a := range in {
		a.Symbol = strings.ToUpper(strings.TrimSpace(a.Symbol))
		if !newsSymbolRe.MatchString(a.Symbol) {
			continue
		}
		if p, ok := byTicker[a.Symbol]; ok {
			a.Kind = perception.MergeNewsKinds(a.Kind, p.Kind)
			a.Weight, a.Held, a.Watched = max(a.Weight, p.Weight), a.Held || p.Held, a.Watched || p.Watched
		}
		byTicker[a.Symbol] = a
	}
	out := make([]NewsAsset, 0, len(byTicker))
	for _, a := range byTicker {
		if a.Kind == perception.NewsKindMixed { // both: no word of a query says it
			a.Kind = ""
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Weight != out[j].Weight {
			return out[i].Weight > out[j].Weight
		}
		return out[i].Symbol < out[j].Symbol
	})
	if len(out) > n.o.MaxAssets {
		out = out[:n.o.MaxAssets]
	}
	return out
}

// runBudget is what one run may still spend.
type runBudget struct {
	parses  int
	fetches int
	day     string
	dayLeft int
	// stopped is set when the cognition budget refused a parse: the run ends.
	stopped bool
	// followed is set once the run's follow-up search is spent.
	followed bool
	// want is the waiting group the asset being read looks for another site for.
	want *newsGroup
	log  newsRunLog
}

// Run does one pass: search, fetch, parse, validate, emit. It is bounded by RunLimit
// of wall time, by the parse limits and by NewsFetchPerAsset fetches per asset.
func (n *News) Run(parent context.Context, out perception.Emitter) {
	defer n.inflight.Enter()()
	n.runMu.Lock()
	defer n.runMu.Unlock()
	ctx, cancel := context.WithTimeout(parent, n.o.RunLimit)
	defer cancel()
	n.runs.Add(1)
	var b runBudget
	defer func() { b.log.write() }()

	now := n.clock.Now()
	if err := n.store(ctx, func(c context.Context) error { return n.o.Seen.Prune(c, now.Add(-NewsSeenKeep)) }); err != nil {
		n.fail(now, "news: housekeeping failed")
	}
	n.restore(ctx, now)
	n.prune(now)
	for hash, at := range n.refused {
		if now.Sub(at) >= newsRefusedKeep {
			delete(n.refused, hash)
		}
	}

	b.parses, b.fetches, b.day = n.o.MaxParsesPerRun, n.o.MaxAssets*NewsFetchPerAsset, n.day(now)
	used, err := n.parsesToday(ctx, b.day)
	if err != nil {
		// An unreadable counter is a spent one: fail closed on cost.
		n.fail(now, "news: the day's parse count is unreadable")
		return
	}
	b.dayLeft = n.o.MaxParsesPerDay - used

	assets := n.pickAssets(n.o.Assets(ctx))
	b.log.maxSearches = len(assets) + 2
	sum := newsSearches{assets: len(assets), engine: n.o.Search != nil, model: n.o.Model != nil && n.o.Model.Available()}
	byModel := map[string]bool{}
	if sum.model {
		for _, a := range assets[:n.modelAssets(ctx, assets, b.day)] {
			byModel[a.Symbol] = true
		}
	}
	carried := n.carried(assets, now)
	for i, a := range assets {
		if ctx.Err() != nil {
			n.runLimited.Add(1)
			break
		}
		if b.dayLeft <= 0 {
			n.dayLimited.Add(1)
			break
		}
		if b.parses <= 0 || b.stopped {
			break
		}
		b.want = nil
		if i == 0 && carried != nil {
			b.want = carried
		}
		n.doAsset(ctx, out, a, byModel[a.Symbol], &b, &sum)
	}
	if parent.Err() != nil {
		return // stopped in the middle: the searches were cut off, they did not fail
	}
	n.judge(out, sum)
}

// modelAssets puts the assets the owner's model searches for in this run first and returns
// how many they are: those it was asked about longest ago, as far as the day allows. An
// unreadable counter allows none.
func (n *News) modelAssets(ctx context.Context, assets []NewsAsset, day string) int {
	used, err := n.parsesToday(ctx, day+newsModelDaySuffix)
	if err != nil {
		n.storeFailed.Add(1)
		return 0
	}
	last := map[string]uint64{}
	for _, a := range assets {
		last[a.Symbol] = n.modelTurn[a.Symbol]
	}
	n.modelTurn = last // forgets what is no longer held or watched
	k := max(min(NewsModelSearchesPerRun, len(assets), n.o.MaxParsesPerDay-used), 0)
	for i := range k {
		at := i
		for j := i + 1; j < len(assets); j++ {
			if last[assets[j].Symbol] < last[assets[at].Symbol] {
				at = j
			}
		}
		a := assets[at]
		copy(assets[i+1:at+1], assets[i:at])
		assets[i] = a
	}
	return k
}

// newsSearches is what the searches of one run came to: those of our engine, and those of
// the owner's model.
type newsSearches struct {
	asked, answered, refused  int
	engine, model             bool // there is one that can search
	modelAsked, modelAnswered int  // without the searches the budget refused
	assets                    int
	links                     int // of both
}

// judge says from the searches of a run whether the source works, in Health and as a
// perception.source.health event, and logs an outage once per reason. A run that asked
// nothing proves nothing, and neither does one without a link in which the model, a way that
// may well work, was not asked.
func (n *News) judge(out perception.Emitter, s newsSearches) {
	now := n.clock.Now()
	// The model lost its search (its backend refused it) and there is no engine: such a run
	// asks nothing, which must not pass for a quiet one.
	noWay := !s.engine && !s.model && s.assets > 0
	switch {
	case noWay:
	case s.asked+s.modelAsked == 0:
		return
	case s.links > 0:
		if len(n.warned) > 0 {
			logger.InfoCF("perception", "News searches work again", nil)
			clear(n.warned)
		}
		n.linkless = 0
		n.health.ok()
		n.emitHealth(out, now, SourceHealthPayload{Source: NewsName, State: "ok"})
		return
	}
	if s.model && s.modelAsked == 0 {
		return
	}
	n.linkless++
	reason, report := perception.NewsSearchEmpty, n.linkless >= newsEmptyRuns
	switch {
	case noWay:
		reason, report = perception.NewsNoSearch, true
	case s.refused > 0 && !s.model:
		reason, report = perception.NewsSearchRefused, true
	case s.modelAsked > 0 && s.answered == 0 && s.modelAnswered == 0:
		reason, report = perception.NewsModelSearchFailed, n.linkless >= newsFailedRuns
	case s.modelAsked > 0 && s.answered == 0:
		// It is asked for one asset a run: one without news is no outage, all of them are.
		reason, report = perception.NewsModelSearchEmpty, n.linkless >= max(newsEmptyRuns, s.assets)
		if !report {
			return
		}
	case s.answered > 0:
		if !report {
			return // a quiet day so far
		}
	default:
		reason, report = perception.NewsSearchFailed, n.linkless >= newsFailedRuns
	}
	n.fail(now, reason)
	if !n.warned[reason] {
		n.warned[reason] = true
		logger.WarnCF("perception", "News source finds nothing to read; logged once until it works again",
			map[string]any{"reason": reason, "searches": s.asked + s.modelAsked})
	}
	if report {
		n.emitHealth(out, now, SourceHealthPayload{Source: NewsName, State: "degraded", Reason: reason})
	}
}

func (n *News) emitHealth(out perception.Emitter, now time.Time, p SourceHealthPayload) {
	sev := events.SeverityInfo
	if p.State != "ok" {
		sev = events.SeverityWarn
	}
	out.Emit(events.Event{
		Kind:     events.KindPerceptionSourceHealth,
		Time:     now,
		Source:   events.Source{Component: "perception", Name: NewsName},
		Severity: sev,
		Payload:  p,
		Attrs:    map[string]any{"subject": "health:" + NewsName},
		Trust:    events.TrustPtr(proactive.TrustSystem),
	})
}

// find returns the links for one asset and adds what came of the searches to sum: the
// model's when it is this asset's turn, else, and when that brought none, our engine's. An
// engine that refused is not asked again in the run.
func (n *News) find(ctx context.Context, a NewsAsset, byModel bool, b *runBudget, sum *newsSearches) []string {
	if byModel {
		urls, err := n.o.Model.SearchNews(ctx, a.Symbol, a.Kind, "")
		b.log.search(a.Symbol, "model", modelOutcome(len(urls), err))
		if errors.Is(err, proactive.ErrTurnSkipped) {
			n.budgetSkipped.Add(1) // no call was made: it neither failed nor counts, and the asset keeps its turn
		} else {
			n.turn++
			n.modelTurn[a.Symbol] = n.turn
			n.modelSearched(ctx, b.day, err, sum)
		}
		if err == nil && len(urls) > 0 {
			sum.links += len(urls)
			return urls
		}
	}
	return n.engine(ctx, a.Symbol, perception.NewsQuery(a.Symbol, a.Kind, ""), b, sum)
}

// modelSearched counts a search the model was asked to make.
func (n *News) modelSearched(ctx context.Context, day string, err error, sum *newsSearches) {
	sum.modelAsked++
	if serr := n.store(ctx, func(c context.Context) error { return n.o.Seen.AddParse(c, day+newsModelDaySuffix) }); serr != nil {
		n.storeFailed.Add(1)
	}
	if err != nil {
		n.searchFailed.Add(1)
		return
	}
	n.searched.Add(1)
	sum.modelAnswered++
}

// engine asks our search engine about asset, when there is one that has not refused in this
// run.
func (n *News) engine(ctx context.Context, asset, query string, b *runBudget, sum *newsSearches) []string {
	if n.o.Search == nil || sum.refused > 0 || ctx.Err() != nil {
		return nil
	}
	sum.asked++
	urls, err := n.o.Search.Search(ctx, query, NewsSearchCount)
	if err != nil {
		n.searchFailed.Add(1)
		why := "failed"
		if errors.Is(err, ErrNewsSearchRefused) {
			sum.refused++
			why = "refused"
		}
		b.log.search(asset, "engine", "failed:"+why)
		return nil
	}
	b.log.search(asset, "engine", "ok links="+strconv.Itoa(len(urls)))
	n.searched.Add(1)
	sum.answered++
	sum.links += len(urls)
	return urls
}

// followUp searches once for a second site of g, an asset of the given kind. The query is
// the symbol, the word for the kind and the group's event type, a word of
// perception.NewsEventTypes: nothing of any page or of a model's text. A run makes one follow-up at most and a group gets newsFollowupTries. Our engine
// is asked first, since it costs no model call. The model is asked when the engine brought
// nothing from another site, and then its search takes one of the run's parses, so it
// is made only when a parse is left to read what it finds.
func (n *News) followUp(
	ctx context.Context, g newsGroup, kind string, b *runBudget, sum *newsSearches,
) []string {
	if b.followed || !n.followable(g) || ctx.Err() != nil {
		return nil
	}
	var urls []string
	engine := n.o.Search != nil && sum.refused == 0
	if engine {
		urls = n.engine(ctx, g.asset, perception.NewsQuery(g.asset, kind, g.eventType), b, sum)
	}
	asked := engine
	if !n.elsewhere(ctx, g, urls) && ctx.Err() == nil && n.o.Model != nil && n.o.Model.Available() && b.parses >= 2 {
		used, err := n.parsesToday(ctx, b.day+newsModelDaySuffix)
		if err != nil {
			n.storeFailed.Add(1)
		} else if used < n.o.MaxParsesPerDay {
			found, err := n.o.Model.SearchNews(ctx, g.asset, kind, g.eventType)
			b.log.search(g.asset, "model", modelOutcome(len(found), err))
			if errors.Is(err, proactive.ErrTurnSkipped) {
				n.budgetSkipped.Add(1)
			} else {
				asked = true
				b.parses--
				n.modelSearched(ctx, b.day, err, sum)
				if err == nil {
					sum.links += len(found)
					urls = found
				}
			}
		}
	}
	if !asked {
		return nil
	}
	b.followed = true
	w := n.waits[g]
	w.searches++
	n.waits[g] = w
	n.followups.Add(1)
	b.log.followups++
	return urls
}

// elsewhere says whether urls hold an unread page of a site that has not reported g.
func (n *News) elsewhere(ctx context.Context, g newsGroup, urls []string) bool {
	for _, raw := range urls {
		clean, domain, ok := cleanNewsURL(raw)
		if !ok || newsListPage(clean) || n.reported(g, domain) {
			continue
		}
		hash := hashNewsURL(clean)
		if _, refused := n.refused[hash]; refused {
			continue
		}
		if seen, err := n.seenURL(ctx, hash); err == nil && !seen {
			return true
		}
	}
	return false
}

// doAsset searches for one asset and reads its unseen top results. A report that leaves a
// group waiting (see waiting) turns the run to another site: the results of sites not heard
// from are read first, then one follow-up search is made, and what is left goes to the
// results put aside. A result whose address is a list of headlines is not fetched and takes
// none of the asset's places. A group carried over from an earlier run had its turn at those
// results, so its follow-up comes before the asset's own search: ordinary results would
// take all the places.
func (n *News) doAsset(ctx context.Context, out perception.Emitter, a NewsAsset, byModel bool, b *runBudget, sum *newsSearches) {
	fetched := 0
	tried := map[string]bool{} // a follow-up's results repeat the first ones
	putAside := true
	// pass reads urls and returns those it put aside, and false when the asset is done.
	pass := func(urls []string) (aside []string, more bool) {
		places := 0
		for _, raw := range urls {
			if places >= NewsSearchCount {
				break
			}
			if ctx.Err() != nil || fetched >= NewsFetchPerAsset || b.parses <= 0 || b.dayLeft <= 0 || b.fetches <= 0 {
				return nil, false
			}
			clean, domain, ok := cleanNewsURL(raw)
			if !ok {
				places++
				n.rejectedURL.Add(1)
				continue
			}
			hash := hashNewsURL(clean)
			if newsListPage(clean) {
				if !tried[hash] { // counted once, though a follow-up repeats it
					tried[hash] = true
					n.listPages.Add(1)
					b.log.page(domain, "list_page")
				}
				continue
			}
			places++
			if putAside && b.want != nil && n.reported(*b.want, domain) {
				aside = append(aside, raw)
				continue
			}
			if tried[hash] {
				continue
			}
			seen, err := n.seenURL(ctx, hash)
			if err != nil {
				n.storeFailed.Add(1)
				return nil, false
			}
			if _, refused := n.refused[hash]; refused || seen {
				n.seen.Add(1)
				b.log.seen++
				continue
			}
			tried[hash] = true
			fetched++
			b.fetches--
			text, err := n.o.Fetch.Fetch(ctx, clean, NewsArticleChars)
			if err != nil {
				n.fetchFailed.Add(1)
				b.log.page(domain, newsFetchOutcome(err))
				if newsRefused(err) {
					if len(n.refused) < newsMaxRefused {
						n.refused[hash] = n.clock.Now()
					}
					fetched-- // the run's total (b.fetches) still counts the request
				}
				continue
			}
			n.fetched.Add(1)
			if !n.read(ctx, out, a, clean, domain, hash, text, b) {
				b.stopped = true
				return nil, false
			}
		}
		return aside, true
	}
	var aside []string
	// read is pass, keeping what it puts aside for the end.
	read := func(urls []string) bool {
		put, more := pass(urls)
		aside = append(aside, put...)
		return more
	}
	followUp := func() bool {
		if b.want == nil || fetched >= NewsFetchPerAsset || b.parses <= 0 || b.dayLeft <= 0 || b.fetches <= 0 {
			return true
		}
		found := n.followUp(ctx, *b.want, a.Kind, b, sum)
		b.log.links += len(found)
		return read(found)
	}
	b.log.assets++
	if !followUp() { // b.want is set here only by a group carried over
		return
	}
	urls := n.find(ctx, a, byModel, b, sum)
	b.log.links += len(urls)
	if !read(urls) || !followUp() {
		return
	}
	putAside = false
	pass(aside)
}

// read parses one fetched article. It reports false when the cognition budget is spent
// and the run should stop.
func (n *News) read(ctx context.Context, out perception.Emitter, a NewsAsset, link, domain, hash, text string, b *runBudget) bool {
	nonce := n.o.Nonce()
	if nonce == "" {
		n.discarded.Add(1)
		b.log.page(domain, "not_parsed")
		return true
	}
	if err := n.store(ctx, func(c context.Context) error { return n.o.Seen.AddParse(c, b.day) }); err != nil {
		n.storeFailed.Add(1)
		b.log.page(domain, "not_parsed")
		return false
	}
	b.parses--
	b.dayLeft--
	system := NewsParseSystem
	if n.o.Thai != nil && n.o.Thai() {
		system = NewsParseSystemThai
	}
	raw, err := n.o.Complete.Complete(ctx, system, NewsParsePrompt(a.Symbol, nonce, text), NewsParseMaxTokens)
	now := n.clock.Now()
	switch {
	case errors.Is(err, proactive.ErrTurnSkipped):
		n.budgetSkipped.Add(1)
		b.log.page(domain, "no_budget")
		return false
	case err != nil:
		// Not marked: a call that failed (or ran out of time) may work next hour. The
		// day's count already holds it, so a page that always fails cannot loop.
		n.discarded.Add(1)
		b.log.page(domain, "parse_failed:"+newsCallClass(err))
		return ctx.Err() == nil
	}
	n.parsed.Add(1)
	n.markSeen(ctx, hash, now)
	p, err := ParseNewsReply(raw, a.Symbol, now)
	switch {
	case err != nil:
		n.discarded.Add(1)
		var no *newsRefusal
		if errors.As(err, &no) {
			n.refusedBy[no.rule].Add(1)
			b.log.page(domain, "refused:"+newsRuleNames[no.rule])
		}
	case !p.Relevant:
		n.irrelevant.Add(1)
		b.log.page(domain, "irrelevant")
	default:
		sites := n.emit(ctx, out, a, p, domain, link, now)
		b.log.page(domain, fmt.Sprintf("relevant:%s/%s/%s sites=%d", p.Direction, p.EventType, p.Magnitude, sites))
		g := newsGroup{a.Symbol, p.Direction, p.EventType}
		switch {
		case b.want == nil && n.waiting(g, now):
			b.want = &g
		case b.want != nil && !n.waiting(*b.want, now):
			b.want = nil // it no longer waits
		}
	}
	return true
}

// emit sends the item of one relevant article and returns how many sites its group has.
func (n *News) emit(ctx context.Context, out perception.Emitter, a NewsAsset, p NewsParsed, domain, link string, now time.Time) int {
	g := newsGroup{a.Symbol, p.Direction, p.EventType}
	srcs, kept := n.report(g, domain, link, p.Magnitude, now)
	if kept != nil {
		rec := NewsReportRecord{
			Asset: g.asset, Direction: g.direction, EventType: g.eventType,
			Domain: kept.domain, URL: kept.url, Magnitude: kept.magnitude, At: kept.at,
		}
		if err := n.store(ctx, func(c context.Context) error { return n.o.Seen.AddReport(c, rec) }); err != nil {
			n.storeFailed.Add(1)
		}
	}
	n.emitted.Add(1)
	out.Emit(events.Event{
		Kind:     events.KindPerceptionNewsItem,
		Time:     now,
		Source:   events.Source{Component: "perception", Name: NewsName},
		Severity: events.SeverityInfo,
		Payload: perception.NewsItem{
			Asset: a.Symbol, Direction: p.Direction, Magnitude: p.Magnitude, EventType: p.EventType,
			PublishedAt: p.PublishedAt, Summary: p.Summary, Sources: srcs, Corroboration: len(srcs),
			Watched: a.Watched, At: now,
		},
		Attrs: map[string]any{"subject": a.Symbol},
		Trust: events.TrustPtr(proactive.TrustUntrusted),
	})
	return len(srcs)
}

// report adds one article to its group and returns the group's sources: one per
// registrable domain, within the corroboration window, sorted by domain. The second
// result is the site's entry when it is new or now says the event is bigger, for the
// store.
func (n *News) report(g newsGroup, domain, link, magnitude string, now time.Time) ([]perception.NewsSource, *newsReport) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.recent) >= newsMaxGroups && n.recent[g] == nil {
		return []perception.NewsSource{{Domain: domain, URL: link}}, nil // too many groups: no memory, no corroboration
	}
	changed := n.add(g, newsReport{domain: domain, url: link, magnitude: magnitude, at: now}, now)
	out := make([]perception.NewsSource, 0, len(n.recent[g]))
	for _, r := range n.recent[g] {
		out = append(out, perception.NewsSource{Domain: r.domain, URL: r.url})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, changed
}

// add puts r in g, drops what left the window, and returns the entry it changed, if any.
// n.mu is held.
func (n *News) add(g newsGroup, r newsReport, now time.Time) *newsReport {
	cut := now.Add(-NewsCorroborationWindow)
	kept := n.recent[g][:0:0]
	at := -1
	for _, old := range n.recent[g] {
		if old.at.After(cut) {
			if old.domain == r.domain {
				at = len(kept)
			}
			kept = append(kept, old)
		}
	}
	var changed *newsReport
	switch {
	case at >= 0 && newsWeight(r.magnitude) > newsWeight(kept[at].magnitude):
		kept[at].magnitude = r.magnitude
		changed = &kept[at]
	case at < 0 && len(kept) < newsMaxEntriesPerGroup:
		kept = append(kept, r)
		changed = &kept[len(kept)-1]
	}
	n.recent[g] = kept
	return changed
}

func newsWeight(magnitude string) int {
	return slices.Index(perception.NewsMagnitudes, magnitude)
}

// restore takes in what the store holds of the window, so that a report made before a
// restart or a settings reload still counts. A report of a list page, kept by a version that
// read them, does not.
func (n *News) restore(ctx context.Context, now time.Time) {
	var recs []NewsReportRecord
	if err := n.store(ctx, func(c context.Context) (e error) {
		recs, e = n.o.Seen.Reports(c, now.Add(-NewsCorroborationWindow))
		return e
	}); err != nil {
		n.storeFailed.Add(1)
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range recs {
		if newsListPage(r.URL) {
			continue
		}
		g := newsGroup{r.Asset, r.Direction, r.EventType}
		if len(n.recent) >= newsMaxGroups && n.recent[g] == nil {
			continue
		}
		n.add(g, newsReport{domain: r.Domain, url: r.URL, magnitude: r.Magnitude, at: r.At}, now)
	}
}

// reported says whether domain is one of the sites of g.
func (n *News) reported(g newsGroup, domain string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.ContainsFunc(n.recent[g], func(r newsReport) bool { return r.domain == domain })
}

// waiting says whether exactly one site within the window says g is of medium or high
// magnitude. The trigger fires on an item of that size alone, so a site that reads as low,
// though it counts as a site, does not end the search for another. A group that names
// nothing waits for nothing: the trigger does not fire for it.
func (n *News) waiting(g newsGroup, now time.Time) bool {
	if perception.NewsNamesNothing(g.direction, g.eventType) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	cut := now.Add(-NewsCorroborationWindow)
	big := 0
	for _, r := range n.recent[g] {
		if r.at.After(cut) && newsWeight(r.magnitude) >= newsWeight(perception.NewsMedium) {
			big++
		}
	}
	return big == 1
}

// followable says whether g can still get a follow-up search: "other" names no kind of
// event, so its query would be the first one again.
func (n *News) followable(g newsGroup) bool {
	return g.eventType != "other" && n.waits[g].searches < newsFollowupTries
}

// carried is the waiting group this run looks at first, and it moves that group's asset
// to the front of assets. Of several, one that can still get a follow-up search goes
// before one that cannot, then the one longest without a turn. Nil when
// none waits for an asset of this run.
func (n *News) carried(assets []NewsAsset, now time.Time) *newsGroup {
	n.mu.Lock()
	groups := make([]newsGroup, 0, len(n.recent))
	for g := range n.recent {
		groups = append(groups, g)
	}
	n.mu.Unlock()
	// A fixed order, so that equal turns do not depend on the map's.
	slices.SortFunc(groups, func(x, y newsGroup) int {
		return cmp.Or(cmp.Compare(x.asset, y.asset), cmp.Compare(x.direction, y.direction), cmp.Compare(x.eventType, y.eventType))
	})
	var best *newsGroup
	at := 0
	for _, g := range groups {
		i := slices.IndexFunc(assets, func(a NewsAsset) bool { return a.Symbol == g.asset })
		if i < 0 || !n.waiting(g, now) {
			continue
		}
		better := best == nil
		if !better {
			f, was := n.followable(g), n.followable(*best)
			better = (f && !was) || (f == was && n.waits[g].picked.Before(n.waits[*best].picked))
		}
		if better {
			best, at = &g, i
		}
	}
	if best == nil {
		return nil
	}
	w := n.waits[*best]
	w.picked = now
	n.waits[*best] = w
	a := assets[at]
	copy(assets[1:at+1], assets[:at])
	assets[0] = a
	return best
}

// prune forgets the groups whose every report left the window.
func (n *News) prune(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	cut := now.Add(-NewsCorroborationWindow)
	for g, rs := range n.recent {
		live := false
		for _, r := range rs {
			live = live || r.at.After(cut)
		}
		if !live {
			delete(n.recent, g)
		}
	}
	for g := range n.waits {
		if n.recent[g] == nil {
			delete(n.waits, g)
		}
	}
}

func (n *News) fail(at time.Time, msg string) {
	n.health.fail(at, msg)
}

func (n *News) day(t time.Time) string {
	loc := time.UTC
	if n.o.Location != nil {
		if l := n.o.Location(); l != nil {
			loc = l
		}
	}
	return t.In(loc).Format("2006-01-02")
}

func (n *News) store(ctx context.Context, f func(context.Context) error) error {
	c, cancel := context.WithTimeout(ctx, newsStoreTimeout)
	defer cancel()
	return f(c)
}

func (n *News) parsesToday(ctx context.Context, day string) (used int, err error) {
	err = n.store(ctx, func(c context.Context) (e error) { used, e = n.o.Seen.Parses(c, day); return })
	return used, err
}

func (n *News) seenURL(ctx context.Context, hash string) (seen bool, err error) {
	err = n.store(ctx, func(c context.Context) (e error) { seen, e = n.o.Seen.Seen(c, hash); return })
	return seen, err
}

func (n *News) markSeen(ctx context.Context, hash string, at time.Time) {
	if err := n.store(ctx, func(c context.Context) error { return n.o.Seen.Mark(c, hash, at) }); err != nil {
		n.storeFailed.Add(1)
	}
}

// cleanNewsURL accepts an absolute http(s) URL with a host that has a registrable
// domain and no credentials, drops its fragment, and returns it with that domain. An
// IP address, "localhost" or a single-label host has no registrable domain and is
// refused here; the fetcher refuses private addresses again at connect time.
func cleanNewsURL(raw string) (clean, domain string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > newsMaxURLLen {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" {
		return "", "", false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || net.ParseIP(host) != nil {
		return "", "", false
	}
	domain, err = publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil || domain == "" {
		return "", "", false
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), domain, true
}

func hashNewsURL(u string) string {
	sum := sha1.Sum([]byte(u))
	return hex.EncodeToString(sum[:])
}
