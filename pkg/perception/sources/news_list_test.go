package sources

import (
	"context"
	"slices"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/perception"
)

var seenListPages = []string{
	"https://www.coinbird.com/cryptocurrencies/bitcoin/news",
	"https://www.coinbird.com/cryptocurrencies/xrp/news",
	"https://www.kryptovergleich.de/kryptowaehrungen/xrp/news",
	"https://coinmarketcap.com/cmc-ai/sui/latest-updates/",
}

func TestNewsListPage(t *testing.T) {
	lists := append([]string{
		"https://site.example.com",
		"https://site.example.com/",
		"https://site.example.com/index.html",
		"https://site.example.com/news",
		"https://site.example.com/News/",
		"https://site.example.com/news.html",
		"https://site.example.com/news/index.php",
		"https://site.example.com/latest",
		"https://site.example.com/latest-news",
		"https://site.example.com/coins/btc/updates",
		"https://site.example.com/headlines",
		"https://site.example.com/articles/",
		"https://site.example.com/blog",
		"https://site.example.com/press",
		"https://site.example.com/tag/bitcoin",
		"https://site.example.com/news/tags/xrp/",
		"https://site.example.com/category/markets",
		"https://site.example.com/topic/etf",
		"https://site.example.com/topics/etf",
		"https://site.example.com/coins/xrp/news?utm_source=search",
	}, seenListPages...)
	for _, u := range lists {
		if !newsListPage(u) {
			t.Errorf("%s: a list page was not refused", u)
		}
	}
	for _, u := range []string{
		"https://site.example.com/news/btc-exchange-hack",
		"https://site.example.com/2027/01/01/some-title",
		"https://site.example.com/coverage/stock-market-today/2027/01/01/crypto-market-today/",
		"https://site.example.com/news/latest-bitcoin-etf-approved",
		"https://site.example.com/blog/how-the-hack-happened.html",
		"https://site.example.com/press/acme-announces-partnership",
		"https://site.example.com/category/markets/xrp-escrow-unlock",
		"https://site.example.com/newsroom",
		"https://site.example.com/a/1",
		"https://site.example.com/?p=123",
		"https://site.example.com/news.php?id=55",
	} {
		if newsListPage(u) {
			t.Errorf("%s: an article was refused", u)
		}
	}
}

// A list page costs no fetch and no parse, takes no place from an article and is no site.
func TestNews_AListPageIsNotReadAndIsNoSite(t *testing.T) {
	r := newRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}}, nil)
	article := "https://wire.example.com/news/btc-exchange-hack"
	r.search.results["BTC"] = append(slices.Clone(seenListPages), "https://site.example.com/news", article)
	r.search.results["BTC hack"] = r.search.results["BTC"]
	r.fetch.pages = map[string]string{article: "hacked"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "down", "high", "hack", "Exchange hacked"), nil }
	r.src.Run(context.Background(), r.out)

	if !slices.Equal(r.fetch.calls, []string{article}) || r.llm.nCalls != 1 {
		t.Errorf("fetched %v, %d parses: want the article alone", r.fetch.calls, r.llm.nCalls)
	}
	items := r.out.items()
	if len(items) != 1 || items[0].Corroboration != 1 {
		t.Errorf("items = %+v", items)
	}
	// Counted once each, though the follow-up returns them again.
	if got := r.src.Stats().ListPages; got != 5 {
		t.Errorf("list pages = %d, want 5", got)
	}
}

// A report of a list page that an earlier version stored does not count.
func TestNews_AStoredListPageIsNoSite(t *testing.T) {
	r := newRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}}, nil)
	now := r.clock.Now()
	if err := r.seen.AddReport(context.Background(), NewsReportRecord{
		Asset: "BTC", Direction: "down", EventType: "hack", Magnitude: "high", At: now,
		Domain: "coinbird.com", URL: seenListPages[0],
	}); err != nil {
		t.Fatal(err)
	}
	article := "https://wire.example.com/news/btc-exchange-hack"
	r.search.results["BTC"] = []string{article}
	r.fetch.pages = map[string]string{article: "hacked"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "down", "high", "hack", "Exchange hacked"), nil }
	r.src.Run(context.Background(), r.out)

	if items := r.out.items(); len(items) != 1 || items[0].Corroboration != 1 {
		t.Errorf("items = %+v: the stored list page counted", items)
	}
}

// "other" with a neutral effect names nothing, so no second site is looked for.
func TestNews_NothingNamedWaitsForNoSecondSite(t *testing.T) {
	r := newRig(t, []NewsAsset{{Symbol: "XRP", Weight: 0.6, Held: true}}, nil)
	article := "https://wire.example.com/news/xrp-escrow"
	r.search.results["XRP"] = []string{article}
	r.fetch.pages = map[string]string{article: "escrow"}
	r.llm.reply = func(string) (string, error) { return goodReply("XRP", "neutral", "high", "other", "Escrow unlocked"), nil }
	r.src.Run(context.Background(), r.out)
	assets := []NewsAsset{{Symbol: "BTC"}, {Symbol: "XRP"}}
	if g := r.src.carried(assets, r.clock.Now()); g != nil || assets[0].Symbol != "BTC" {
		t.Errorf("carried %+v: a group that names nothing waits for a second site", g)
	}
	// With an effect named, the same group would wait.
	r.src.report(newsGroup{"XRP", "up", "other"}, "wire.example.com", article, "high", r.clock.Now())
	if g := r.src.carried(assets, r.clock.Now()); g == nil || g.direction != "up" {
		t.Errorf("carried %+v, want the up/other group", g)
	}
}

func TestNews_TheQueryNamesTheKindOfAsset(t *testing.T) {
	r := newRig(t, []NewsAsset{
		{Symbol: "HYPE", Kind: perception.NewsKindCrypto, Weight: 0.5, Held: true},
		{Symbol: "AAPL", Kind: perception.NewsKindStock, Weight: 0.3, Held: true},
		{Symbol: "SOL", Kind: perception.NewsKindMixed, Weight: 0.1, Held: true},
		{Symbol: "GOLD", Weight: 0.05, Held: true},
		{Symbol: "DUAL", Kind: perception.NewsKindCrypto, Weight: 0.01, Held: true},
		{Symbol: "DUAL", Kind: perception.NewsKindStock, Watched: true},
		{Symbol: "DUAL", Kind: perception.NewsKindCrypto, Watched: true},
	}, nil)
	r.src.Run(context.Background(), r.out)
	want := []string{"HYPE crypto news|5", "AAPL stock news|5", "SOL news|5", "GOLD news|5", "DUAL news|5"}
	if !slices.Equal(r.search.queries, want) {
		t.Errorf("queries %v, want %v", r.search.queries, want)
	}
}

func TestNews_AFollowUpNamesTheKindToo(t *testing.T) {
	r, m := modelRig(t, []NewsAsset{{Symbol: "BTC", Kind: perception.NewsKindCrypto, Weight: 0.6, Held: true}}, nil)
	article := "https://wire.example.com/news/btc-exchange-hack"
	m.links["BTC crypto"] = []string{article}
	r.fetch.pages = map[string]string{article: "hacked"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "down", "high", "hack", "Exchange hacked"), nil }
	r.src.Run(context.Background(), r.out)
	if want := []string{"BTC crypto hack news|5"}; !slices.Equal(r.search.queries, want) {
		t.Errorf("our engine was asked %v, want %v", r.search.queries, want)
	}
	if want := []string{"BTC crypto", "BTC crypto hack"}; !slices.Equal(m.asked, want) {
		t.Errorf("the model was asked %v, want %v", m.asked, want)
	}
}

func TestNews_TheSummaryIsAskedInThaiForAThaiOwner(t *testing.T) {
	thai := false
	r := newRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}}, func(o *NewsOptions) {
		o.Thai = func() bool { return thai }
	})
	r.search.results["BTC"] = []string{"https://a.example.com/1"}
	r.fetch.pages = map[string]string{"https://a.example.com/1": "one", "https://b.sample.org/2": "two"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "neutral", "low", "other", "x"), nil }
	r.src.Run(context.Background(), r.out)
	thai = true // the language is asked for every article, not once
	r.search.results["BTC"] = []string{"https://b.sample.org/2"}
	r.src.Run(context.Background(), r.out)
	if want := []string{NewsParseSystem, NewsParseSystemThai}; !slices.Equal(r.llm.systems, want) {
		t.Errorf("systems were %d, not the English one then the Thai one", len(r.llm.systems))
	}
}

// A symbol known both as crypto and as a share is of no kind, for the model too.
func TestNews_AMixedKindIsNotNamedToTheModel(t *testing.T) {
	r, m := modelRig(t, []NewsAsset{
		{Symbol: "DUAL", Kind: perception.NewsKindCrypto, Weight: 0.5, Held: true},
		{Symbol: "DUAL", Kind: perception.NewsKindStock, Watched: true},
		{Symbol: "DUAL", Kind: perception.NewsKindCrypto, Watched: true},
	}, noEngine)
	r.src.Run(context.Background(), r.out)
	if want := []string{"DUAL"}; !slices.Equal(m.asked, want) {
		t.Errorf("the model was asked %q, want %q", m.asked, want)
	}
}

// A list page of another site is not an unread page of it: the model is still asked.
func TestNews_AListPageIsNoUnreadPageElsewhere(t *testing.T) {
	r, m := modelRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.6, Held: true}}, nil)
	first, second := "https://wire.example.com/news/btc-exchange-hack", "https://other.sample.org/news/btc-exchange-hack"
	m.links["BTC"] = []string{first}
	r.search.results["BTC hack"] = []string{"https://coinbird.com/cryptocurrencies/bitcoin/news"}
	m.links["BTC hack"] = []string{second}
	r.fetch.pages = map[string]string{first: "hacked", second: "hacked too"}
	r.llm.reply = func(string) (string, error) { return goodReply("BTC", "down", "high", "hack", "Exchange hacked"), nil }
	r.src.Run(context.Background(), r.out)
	if want := []string{"BTC", "BTC hack"}; !slices.Equal(m.asked, want) {
		t.Errorf("the model was asked %q, want %q", m.asked, want)
	}
	if !slices.Equal(r.fetch.calls, []string{first, second}) {
		t.Errorf("fetched %v", r.fetch.calls)
	}
}
