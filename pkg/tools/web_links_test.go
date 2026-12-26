package tools

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const fwd = "http://vertexaisearch.cloud.google.com/grounding-api-redirect/"

// linkProxy stands for the network: it answers each forwarding address from to, and any
// other address, which nothing should ask for, with a page. It returns the addresses asked.
func linkProxy(t *testing.T, to map[string]string) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.String())
		mu.Unlock()
		if loc, ok := to[strings.TrimPrefix(r.URL.String(), fwd)]; ok {
			w.Header().Set("Location", loc)
			w.WriteHeader(http.StatusFound)
		}
	}))
	t.Cleanup(s.Close)
	return s.URL, func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(asked) }
}

// Google's forwarding addresses become the pages', so that each counts as its own site;
// the page itself is not asked for, and every other address is left alone.
func TestResolveSearchLinks(t *testing.T) {
	proxy, asked := linkProxy(t, map[string]string{
		"A": "https://news.example.com/a", "B": "https://wire.sample.org/b?x=1", "A2": "https://news.example.com/a",
	})
	got := ResolveSearchLinks(t.Context(), proxy, []string{fwd + "A", "https://plain.example.net/p", fwd + "B", fwd + "A2"})
	if want := []string{"https://news.example.com/a", "https://plain.example.net/p", "https://wire.sample.org/b?x=1"}; !slices.Equal(got, want) {
		t.Errorf("links = %v, want %v", got, want)
	}
	if want := []string{fwd + "A", fwd + "B", fwd + "A2"}; !slices.Equal(asked(), want) {
		t.Errorf("asked for %v, want %v", asked(), want)
	}
}

// Whatever does not lead to a public page of somebody's is dropped, not passed on as a page
// of Google's.
func TestRedTeam_ResolveSearchLinks_BadTargetsAreDropped(t *testing.T) {
	bad := map[string]string{
		"loopback": "http://127.0.0.1:18790/api", "private": "http://10.0.0.1/", "metadata": "http://169.254.169.254/latest",
		"localhost": "http://localhost/x", "file": "file:///etc/passwd", "script": "javascript:alert(1)", "relative": "/next",
		"userinfo": "https://google.com@evil.example/x", "again": fwd + "loopback", "empty": "",
	}
	proxy, asked := linkProxy(t, bad)
	links := []string{fwd + "no-redirect"}
	for k := range bad {
		links = append(links, fwd+k)
	}
	if got := ResolveSearchLinks(t.Context(), proxy, links[:modelSearchMaxLinks]); len(got) != 0 {
		t.Errorf("passed on: %v", got)
	}
	if got := ResolveSearchLinks(t.Context(), proxy, links[modelSearchMaxLinks:]); len(got) != 0 {
		t.Errorf("passed on: %v", got)
	}
	for _, u := range asked() {
		if !strings.HasPrefix(u, fwd) {
			t.Errorf("asked for %s", u)
		}
	}
	if got := ResolveSearchLinks(t.Context(), "://no proxy", []string{fwd + "a", "https://plain.example.net/p"}); !slices.Equal(got, []string{"https://plain.example.net/p"}) {
		t.Errorf("without a client: %v", got)
	}
}

// An address that only looks like Google's is somebody else's page and is not asked for.
func TestIsGoogleRedirect(t *testing.T) {
	for link, want := range map[string]bool{
		"https://vertexaisearch.cloud.google.com/grounding-api-redirect/AbC": true,
		"https://VertexAISearch.cloud.google.com./x":                         true,
		"https://vertexaisearch.cloud.google.com.evil.example/x":             false,
		"https://evil.example/vertexaisearch.cloud.google.com":               false,
		"https://cloud.google.com/blog":                                      false,
		"":                                                                   false,
	} {
		if got := isGoogleRedirect(link); got != want {
			t.Errorf("%q: %v, want %v", link, got, want)
		}
	}
}
