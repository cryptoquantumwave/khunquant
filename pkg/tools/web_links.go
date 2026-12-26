package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// googleRedirectHost serves the addresses Google's search gives as sources: each forwards
// to the page. As they are, every page would seem to be one site of Google's, and the same
// page a new one each time.
const googleRedirectHost = "vertexaisearch.cloud.google.com"

const (
	linkResolveTimeout = 5 * time.Second
	linksResolveTotal  = 20 * time.Second
)

// ResolveSearchLinks returns the addresses a model's search named, with each forwarding
// address of Google's replaced by the page it leads to, every page once. One that cannot be
// resolved is left out: nobody can say whose page it is.
//
// A forwarding address is asked for once, with web_fetch's own client (public addresses
// only, the proxy of tools.web), without reading the answer's body and without following it.
func ResolveSearchLinks(ctx context.Context, proxy string, links []string) []string {
	var client *http.Client
	ctx, cancel := context.WithTimeout(ctx, linksResolveTotal)
	defer cancel()
	out := make([]string, 0, min(len(links), modelSearchMaxLinks))
	for _, link := range links {
		if len(out) == modelSearchMaxLinks {
			break
		}
		if isGoogleRedirect(link) {
			if client == nil {
				fetch, err := NewWebFetchToolWithProxy(0, proxy, 0)
				if err != nil {
					return withoutRedirects(links)
				}
				client = fetch.client
				client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
				defer client.CloseIdleConnections()
			}
			to, err := resolveRedirect(ctx, client, link)
			if err != nil {
				continue
			}
			link = to
		}
		if link != "" && !slices.Contains(out, link) {
			out = append(out, link)
		}
	}
	return out
}

func withoutRedirects(links []string) []string {
	return slices.DeleteFunc(slices.Clone(links), isGoogleRedirect)
}

func isGoogleRedirect(link string) bool {
	u, err := url.Parse(strings.TrimSpace(link))
	return err == nil && strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), googleRedirectHost)
}

// resolveRedirect asks for a forwarding address and returns where it leads.
func resolveRedirect(ctx context.Context, client *http.Client, link string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, linkResolveTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", err
	}
	allowConfiguredProxyFirstHop(req, client.Transport)
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode < 300 || resp.StatusCode > 399 {
		return "", fmt.Errorf("no redirect (HTTP %d)", resp.StatusCode)
	}
	// An absolute address of a public web page, and no second forwarding address.
	to, err := url.Parse(resp.Header.Get("Location"))
	switch {
	case err != nil:
		return "", err
	case (to.Scheme != "http" && to.Scheme != "https") || to.User != nil || isObviousPrivateHost(to.Hostname()):
		return "", errors.New("the redirect leads to no public web page")
	case isGoogleRedirect(to.String()):
		return "", errors.New("the redirect leads to another redirect")
	}
	return to.String(), nil
}
