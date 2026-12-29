// Package nodetext cleans text that a node sent before a person sees it:
// names, descriptions and command lines are the node's, and a node may be
// hostile. Control characters and direction overrides go, so text cannot
// move a terminal's cursor or reorder what it shows; tabs and line breaks
// become spaces; invalid UTF-8 becomes U+FFFD; and each text is bounded.
package nodetext

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Clean is s without control and format characters, at most max runes; a
// cut text ends with "…".
func Clean(s string, max int) string {
	var b strings.Builder
	n := 0
	for i := 0; i < len(s) && n < max; {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case r == utf8.RuneError && size == 1:
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		if n == max-1 && i < len(s) {
			b.WriteRune('…')
			return b.String()
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
