// Package plaintext shows text from an application, such as a route name or a
// file name, inside Frank's own output.
package plaintext

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Quote returns value as it is, or quoted like a Go string if part of it can't
// be seen or could be taken for the text around it. That is an unprintable or
// blank character, a quote at the start, or a space at either end or next to
// another.
func Quote(value string) string {
	if !utf8.ValidString(value) || strings.HasPrefix(value, `"`) || strings.HasSuffix(value, " ") {
		return strconv.Quote(value)
	}
	previous := ' '
	for _, r := range value {

		if blank(r) || previous == ' ' && (r == ' ' || unicode.IsMark(r)) {
			return strconv.Quote(value)
		}
		previous = r
	}
	return value
}

// File is Quote for a file name. It also quotes a name with a colon, because
// Frank writes a colon after a file name.
func File(name string) string {
	shown := Quote(name)
	if shown == name && strings.Contains(name, ":") {
		return strconv.Quote(name)
	}
	return shown
}

func blank(r rune) bool {
	return !unicode.IsPrint(r) ||
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) ||
		strings.ContainsRune("\u2800\ufffc\U00013441\U00013442\U00016fe4\U0001d159", r)
}
