package cli

import (
	"strconv"
	"strings"
)

// display is the form of a stored title or name in a table cell. A
// bidirectional formatting character reorders what a terminal shows after
// it, so a name that holds one could make its row, or the columns after
// it, read as something else. Each is escaped the way strconv.Quote
// escapes it, as \u202e; every other character is shown as it is, so a
// name that spells such an escape reads the same. The core and the JSON
// output keep the text as it is. Result lines quote names with
// strconv.Quote, which escapes these characters too.
func display(s string) string {
	if !strings.ContainsFunc(s, bidiControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if !bidiControl(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// bidiControl reports whether r is a bidirectional formatting character:
// an embedding or override (U+202A to U+202E), an isolate (U+2066 to
// U+2069), or a mark (U+200E, U+200F and U+061C).
func bidiControl(r rune) bool {
	return r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069' || r == '\u200e' || r == '\u200f' || r == '\u061c'
}
