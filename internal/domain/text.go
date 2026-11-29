package domain

import (
	"errors"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Text limits in Unicode code points (docs/data-model.md §4). Go, Swift and
// TypeScript count code points the same way; bytes and UTF-16 units differ.
const (
	MaxTitleLength   = 200
	MaxExcerptLength = 500
	MaxDetailsLength = 10_000
)

// MaxNameLength is the most code points in the name of an organization
// or a group (docs/data-model.md §5).
const MaxNameLength = 200

// NormalizeTitle normalizes a task title: [NormalizeLine] for the field
// title, at most [MaxTitleLength] code points.
func NormalizeTitle(s string) (string, error) { return NormalizeLine(s, "title", MaxTitleLength) }

// NormalizeName normalizes the name of an organization or a group:
// [NormalizeLine] for the field name, at most [MaxNameLength] code points.
func NormalizeName(s string) (string, error) { return NormalizeLine(s, nameField, MaxNameLength) }

// NormalizeNamePatch returns a patch of a name with the name normalized
// ([NormalizeName]). Every group and organization has a name, so a
// cleared name is refused; an absent one is returned as it is.
func NormalizeNamePatch(p Patch[string]) (Patch[string], error) {
	if p.Cleared() {
		return Patch[string]{}, Invalid(nameField, ReasonRequired, "the name cannot be cleared")
	}
	v, ok := p.Value()
	if !ok {
		return p, nil
	}
	name, err := NormalizeName(v)
	if err != nil {
		return Patch[string]{}, err
	}
	return Set(name), nil
}

// nameField is the wire name of the name of an organization or a group.
const nameField = "name"

// NormalizeLine trims leading and trailing white space and checks the rules
// of a single line of text, which the field names in its errors: valid
// UTF-8, 1 to limit code points, at least one visible character, and no
// control characters or line and paragraph separators (U+2028, U+2029),
// because the text is shown on one line. White space, format characters
// such as U+200B, variation selectors and the other default-ignorable code
// points, such as the Hangul filler U+3164, are invisible. Nothing else is
// rewritten; in particular no Unicode normalization is applied.
func NormalizeLine(s, field string, limit int) (string, error) {
	// The checks are written as statements rather than the cases of a
	// switch, so that the mutation ratchet sees each condition as covered.
	if !utf8.ValidString(s) {
		return "", Invalid(field, ReasonInvalidText, "the "+field+" is not valid UTF-8")
	}
	s = strings.TrimFunc(s, unicode.IsSpace)
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return "", Invalid(field, ReasonRequired, "the "+field+" is empty")
	}
	if n > limit {
		return "", tooLong(field, limit, n)
	}
	if strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return "", Invalid(field, ReasonInvalidText, "the "+field+" contains a control character")
	}
	if strings.ContainsFunc(s, isSeparator) {
		return "", Invalid(field, ReasonInvalidText, "the "+field+" contains a line or paragraph separator")
	}
	if strings.IndexFunc(s, isContent) < 0 {
		return "", Invalid(field, ReasonRequired, "the "+field+" has only invisible characters")
	}
	return s, nil
}

// NameKey returns the key that names are compared by (docs/data-model.md
// §5): the name with each code point replaced by its Unicode simple
// lowercase mapping, and no normalization. "Acme" and "ACME" have one key;
// a composed and a decomposed "Dvořák" have two. A simple mapping maps one
// code point to one, so the key has as many code points as the name.
//
// The mapping comes from the Unicode tables of the toolchain, and a newer
// version can map a code point that an older one left as it is (Unicode 16
// added capitals such as U+1C89). So the key is computed when a name is
// set and stored with it, and an entity read back keeps its stored key.
func NameKey(name string) string { return strings.Map(unicode.ToLower, name) }

// checkStoredLine checks a line of text read back from the store, which
// the core normalized when it was written: valid UTF-8, 1 to limit code
// points and no control character. It applies no rule that reads the
// Unicode tables of the toolchain, so text that one build stored stays
// readable after the toolchain moves to a newer Unicode version; a stored
// line is not normalized again. [unicode.IsControl] looks only at C0, DEL
// and C1, which no Unicode version changes.
func checkStoredLine(field, s string, limit int) error {
	if !utf8.ValidString(s) {
		return Invalid(field, ReasonInvalidText, "the "+field+" is not valid UTF-8")
	}
	n := utf8.RuneCountInString(s)
	if n == 0 {
		return Invalid(field, ReasonRequired, "the "+field+" is empty")
	}
	if n > limit {
		return tooLong(field, limit, n)
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return Invalid(field, ReasonInvalidText, "the "+field+" contains a control character")
	}
	return nil
}

// checkStoredName checks a stored name and its stored key
// ([checkStoredLine]). The key is not computed again: it must only be
// valid UTF-8 with as many code points as the name, as the schema
// requires.
func checkStoredName(name, key string) error {
	if err := checkStoredLine(nameField, name, MaxNameLength); err != nil {
		return err
	}
	if !utf8.ValidString(key) || utf8.RuneCountInString(key) != utf8.RuneCountInString(name) {
		return errors.New("the name key " + strconv.Quote(key) + " does not have as many characters as the name")
	}
	return nil
}

// isSeparator reports a line or paragraph separator, which breaks the line
// in text that is shown on one line.
func isSeparator(r rune) bool { return unicode.In(r, unicode.Zl, unicode.Zp) }

// isContent reports a visible character, which a line of text needs at
// least one of. White space, format characters, variation selectors and
// the other default-ignorable code points show no glyph of their own.
// Controls are refused before this check.
func isContent(r rune) bool {
	return !unicode.IsSpace(r) && !unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

// CheckExcerpt checks an optional excerpt; "" means none.
func CheckExcerpt(s string) error { return checkBody("excerpt", s, MaxExcerptLength) }

// CheckDetails checks optional details; "" means none.
func CheckDetails(s string) error { return checkBody("details", s, MaxDetailsLength) }

// checkBody accepts multi-line text: tab, line feed and carriage return are
// the only control characters allowed. The text is stored as given.
func checkBody(field, s string, limit int) error {
	if !utf8.ValidString(s) {
		return Invalid(field, ReasonInvalidText, "the "+field+" is not valid UTF-8")
	}
	if n := utf8.RuneCountInString(s); n > limit {
		return tooLong(field, limit, n)
	}
	if strings.IndexFunc(s, isForbiddenInBody) >= 0 {
		return Invalid(field, ReasonInvalidText, "the "+field+" contains a control character")
	}
	return nil
}

func isForbiddenInBody(r rune) bool {
	return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
}

func tooLong(field string, limit, n int) error {
	return Invalid(field, ReasonTooLong,
		"the "+field+" has "+strconv.Itoa(n)+" characters; the limit is "+strconv.Itoa(limit))
}

// MaxProgramName is the most code points in the name a local program
// gives for itself.
const MaxProgramName = 64

// ValidProgramName reports whether name can be the name a local program
// gives for itself, which the audit records of its commands keep: 1 to
// [MaxProgramName] code points of valid UTF-8, each a letter, mark,
// number, punctuation, symbol or the ASCII space ([unicode.IsPrint]), and
// not only spaces. Control characters, NUL among them, and invisible
// format characters such as the bidirectional controls are refused, so a
// name cannot break a reader of the audit trail or hide and reorder what
// it shows; a name of spaces shows nothing. The name proves nothing about
// the program.
func ValidProgramName(name string) bool {
	if !utf8.ValidString(name) {
		return false
	}
	n, spaces := 0, 0
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
		if r == ' ' {
			spaces++
		}
		n++
	}
	return spaces < n && n <= MaxProgramName
}
