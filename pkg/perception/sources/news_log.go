package sources

import (
	"errors"
	"strconv"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
	"github.com/cryptoquantumwave/khunquant/pkg/proactive"
)

const (
	// newsLogPages and newsLogDomain bound the line of a run.
	newsLogPages  = 24
	newsLogDomain = 64
	newsLogClass  = 24
)

// newsRunLog is what one run says about itself in one INFO line. It holds counts, asset
// symbols, registrable domains and words of the code's own: no address, no title, no text of a
// page and nothing a model wrote that is not one of the closed enumerations.
type newsRunLog struct {
	assets, links, seen, followups, more int
	pages                                []string
	searches                             []string
	maxSearches, moreSearches            int
}

// search records one search that was asked for: "<asset> model|engine <outcome>".
func (l *newsRunLog) search(asset, by, outcome string) {
	if len(l.searches) >= l.maxSearches {
		l.moreSearches++
		return
	}
	l.searches = append(l.searches, asset+" "+by+" "+outcome)
}

func modelOutcome(links int, err error) string {
	switch {
	case errors.Is(err, proactive.ErrTurnSkipped):
		return "failed:no_budget"
	case err != nil:
		return "failed:" + newsCallClass(err)
	}
	return "ok links=" + strconv.Itoa(links)
}

// newsCallClass is the class of a failed model call, "failed" when the caller gave none or
// what it gave is not a short word.
func newsCallClass(err error) string {
	var call *NewsCallError
	if !errors.As(err, &call) || call.Class == "" || len(call.Class) > newsLogClass ||
		strings.Trim(call.Class, "abcdefghijklmnopqrstuvwxyz_") != "" {
		return "failed"
	}
	return call.Class
}

func joinBounded(entries []string, more int) string {
	out := strings.Join(entries, "; ")
	if more > 0 {
		out += "; +" + strconv.Itoa(more) + " more"
	}
	return out
}

func (l *newsRunLog) page(domain, outcome string) {
	if len(l.pages) >= newsLogPages {
		l.more++
		return
	}
	if len(domain) > newsLogDomain {
		domain = strings.ToValidUTF8(domain[:newsLogDomain], "")
	}
	l.pages = append(l.pages, domain+" "+outcome)
}

func (l *newsRunLog) write() {
	logger.InfoCF("perception", "News run", map[string]any{
		"assets": l.assets, "links": l.links, "seen": l.seen, "followups": l.followups,
		"searches": joinBounded(l.searches, l.moreSearches), "pages": joinBounded(l.pages, l.more),
	})
}

// newsFetchOutcome names a failed fetch without anything of what the page or the network
// said.
func newsFetchOutcome(err error) string {
	var page *NewsPageError
	switch {
	case !errors.As(err, &page):
		return "fetch:failed"
	case page.Status >= 200 && page.Status < 300:
		return "fetch:not_text"
	}
	return "fetch:" + strconv.Itoa(page.Status)
}
