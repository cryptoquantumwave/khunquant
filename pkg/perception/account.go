package perception

import (
	"strings"
	"unicode"
)

// ValidAccountName reports whether s is a usable exchange account name of at most
// max bytes: letters, marks and digits of any script, '.', '_', '-', '@', '+', '#',
// '(', ')' and single inner spaces. Names reach model prompts, chat and ':'-separated keys, so
// everything else is refused, ':' and '/' included, as are the invisible letters
// and marks.
func ValidAccountName(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	prev := ' ' // refuses a leading space
	for _, r := range s {
		switch {
		case r == ' ':
			if prev == ' ' {
				return false
			}
		case unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			return false
		case unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r),
			r == '.', r == '_', r == '-', r == '@', r == '+', r == '#', r == '(', r == ')':
		default:
			return false
		}
		prev = r
	}
	return prev != ' '
}

// displayNameBytes bounds a name shown by DisplayAccountKey.
const displayNameBytes = 64

// DisplayAccountKey is a "provider/account" key safe to write into a note, a prompt
// or a list: the key itself when both parts are usable, else the part that cannot
// be shown replaced by "?". A key is never dropped: a partial total must not read
// as a whole one.
func DisplayAccountKey(key string) string {
	provider, account, found := strings.Cut(key, "/")
	if !ValidAccountName(provider, displayNameBytes) {
		provider = "?"
	}
	if !found {
		return provider
	}
	if !ValidAccountName(account, displayNameBytes) {
		account = "?"
	}
	return provider + "/" + account
}
