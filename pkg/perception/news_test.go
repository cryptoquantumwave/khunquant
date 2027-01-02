package perception

import (
	"strings"
	"testing"
	"unicode"
)

func TestNewsQueryAndKinds(t *testing.T) {
	for _, c := range []struct{ kind, event, want string }{
		{NewsKindCrypto, "", "HYPE crypto news"},
		{NewsKindStock, "", "HYPE stock news"},
		{"", "", "HYPE news"},
		{NewsKindMixed, "", "HYPE news"},
		{"anything else", "", "HYPE news"},
		{NewsKindCrypto, "hack", "HYPE crypto hack news"},
		{"", "hack", "HYPE hack news"},
	} {
		if got := NewsQuery("HYPE", c.kind, c.event); got != c.want {
			t.Errorf("NewsQuery(%q, %q) = %q, want %q", c.kind, c.event, got, c.want)
		}
	}
	for class, want := range map[AssetClass]string{
		ClassCrypto: NewsKindCrypto, ClassTHEquity: NewsKindStock, ClassUSEquity: NewsKindStock,
		ClassCash: "", ClassUnknown: "", "": "",
	} {
		if got := NewsKindOfClass(class); got != want {
			t.Errorf("NewsKindOfClass(%q) = %q, want %q", class, got, want)
		}
	}
	c, s, m := NewsKindCrypto, NewsKindStock, NewsKindMixed
	for _, x := range [][3]string{{"", "", ""}, {c, "", c}, {"", s, s}, {c, c, c}, {c, s, m}, {m, c, m}, {m, "", m}} {
		if got, back := MergeNewsKinds(x[0], x[1]), MergeNewsKinds(x[1], x[0]); got != x[2] || back != x[2] {
			t.Errorf("merge %q %q = %q and %q, want %q", x[0], x[1], got, back, x[2])
		}
	}
}

// A cut never parts a Thai consonant from its vowel or tone marks.
func TestCleanNewsLine_ThaiMarksStayWithTheirLetter(t *testing.T) {
	const word = "ที่" // a consonant with a vowel above and a tone mark
	in := strings.Repeat(word, 10)
	if got := CleanNewsLine(in, 30); got != in {
		t.Errorf("a line at the limit changed: %q", got)
	}
	for limit := 2; limit < 30; limit++ {
		got := CleanNewsLine(in, limit)
		rest, cut := strings.CutSuffix(got, "…")
		if !cut || len([]rune(got)) > limit {
			t.Fatalf("limit %d: %q", limit, got)
		}
		if rest != strings.Repeat(word, len([]rune(rest))/3) {
			t.Errorf("limit %d: %q ends inside a letter", limit, got)
		}
	}
	// Zero-width spaces that break Thai words are dropped, marks are kept.
	if got := CleanNewsLine("ข่าว\u200bใหม่", 50); got != "ข่าวใหม่" || !unicode.Is(unicode.Mn, []rune(got)[1]) {
		t.Errorf("got %q", got)
	}
}
