package attention

import (
	"strings"
	"unicode"
)

// thaiSentenceEnds are the particles that close a Thai sentence. Thai writes no full stop;
// one of these before a space is where a sentence ends.
var thaiSentenceEnds = []string{"ครับ", "ค่ะ", "คะ"}

// SplitTitle divides one line of text into a title of at most maxLineRunes characters and
// the rest of the line. Nothing is lost: title + rest is line, white space collapsed, and
// rest keeps the space it starts with. The cut is after the last sentence that fits, else
// at the last space, else (a text with no space to use) between two whole characters.
func SplitTitle(line string) (title, rest string) {
	line = strings.Join(strings.Fields(line), " ")
	r := []rune(line)
	if len(r) <= maxLineRunes {
		return line, ""
	}
	sentence, space := 0, 0
	for i := 1; i <= maxLineRunes; i++ {
		if r[i] != ' ' {
			continue
		}
		space = i
		if endsSentence(r[:i]) {
			sentence = i
		}
	}
	cut := maxLineRunes
	switch {
	case sentence > 0:
		cut = sentence
	case space > 0:
		cut = space
	default:
		// Not between a letter and the vowel or tone mark written on it.
		for cut > 1 && unicode.In(r[cut], unicode.M) {
			cut--
		}
	}
	return string(r[:cut]), string(r[cut:])
}

// endsSentence reports whether r, which a space or the end of the text follows, ends a
// sentence. A full stop after fewer than three letters is an abbreviation ("e.g.", "ธ.ค.").
func endsSentence(r []rune) bool {
	for len(r) > 0 && strings.ContainsRune(`"')]”’`, r[len(r)-1]) {
		r = r[:len(r)-1]
	}
	if len(r) == 0 {
		return false
	}
	switch r[len(r)-1] {
	case '!', '?', '。':
		return true
	case '.':
		n := 0
		for i := len(r) - 2; i >= 0 && (unicode.IsLetter(r[i]) || unicode.In(r[i], unicode.M)); i-- {
			n++
		}
		return n == 0 && len(r) > 1 || n >= 3
	}
	s := string(r[max(0, len(r)-4):])
	for _, end := range thaiSentenceEnds {
		if strings.HasSuffix(s, end) {
			return true
		}
	}
	return false
}

// headline is the least of an item that can be shown without stopping inside a sentence:
// the title, and when its sentence goes on in rest, rest up to where that sentence ends.
func headline(title, rest string) string {
	if rest == "" || endsSentence([]rune(title)) {
		return title
	}
	r := []rune(rest)
	for i := 1; i < len(r); i++ {
		if r[i] == ' ' && endsSentence(r[:i]) {
			return title + string(r[:i])
		}
	}
	return title + rest
}
