package sources

import (
	"errors"
	"strconv"
	"strings"

	"github.com/cryptoquantumwave/khunquant/pkg/logger"
)

const (
	// newsLogPages and newsLogDomain bound the line of a run.
	newsLogPages  = 24
	newsLogDomain = 64
)

// newsRunLog is what one run says about itself in one INFO line. It holds counts,
// registrable domains and words of the code's own: no address, no title, no text of a
// page and nothing a model wrote that is not one of the closed enumerations.
type newsRunLog struct {
	assets, links, seen, followups, more int
	pages                                []string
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
	pages := strings.Join(l.pages, "; ")
	if l.more > 0 {
		pages += "; +" + strconv.Itoa(l.more) + " more"
	}
	logger.InfoCF("perception", "News run", map[string]any{
		"assets": l.assets, "links": l.links, "seen": l.seen, "followups": l.followups, "pages": pages,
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
