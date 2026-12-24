package intent

import (
	"regexp"
	"strings"
	"unicode"
)

// chatLanguageWindow is how many of a person's latest messages ChatLanguage goes by. It is
// odd, so that a full window always has a majority.
const chatLanguageWindow = 9

// chatTagRe matches what a channel puts in a message for an attachment ("[image: photo]",
// "[file]"). A transcript, "[voice: ...]", is the person's own words and stays.
var chatTagRe = regexp.MustCompile(`\[(?:image|audio|video|file|sticker)(?::[^\]]*)?\]|\[voice(?::|\])`)

// ChatLanguage is the language a person writes in, "th" or "en", from their messages, oldest
// first: the one most of the last chatLanguageWindow of them are in, or, when two are used
// equally, the one that came first, so that a single pasted text does not change it. It is
// "" when no message tells.
//
// A message with any Thai in it is Thai: Thai chat is full of English words and tickers.
// One without is English only when it has two words, since "ok" and "BTC" are written by
// everyone. Commands, and messages that quote another one, do not count.
func ChatLanguage(texts []string) string {
	thai, english, first := 0, 0, ""
	for i := len(texts) - 1; i >= 0 && thai+english < chatLanguageWindow; i-- {
		switch lang := textLanguage(texts[i]); lang {
		case LanguageThai:
			thai++
			first = lang
		case LanguageEnglish:
			english++
			first = lang
		}
	}
	switch {
	case thai > english:
		return LanguageThai
	case english > thai:
		return LanguageEnglish
	}
	return first
}

func textLanguage(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "/") || strings.HasPrefix(text, "[quoted ") || strings.HasPrefix(text, "[System:") {
		return ""
	}
	words := 0
	for _, w := range strings.Fields(chatTagRe.ReplaceAllString(text, " ")) {
		latin := 0
		for _, r := range w {
			switch {
			case unicode.In(r, unicode.Thai) && unicode.IsLetter(r):
				return LanguageThai
			case unicode.In(r, unicode.Latin):
				latin++
			}
		}
		if latin >= 2 {
			words++
		}
	}
	if words >= 2 {
		return LanguageEnglish
	}
	return ""
}
