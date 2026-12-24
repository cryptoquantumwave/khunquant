package perception

import "unicode"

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
