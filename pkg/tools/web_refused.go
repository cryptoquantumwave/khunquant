package tools

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// ErrSearchRefused says that the search provider refused the search because it was
// automated: a bot check, or a status that means the same. It is accepted as the answer:
// nothing here retries it, changes the request or tries to pass the check.
var ErrSearchRefused = errors.New("the search provider refused automated searches")

// searchHelp ends the error of a search that brought no answer. The providers it names are
// the ones that win over DuckDuckGo when both are enabled.
const searchHelp = "Nothing was searched, which is not the same as no results. " +
	"Do not repeat the search; tell the user. To get web search working, the owner can set up another search provider, " +
	"such as Brave or Tavily, in the console under Config, Raw Config (tools.web)."

// duckDuckGoStatusError is the error of an answer that is not a 200: DuckDuckGo sends its
// bot check with a 202.
func duckDuckGoStatusError(status int) error {
	switch status {
	case http.StatusAccepted, http.StatusForbidden, http.StatusTooManyRequests:
		return fmt.Errorf("%w (DuckDuckGo, HTTP %d). %s", ErrSearchRefused, status, searchHelp)
	}
	return fmt.Errorf("DuckDuckGo answered with HTTP %d instead of results. %s", status, searchHelp)
}

// duckDuckGoNoLinks judges a page with status 200 and no result link: nil only when the page
// itself says that there are no results.
func duckDuckGoNoLinks(page string) error {
	refused, empty := readNoLinksPage(page)
	switch {
	case refused:
		return fmt.Errorf("%w (DuckDuckGo, a bot check). %s", ErrSearchRefused, searchHelp)
	case empty:
		return nil
	}
	return fmt.Errorf("DuckDuckGo answered with a page that is not a result page. %s", searchHelp)
}

// readNoLinksPage says whether a page is a bot check and whether it is an empty result page.
// It reads elements, not raw text: the page repeats the query, which may hold any word.
func readNoLinksPage(page string) (refused, empty bool) {
	z := html.NewTokenizer(strings.NewReader(page))
	inTitle := false
	for {
		switch z.Next() {
		case html.ErrorToken: // the end of the page
			return refused, empty
		case html.TextToken:
			text := strings.ToLower(strings.Join(strings.Fields(string(z.Text())), " "))
			empty = empty || (!inTitle && (text == "no results." || text == "no results"))
		case html.EndTagToken:
			if name, _ := z.TagName(); string(name) == "title" {
				inTitle = false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			inTitle = inTitle || tok.Data == "title"
			for _, a := range tok.Attr {
				switch a.Key {
				case "class":
					for _, c := range strings.Fields(a.Val) {
						refused = refused || strings.HasPrefix(c, "anomaly-modal")
						empty = empty || slices.Contains([]string{"no-results", "result--no-result"}, c)
					}
				case "src", "action":
					refused = refused || strings.Contains(a.Val, "/anomaly.js")
				}
			}
		}
	}
}

// unansweredSearch is the error of a provider that answered without having searched.
func unansweredSearch(provider, what string) error {
	return fmt.Errorf("%s %s. Nothing was searched, which is not the same as no results", provider, what)
}

// jsonHolds reports whether a raw JSON value holds anything: it is not absent, null or an
// empty list or object.
func jsonHolds(raw []byte) bool {
	switch strings.Join(strings.Fields(string(raw)), "") {
	case "", "null", "[]", "{}", `""`:
		return false
	}
	return true
}
