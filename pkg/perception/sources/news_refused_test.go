package sources

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

type statusFetch struct {
	fakeFetch
	status map[string]int
}

func (f *statusFetch) Fetch(ctx context.Context, u string, maxChars int) (string, error) {
	text, err := f.fakeFetch.Fetch(ctx, u, maxChars)
	if s := f.status[u]; s != 0 {
		return "", fmt.Errorf("wrapped: %w", &NewsPageError{Status: s})
	}
	return text, err
}

func TestNews_ARefusingPageIsLeftAloneForADay(t *testing.T) {
	urls := []string{
		"https://a.example.com/401", "https://a.example.com/403", "https://a.example.com/404",
		"https://b.sample.org/ok", "https://a.example.com/500",
	}
	f := &statusFetch{status: map[string]int{urls[0]: 401, urls[1]: 403, urls[2]: 404, urls[4]: 500}}
	f.pages = map[string]string{urls[3]: "text"}
	r := newRig(t, []NewsAsset{{Symbol: "BTC", Weight: 0.5, Held: true}}, func(o *NewsOptions) { o.Fetch = f })
	r.search.results["BTC"] = urls

	// Three refusals do not use up the three places of the asset: the page after them is read.
	r.src.Run(context.Background(), r.out)
	if !slices.Equal(f.calls, urls) || r.llm.nCalls != 1 {
		t.Fatalf("fetched %v, %d parses", f.calls, r.llm.nCalls)
	}
	// Not asked again; a server error is.
	f.calls = nil
	r.clock.Advance(23 * time.Hour)
	r.src.Run(context.Background(), r.out)
	if !slices.Equal(f.calls, urls[4:]) {
		t.Errorf("fetched %v, want the page that failed with 500 alone", f.calls)
	}
	f.calls = nil
	r.clock.Advance(time.Hour)
	r.src.Run(context.Background(), r.out)
	if want := []string{urls[0], urls[1], urls[2], urls[4]}; !slices.Equal(f.calls, want) {
		t.Errorf("a day later fetched %v, want %v", f.calls, want)
	}
}

func TestNewsRefused_Statuses(t *testing.T) {
	for _, s := range []int{401, 403, 404, 410, 429, 451} {
		if !newsRefused(&NewsPageError{Status: s}) {
			t.Errorf("%d", s)
		}
	}
	for _, err := range []error{&NewsPageError{Status: 200}, &NewsPageError{Status: 500}, errors.New("timeout")} {
		if newsRefused(err) {
			t.Errorf("%v", err)
		}
	}
}
