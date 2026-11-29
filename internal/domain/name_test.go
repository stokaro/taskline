package domain_test

import (
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

// coder is a ZWJ emoji sequence of three code points: woman, zero-width
// joiner, laptop.
const coder = "👩\u200d💻"

func TestNormalizeName(t *testing.T) {
	t.Parallel()
	// 66 sequences are 198 code points.
	sequences := strings.Repeat(coder, 66)
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "Acme Synthetic", "Acme Synthetic"},
		{"trims", "  Acme \t", "Acme"},
		{"200 code points of ZWJ sequences", sequences + "ab", sequences + "ab"},
		{"200 code points of emoji", strings.Repeat("🙂", 200), strings.Repeat("🙂", 200)},
		{"a flag is two code points", strings.Repeat("🇨🇿", 100), strings.Repeat("🇨🇿", 100)},
		{"composed stays composed", "Dvořák", "Dvořák"},
		{"decomposed stays decomposed", "Dvořák", "Dvořák"},
		{"edge separators are trimmed", "\u2028Acme\u2029", "Acme"},
		// A code point no Unicode version assigns yet passes, so a name
		// typed on a system with newer tables, such as a new emoji, is kept.
		{"an unassigned code point", "Team \u0378", "Team \u0378"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.NormalizeName(tc.in)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

func TestNormalizeNamePatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	set, err := domain.NormalizeNamePatch(domain.Set("  Clients "))
	c.Assert(err, qt.IsNil)
	c.Assert(set, qt.Equals, domain.Set("Clients"))
	absent, err := domain.NormalizeNamePatch(domain.Patch[string]{})
	c.Assert(err, qt.IsNil)
	c.Assert(absent.IsZero(), qt.IsTrue)

	_, err = domain.NormalizeNamePatch(domain.Clear[string]())
	assertFieldError(c, err, "name", domain.ReasonRequired)
	c.Assert(err, qt.ErrorMatches, "name: the name cannot be cleared")
	_, err = domain.NormalizeNamePatch(domain.Set(" "))
	assertFieldError(c, err, "name", domain.ReasonRequired)
	c.Assert(err, qt.ErrorMatches, "name: the name is empty")
}

func TestNormalizeNameRefuses(t *testing.T) {
	t.Parallel()
	sequences := strings.Repeat(coder, 66)
	tests := []struct {
		name   string
		in     string
		reason string
		msg    string
	}{
		{
			"201 code points of ZWJ sequences", sequences + "abc", domain.ReasonTooLong,
			"name: the name has 201 characters; the limit is 200",
		},
		{
			"a ZWJ sequence past the limit", strings.Repeat("a", 198) + coder, domain.ReasonTooLong,
			"name: the name has 201 characters; the limit is 200",
		},
		{
			"201 emoji", strings.Repeat("🙂", 201), domain.ReasonTooLong,
			"name: the name has 201 characters; the limit is 200",
		},
		{"empty", "", domain.ReasonRequired, "name: the name is empty"},
		{"only white space", " 　 ", domain.ReasonRequired, "name: the name is empty"},
		{"only a zero-width joiner", "\u200d", domain.ReasonRequired, "name: the name has only invisible characters"},
		{
			"only invisible characters", "\u200b\u2060\ufe0f\u3164", domain.ReasonRequired,
			"name: the name has only invisible characters",
		},
		{
			"inner line separator", "Acme\u2028Synthetic", domain.ReasonInvalidText,
			"name: the name contains a line or paragraph separator",
		},
		{
			"inner paragraph separator", "Acme\u2029Synthetic", domain.ReasonInvalidText,
			"name: the name contains a line or paragraph separator",
		},
		{"line feed", "Acme\nSynthetic", domain.ReasonInvalidText, "name: the name contains a control character"},
		{"invalid UTF-8", "Acme\xff", domain.ReasonInvalidText, "name: the name is not valid UTF-8"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.NormalizeName(tc.in)
			c.Assert(got, qt.Equals, "")
			assertFieldError(c, err, "name", tc.reason)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// TestNormalizeLineNamesItsField checks that the field and the limit come
// from the caller, at the limit and one past it.
func TestNormalizeLineNamesItsField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	got, err := domain.NormalizeLine(" abc ", "label", 3)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, "abc")
	_, err = domain.NormalizeLine("abcd", "label", 3)
	assertFieldError(c, err, "label", domain.ReasonTooLong)
	c.Assert(err, qt.ErrorMatches, "label: the label has 4 characters; the limit is 3")
	_, err = domain.NormalizeLine("\u200b", "label", 3)
	c.Assert(err, qt.ErrorMatches, "label: the label has only invisible characters")
}

func TestNameKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		a, b    string
		collide bool
	}{
		{"case", "Acme", "ACME", true},
		{"Cyrillic case with Ё", "Ёлка", "ёлка", true},
		{"Greek final sigma is its own letter", "ΟΔΟΣ", "οδος", false},
		{"Czech case", "DVOŘÁK", "dvořák", true},
		{"composed and decomposed", "Dvořák", "Dvořák", false},
		{"composed and decomposed é", "é", "é", false},
		{"no folding of ß", "Straße", "STRASSE", false},
		{"emoji", coder, coder, true},
		{"skin tone is part of the name", "👍", "👍🏽", false},
		{"spaces are kept", "a b", "ab", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			c.Assert(domain.NameKey(tc.a) == domain.NameKey(tc.b), qt.Equals, tc.collide,
				qt.Commentf("%q and %q", domain.NameKey(tc.a), domain.NameKey(tc.b)))
		})
	}
}

// TestNameKeyKeepsTheLength checks what the schema relies on: the key of
// a name has as many code points as the name, so the stored key can be
// checked against the name without Go.
func TestNameKeyKeepsTheLength(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.String().Draw(t, "name")
		key := domain.NameKey(name)
		if utf8.RuneCountInString(key) != utf8.RuneCountInString(name) {
			t.Fatalf("NameKey(%q) = %q changes the length", name, key)
		}
		for i, r := range []rune(key) {
			if want := unicode.ToLower([]rune(name)[i]); r != want {
				t.Fatalf("NameKey(%q) has %q at %d, want %q", name, r, i, want)
			}
		}
	})
}

// FuzzNormalizeLine checks the rules of a line for any field name and
// limit: a result is trimmed, a substring of the input, one line with a
// visible character and within the limit, and normalizing it again keeps
// it; a refusal names the field.
func FuzzNormalizeLine(f *testing.F) {
	for _, s := range []string{"", " a ", coder, "a\u2028b", "\u200b", "\xff", "Ёлка", strings.Repeat("ж", 201)} {
		f.Add(s, 200)
	}
	f.Add("abcd", 3)
	f.Fuzz(func(t *testing.T, in string, limit int) {
		limit = 1 + int(uint(limit)%300)
		got, err := domain.NormalizeLine(in, "label", limit)
		if err != nil {
			var fe *domain.FieldError
			if !errors.As(err, &fe) || fe.Field != "label" || !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("NormalizeLine(%q) failed without a label FieldError: %v", in, err)
			}
			return
		}
		if n := utf8.RuneCountInString(got); n < 1 || n > limit {
			t.Fatalf("NormalizeLine(%q, %d) = %q has %d code points", in, limit, got, n)
		}
		if strings.TrimFunc(got, unicode.IsSpace) != got || !strings.Contains(in, got) {
			t.Fatalf("NormalizeLine(%q) = %q is not the trimmed input", in, got)
		}
		if !utf8.ValidString(got) || !isSingleLine(got) || !hasContent(got) {
			t.Fatalf("NormalizeLine(%q) = %q is not one visible line", in, got)
		}
		if again, err := domain.NormalizeLine(got, "label", limit); err != nil || again != got {
			t.Fatalf("NormalizeLine is not idempotent on %q: %q, %v", got, again, err)
		}
	})
}
