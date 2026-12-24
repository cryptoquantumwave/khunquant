package attention

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestSplitTitle(t *testing.T) {
	thaiClause := strings.Repeat("ราคาขยับ", 8) // 64 characters
	for name, tc := range map[string]struct{ in, title, rest string }{
		"short":             {"BTC fell  6%", "BTC fell 6%", ""},
		"at a sentence end": {strings.Repeat("a", 60) + ". " + strings.Repeat("b ", 90) + "tail", strings.Repeat("a", 60) + ".", " " + strings.Repeat("b ", 90) + "tail"},
		"the last sentence that fits": {
			"One goes here. Two goes here. " + strings.Repeat("x", 200), "One goes here. Two goes here.", " " + strings.Repeat("x", 200),
		},
		"an abbreviation or a decimal is no end": {
			"Check e.g. the 1.5 line " + strings.Repeat("x", 200), "Check e.g. the 1.5 line", " " + strings.Repeat("x", 200),
		},
		"a Thai particle ends a sentence": {
			thaiClause + "ครับ " + thaiClause + " " + strings.Repeat("ก", 200), thaiClause + "ครับ", " " + thaiClause + " " + strings.Repeat("ก", 200),
		},
		"Thai at a space": {
			thaiClause + " " + thaiClause + " " + strings.Repeat("ก", 200), thaiClause + " " + thaiClause, " " + strings.Repeat("ก", 200),
		},
		"no space at all": {strings.Repeat("ก", 450), strings.Repeat("ก", 200), strings.Repeat("ก", 250)},
	} {
		t.Run(name, func(t *testing.T) {
			title, rest := SplitTitle(tc.in)
			if title != tc.title || rest != tc.rest {
				t.Fatalf("SplitTitle = %q + %q\nwant %q + %q", title, rest, tc.title, tc.rest)
			}
		})
	}
}

// A cut with no space to use never parts a letter from the vowel or tone mark on it.
func TestSplitTitle_HardCutKeepsACharacterWhole(t *testing.T) {
	for pad := 0; pad < 4; pad++ {
		in := strings.Repeat("ก", pad) + strings.Repeat("ที่", 200)
		title, rest := SplitTitle(in)
		if title+rest != in {
			t.Fatal("text was lost")
		}
		if first, _ := utf8.DecodeRuneInString(rest); unicode.In(first, unicode.M) {
			t.Fatalf("pad %d: the rest starts with a mark: %q", pad, rest[:12])
		}
	}
}
