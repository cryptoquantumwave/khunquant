package sources

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

func TestNews_ARunSaysWhatCameOfEveryPage(t *testing.T) {
	tap := tapNews(t)
	f := &statusFetch{status: map[string]int{"https://gone.example.com/a": 404, "https://pdf.example.org/a": 200}}
	f.pages = map[string]string{}
	r := newRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.5, Held: true}}, func(o *NewsOptions) { o.Fetch = f })
	urls := []string{"https://gone.example.com/a", "https://pdf.example.org/a", "https://nowhere.example.net/a"}
	replies := []string{
		"SECRETPROSE",
		strings.Replace(goodReply("BTC", "down", "high", "hack", "SECRETSUMMARY"), newsNow.Add(-3*time.Hour).Format(time.RFC3339), "2020-01-01", 1),
		goodReply("BTC", "down", "high", "hack", "SECRETSUMMARY"),
	}
	for i := range replies {
		u := fmt.Sprintf("https://site%d.sample.org/SECRETPATH", i)
		f.pages[u] = "SECRETTEXT"
		urls = append(urls, u)
	}
	r.search.results["BTC"] = urls[:4]
	r.llm.reply = func(string) (string, error) { next := replies[0]; replies = replies[1:]; return next, nil }
	r.src.Run(context.Background(), r.out)
	r.search.results["BTC"] = urls[4:]
	r.src.Run(context.Background(), r.out)

	for _, want := range []string{
		"News run", "example.com fetch:404", "example.org fetch:not_text", "example.net fetch:failed",
		"sample.org refused:not_json", "sample.org refused:old", "sample.org relevant:down/hack/high sites=1",
	} {
		if tap.count(want) == 0 {
			t.Errorf("no %q in the log", want)
		}
	}
	if n := tap.count("News run"); n != 2 {
		t.Errorf("%d lines for 2 runs", n)
	}
	for _, secret := range []string{"SECRET", "https://"} {
		if tap.count(secret) != 0 {
			t.Errorf("%q is in the log", secret)
		}
	}
	if got := r.src.Stats().Refused; got != (NewsRefusals{NotJSON: 1, Old: 1}) {
		t.Errorf("refusals = %+v", got)
	}
}

func TestNewsRunLog_IsBounded(t *testing.T) {
	tap := tapNews(t)
	var l newsRunLog
	for range newsLogPages + 7 {
		l.page(strings.Repeat("d", 300), "irrelevant")
	}
	l.write()
	if tap.count("+7 more") != 1 || tap.count(strings.Repeat("d", newsLogDomain+1)) != 0 || tap.count("irrelevant") != newsLogPages {
		t.Errorf("unbounded line")
	}
}

// A search and a parse that fail are named with why, and with nothing the provider said.
func TestNews_ARunSaysWhatCameOfEverySearch(t *testing.T) {
	tap := tapNews(t)
	m := &fakeModel{err: &NewsCallError{Class: "rate_limit", Cause: errors.New("SECRET")}, links: map[string][]string{}}
	r := newRig(t, oneAsset, func(o *NewsOptions) { o.Model = m })
	r.article("BTC", "https://news.example.com/a", "x")
	r.llm.reply = func(string) (string, error) { return "", &NewsCallError{Class: "deadline"} }
	r.src.Run(context.Background(), r.out)

	m.err = fmt.Errorf("%w (SECRET)", proactive.ErrTurnSkipped)
	r.search.err = ErrNewsSearchRefused
	r.src.Run(context.Background(), r.out)

	m.err = errors.New("SECRET")
	r.search.err = errors.New("SECRET")
	r.llm.reply = func(string) (string, error) { return "", &NewsCallError{Class: "SECRET text of a provider"} }
	r.src.Run(context.Background(), r.out)
	m.err, r.search.err = nil, nil
	m.links["BTC"] = []string{"https://other.sample.org/b"}
	r.fetch.pages["https://other.sample.org/b"] = "y"
	r.src.Run(context.Background(), r.out)

	for _, want := range []string{
		"BTC model failed:rate_limit; BTC engine ok links=1", "example.com parse_failed:deadline",
		"BTC model failed:no_budget; BTC engine failed:refused", "BTC model failed:failed; BTC engine failed:failed",
		"BTC model ok links=1", "sample.org parse_failed:failed",
	} {
		if tap.count(want) == 0 {
			t.Errorf("no %q in the log", want)
		}
	}
	if tap.count("SECRET") != 0 {
		t.Error("the provider's text is in the log")
	}
}

func TestNewsRunLog_SearchesAreBounded(t *testing.T) {
	tap := tapNews(t)
	l := newsRunLog{maxSearches: 3}
	for range 5 {
		l.search("BTC", "engine", "ok links=1")
	}
	l.write()
	if tap.count("BTC engine") != 3 || tap.count("+2 more") != 1 {
		t.Errorf("unbounded searches")
	}
}
