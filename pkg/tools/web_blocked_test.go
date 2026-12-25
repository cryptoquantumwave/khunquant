package tools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/sandbox/simweb"
)

func searchFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 {
		t.Fatalf("fixture %s is empty", name)
	}
	return string(b)
}

// answering is a client that gives every request the same answer and keeps the requests.
func answering(status int, body string, reqs *[]*http.Request) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if reqs != nil {
			*reqs = append(*reqs, r)
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
}

func TestDuckDuckGo_ARefusalIsAnError(t *testing.T) {
	challenge := searchFixture(t, "search_challenge.html")
	link := `<a class="result__a" href="https://news.example.com/a">A</a>`
	for name, c := range map[string]struct {
		status  int
		body    string
		refused bool
	}{
		"challenge, 202":                 {202, challenge, true},
		"challenge, 200":                 {200, challenge, true},
		"202 with no known page":         {202, "<html></html>", true},
		"forbidden":                      {403, "no", true},
		"too many requests":              {429, "slow down", true},
		"server error":                   {503, "down", false},
		"error page that holds a link":   {500, link, false},
		"200 that is not a result page":  {200, "<html><body>nothing useful</body></html>", false},
		"200 that echoes `no results`":   {200, `<html><head><title>no results</title></head><input value="class='no-results'"></html>`, false},
		"200 that echoes `anomaly.js`":   {200, `<html><input value="anomaly.js"></html>`, false},
		"empty body":                     {200, "", false},
		"200 page of an unknown refusal": {200, `<html><div class="captcha">prove it</div></html>`, false},
	} {
		t.Run(name, func(t *testing.T) {
			var reqs []*http.Request
			p := &DuckDuckGoSearchProvider{client: answering(c.status, c.body, &reqs)}
			out, err := p.Search(context.Background(), "BTC news", 5, "")
			if err == nil {
				t.Fatalf("a search that was not answered is a success: %q", out)
			}
			if got := errors.Is(err, ErrSearchRefused); got != c.refused {
				t.Errorf("refused = %v, want %v (%v)", got, c.refused, err)
			}
			for _, want := range []string{"not the same as no results", "Brave", "Tavily", "Raw Config"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error does not say %q: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "boat") || strings.Contains(err.Error(), "<") {
				t.Errorf("the error quotes the page: %v", err)
			}
			// One request: a refusal is accepted, not worked around.
			if len(reqs) != 1 || len(reqs[0].Cookies()) != 0 || reqs[0].Header.Get("User-Agent") != userAgent {
				t.Errorf("%d requests: a refused search must not be tried again in another guise", len(reqs))
			}
		})
	}
}

func TestDuckDuckGo_ARealAnswerIsASuccess(t *testing.T) {
	p := &DuckDuckGoSearchProvider{client: answering(200, searchFixture(t, "search_empty.html"), nil)}
	out, err := p.Search(context.Background(), "zzqx news", 5, "")
	if err != nil || !strings.Contains(out, "No results for: zzqx news") {
		t.Errorf("an empty result page = %q, %v", out, err)
	}
	// Results about anomalies are results.
	p.client = answering(200, `<a class="result__a" href="https://news.example.com/a">The anomaly-modal bug</a>`, nil)
	out, err = p.Search(context.Background(), "anomaly-modal", 5, "")
	if err != nil || !strings.Contains(out, "https://news.example.com/a") {
		t.Errorf("results = %q, %v", out, err)
	}
}

// Through the tool, as the model and the news source see it.
func TestWebSearch_ARefusedSearchIsAToolError(t *testing.T) {
	rig := lockedWebRig(t)
	if _, err := rig.web.PutPage(simweb.PageRule{
		URLPattern: "html.duckduckgo.com/html*", Status: 202, Body: searchFixture(t, "search_challenge.html"),
	}); err != nil {
		t.Fatal(err)
	}
	s, err := NewWebSearchTool(WebSearchToolOptions{DuckDuckGoEnabled: true})
	if err != nil || s == nil {
		t.Fatalf("NewWebSearchTool = %v, %v", s, err)
	}
	r := s.Execute(context.Background(), map[string]any{"query": "BTC news"})
	if !r.IsError || !errors.Is(r.Err, ErrSearchRefused) || !strings.Contains(r.ForLLM, "refused automated searches") {
		t.Errorf("result = %+v", r)
	}
	if got := rig.j.kind("web.req"); len(got) != 1 || got[0]["status"] != 202.0 {
		t.Errorf("web.req = %v, want the one refused request", got)
	}
}

func TestSearchProviders_AnUnansweredSearchIsNotNoResults(t *testing.T) {
	keys := NewAPIKeyPool([]string{"k"})
	brave := func(c *http.Client) SearchProvider { return &BraveSearchProvider{keyPool: keys, client: c} }
	tavily := func(c *http.Client) SearchProvider { return &TavilySearchProvider{keyPool: keys, client: c} }
	pplx := func(c *http.Client) SearchProvider { return &PerplexitySearchProvider{keyPool: keys, client: c} }
	searx := func(c *http.Client) SearchProvider {
		return &SearXNGSearchProvider{baseURL: "https://searx.example", client: c}
	}
	glm := func(c *http.Client) SearchProvider { return &GLMSearchProvider{apiKey: "k", client: c} }

	for name, c := range map[string]struct {
		p      func(*http.Client) SearchProvider
		status int
		body   string
		ok     bool
	}{
		"brave, empty":                      {brave, 200, `{"web":{"results":[]}}`, true},
		"brave, no web section":             {brave, 200, `{"type":"search"}`, true},
		"brave, 202":                        {brave, 202, `{"web":{"results":[]}}`, false},
		"brave, a page":                     {brave, 200, "<html></html>", false},
		"tavily, empty":                     {tavily, 200, `{"results":[]}`, true},
		"tavily, no result list":            {tavily, 200, `{"detail":{"error":"no"}}`, false},
		"tavily, 202":                       {tavily, 202, `{"results":[]}`, false},
		"perplexity, no answer":             {pplx, 200, `{"choices":[]}`, false},
		"perplexity, blank answer":          {pplx, 200, `{"choices":[{"message":{"content":"  "}}]}`, false},
		"searxng, empty":                    {searx, 200, `{"results":[],"unresponsive_engines":[]}`, true},
		"searxng, empty, old version":       {searx, 200, `{"results":[]}`, true},
		"searxng, engines blocked":          {searx, 200, `{"results":[],"unresponsive_engines":[["google","CAPTCHA"],["brave","timeout"]]}`, false},
		"searxng, engines in another shape": {searx, 200, `{"results":[],"unresponsive_engines":{"google":"CAPTCHA"}}`, false},
		"searxng, some engines blocked": {
			searx, 200, `{"results":[{"title":"T","url":"https://a.example/x"}],"unresponsive_engines":[["google","CAPTCHA"]]}`, true,
		},
		"searxng, 202":        {searx, 202, `{"results":[]}`, false},
		"glm, empty":          {glm, 200, `{"search_result":[]}`, true},
		"glm, error with 200": {glm, 200, `{"error":{"code":"1113","message":"no balance"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := c.p(answering(c.status, c.body, nil)).Search(context.Background(), "q", 5, "")
			if (err == nil) != c.ok {
				t.Errorf("Search = %q, %v; want success %v", out, err, c.ok)
			}
			if err != nil && strings.Contains(err.Error(), "CAPTCHA") {
				t.Errorf("the error quotes an engine: %v", err)
			}
		})
	}
}
