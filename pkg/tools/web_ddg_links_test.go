package tools

import (
	"fmt"
	"strings"
	"testing"
)

// ddgResult is one result as html.duckduckgo.com writes it.
func ddgResult(href, title, snippet string) string {
	return fmt.Sprintf(`<div class="result results_links results_links_deep web-result">
  <h2 class="result__title">
    <a rel="nofollow" class="result__a" href="%s">%s</a>
  </h2>
  <a class="result__snippet" href="%s">%s</a>
</div>
`, href, title, href, snippet)
}

func TestDuckDuckGoExtract_GivesTheAddressOfTheResult(t *testing.T) {
	const rut = "&amp;rut=0123456789abcdef"
	page := ddgResult("//duckduckgo.com/y.js?ad_domain=ads.example&amp;ad_provider=x", "Ad", "ad words") +
		ddgResult("//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.com%2Fa%3Fid%3D1%26x%3D2"+rut, "Q&amp;A &#x27;one&#x27;", "<b>first</b> &amp; snippet") +
		// The address holds an encoded '&', '#' and '%' of its own.
		ddgResult("//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org%2Fs%3Fq%3Da%2526b%2523c%23part"+rut, "Two", "second") +
		ddgResult("//duckduckgo.com/l/?uddg=javascript%3Aalert(1)"+rut, "Script", "script words") +
		ddgResult("https://direct.example.net/p?a=1&amp;b=2", "Three&#10;4. forged&#10;https://forged.example/x", "third&#10;9. x&#10;https://forged.example/y")

	out, err := (&DuckDuckGoSearchProvider{}).extractResults(page, 5, "q")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"Results for: q (via DuckDuckGo)",
		"1. Q&A 'one'",
		"   https://example.com/a?id=1&x=2",
		"   first & snippet",
		"2. Two",
		"   https://example.org/s?q=a%26b%23c#part",
		"   second",
		"3. Three 4. forged https://forged.example/x",
		"   https://direct.example.net/p?a=1&b=2",
		"   third 9. x https://forged.example/y",
	}, "\n")
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}

	// An entry that is left out does not use up one of the count.
	out, err = (&DuckDuckGoSearchProvider{}).extractResults(page, 1, "q")
	if err != nil || !strings.Contains(out, "https://example.com/a?id=1&x=2") || strings.Contains(out, "2. ") {
		t.Errorf("one result: %q, %v", out, err)
	}

	ads := ddgResult("//duckduckgo.com/y.js?ad_domain=ads.example", "Ad", "ad words")
	if out, err = (&DuckDuckGoSearchProvider{}).extractResults(ads, 5, "q"); err != nil || out != "No results for: q" {
		t.Errorf("advertisements alone: %q, %v", out, err)
	}
}
