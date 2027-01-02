package sources

import (
	"net/url"
	"strings"
)

// A list page is a rolling page of headlines, not an article. It mixes many events, so it
// would "agree" with any report and is no second site. These closed sets say which
// addresses are clearly one; anything else is read, and the parser is told the same.
var (
	// newsListWords as the last part of a path name a list.
	newsListWords = map[string]bool{
		"news": true, "latest": true, "latest-news": true, "latest-updates": true, "updates": true,
		"headlines": true, "articles": true, "blog": true, "press": true,
	}
	// newsListParents before the last part make it the name of a tag, category or topic.
	newsListParents = map[string]bool{"tag": true, "tags": true, "category": true, "topic": true, "topics": true}
	// newsItemParams name one item of a site in the query (/?p=123, /news.php?id=5): such
	// an address is not judged by its path.
	newsItemParams = []string{"p", "id", "article", "articleid", "article_id", "story", "storyid", "newsid", "news_id"}
	newsPageExts   = []string{".html", ".htm", ".php", ".asp", ".aspx", ".shtml", ".jsp"}
)

// newsListPage says whether the address is clearly a list: a site's front page, or a path
// that ends in a generic word or names a tag, category or topic. Letter case, a trailing
// slash, a page extension and a final "index" do not matter.
func newsListPage(clean string) bool {
	u, err := url.Parse(clean)
	if err != nil {
		return false
	}
	query := u.Query()
	for _, k := range newsItemParams {
		if query.Get(k) != "" {
			return false
		}
	}
	parts := strings.FieldsFunc(strings.ToLower(u.Path), func(r rune) bool { return r == '/' })
	if last := len(parts) - 1; last >= 0 {
		for _, ext := range newsPageExts {
			if rest, ok := strings.CutSuffix(parts[last], ext); ok {
				parts[last] = rest
				break
			}
		}
		if parts[last] == "index" {
			parts = parts[:last]
		}
	}
	last := len(parts) - 1
	return last < 0 || newsListWords[parts[last]] || (last > 0 && newsListParents[parts[last-1]])
}
