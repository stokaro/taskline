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

// assertFieldError checks that err is a validation failure for field with
// the given reason.
func assertFieldError(c *qt.C, err error, field, reason string) {
	c.Helper()
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	var fe *domain.FieldError
	c.Assert(errors.As(err, &fe), qt.IsTrue, qt.Commentf("%v carries no FieldError", err))
	c.Assert(fe.Field, qt.Equals, field)
	c.Assert(fe.Reason, qt.Equals, reason)
	c.Assert(fe.Message, qt.Not(qt.Equals), "")
	c.Assert(err.Error(), qt.Equals, field+": "+fe.Message)
}

func TestNormalizeTitle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "Pay the synthetic invoice", "Pay the synthetic invoice"},
		{"trims ASCII space", "  Call back \t\n", "Call back"},
		{"trims Unicode space", " 　Заплатить ", "Заплатить"},
		{"trims next line", "\u0085Task\u0085", "Task"},
		{"trims line and paragraph separators", "\u2028Task\u2029", "Task"},
		{"format character next to content", "\u200bTask", "\u200bTask"},
		{"combining mark alone is content", "\u0301", "\u0301"},
		{"keeps inner spaces", "a  b", "a  b"},
		{"visible character with a variation selector", "\u2764\ufe0f", "\u2764\ufe0f"},
		{"Hangul filler next to content", "\u3164Task", "\u3164Task"},
		{"Czech", "Zavolat panu Dvořákovi", "Zavolat panu Dvořákovi"},
		{"zero-width joiner is not a control", "👩‍💻 review", "👩‍💻 review"},
		{"no normalization", "é", "é"},
		{"200 Cyrillic letters", strings.Repeat("ж", 200), strings.Repeat("ж", 200)},
		{"200 emoji", strings.Repeat("🙂", 200), strings.Repeat("🙂", 200)},
		{"limit counts after trimming", "  " + strings.Repeat("x", 200) + "  ", strings.Repeat("x", 200)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.NormalizeTitle(tc.in)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

func TestNormalizeTitleRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     string
		reason string
	}{
		{"empty", "", domain.ReasonRequired},
		{"only white space", " \t \n", domain.ReasonRequired},
		{"201 code points", strings.Repeat("ж", 201), domain.ReasonTooLong},
		{"combining marks count", strings.Repeat("é", 101), domain.ReasonTooLong},
		{"invalid UTF-8", "bad \xff byte", domain.ReasonInvalidText},
		{"control at the first byte", "\x00Title", domain.ReasonInvalidText},
		{"lone surrogate encoding", "\xed\xa0\x80", domain.ReasonInvalidText},
		{"inner line feed", "two\nlines", domain.ReasonInvalidText},
		{"inner tab", "a\tb", domain.ReasonInvalidText},
		{"NUL", "a\x00b", domain.ReasonInvalidText},
		{"escape", "a\x1b[31mb", domain.ReasonInvalidText},
		{"delete", "a\x7fb", domain.ReasonInvalidText},
		{"C1 control", "a\u0090b", domain.ReasonInvalidText},
		{"inner next line", "a\u0085b", domain.ReasonInvalidText},
		{"inner line separator", "a\u2028b", domain.ReasonInvalidText},
		{"inner paragraph separator", "a\u2029b", domain.ReasonInvalidText},
		{"only a zero-width space", "\u200b", domain.ReasonRequired},
		{"zero-width spaces around a space", "\u200b \u200b", domain.ReasonRequired},
		{"only format characters", "\u200d\u2060\ufeff\u00ad", domain.ReasonRequired},
		{"only a Hangul filler", "\u3164", domain.ReasonRequired},
		{"only a Hangul choseong filler", "\u115f", domain.ReasonRequired},
		{"only a Hangul jungseong filler", "\u1160", domain.ReasonRequired},
		{"only a halfwidth Hangul filler", "\uffa0", domain.ReasonRequired},
		{"only a variation selector", "\ufe0f", domain.ReasonRequired},
		{"only a supplementary variation selector", "\U000e0100", domain.ReasonRequired},
		{"only a combining grapheme joiner", "\u034f", domain.ReasonRequired},
		{"only a Khmer inherent vowel", "\u17b4", domain.ReasonRequired},
		{"invisible characters around a space", "\u3164 \ufe0f", domain.ReasonRequired},
		{"201 zero-width spaces", strings.Repeat("\u200b", 201), domain.ReasonTooLong},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.NormalizeTitle(tc.in)
			c.Assert(got, qt.Equals, "")
			assertFieldError(c, err, "title", tc.reason)
		})
	}
}

func TestTooLongMessageCountsCodePoints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := domain.NormalizeTitle(strings.Repeat("ж", 201))
	c.Assert(err, qt.ErrorMatches, "title: the title has 201 characters; the limit is 200")
}

func TestCheckBodies(t *testing.T) {
	t.Parallel()
	checks := []struct {
		field string
		check func(string) error
		limit int
	}{
		{"excerpt", domain.CheckExcerpt, domain.MaxExcerptLength},
		{"details", domain.CheckDetails, domain.MaxDetailsLength},
	}
	for _, ch := range checks {
		t.Run(ch.field, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			for _, ok := range []string{
				"",
				"  kept as given  ",
				"line one\nline two\r\n\tindented",
				strings.Repeat("ř", ch.limit),
			} {
				c.Assert(ch.check(ok), qt.IsNil, qt.Commentf("%q", ok))
			}
			assertFieldError(c, ch.check(strings.Repeat("ř", ch.limit+1)), ch.field, domain.ReasonTooLong)
			assertFieldError(c, ch.check("bad \xc3"), ch.field, domain.ReasonInvalidText)
			assertFieldError(c, ch.check("nul \x00"), ch.field, domain.ReasonInvalidText)
			assertFieldError(c, ch.check("bell \a"), ch.field, domain.ReasonInvalidText)
			assertFieldError(c, ch.check("c1 \u009b"), ch.field, domain.ReasonInvalidText)
		})
	}
}

// isSingleLine reports text without controls and line or paragraph
// separators, written independently of the domain's own predicates.
func isSingleLine(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// hasContent reports text with a character that is neither white space, a
// format character, a variation selector nor another default-ignorable code
// point.
func hasContent(s string) bool {
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) && !unicode.Is(unicode.Variation_Selector, r) &&
			!unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
			return true
		}
	}
	return false
}

// TestNormalizeTitleRefusesInvisibleText draws titles from invisible
// characters only, which the generic string generator rarely produces, and
// checks that none is accepted.
func TestNormalizeTitleRefusesInvisibleText(t *testing.T) {
	t.Parallel()
	invisible := rapid.SampledFrom([]rune{
		' ', '\t', '\u00a0', '\u2003', '\u3000', '\u200b', '\u200c', '\u200d',
		'\u2060', '\ufeff', '\u00ad', '\u061c', '\u2028', '\u2029',
		'\u3164', '\u115f', '\u1160', '\uffa0', '\ufe00', '\ufe0f', '\U000e01ef', '\u034f', '\u17b4', '\u17b5',
	})
	rapid.Check(t, func(t *rapid.T) {
		in := string(rapid.SliceOfN(invisible, 1, 50).Draw(t, "runes"))
		if got, err := domain.NormalizeTitle(in); err == nil {
			t.Fatalf("NormalizeTitle(%q) = %q, want an error", in, got)
		}
	})
}

// TestNormalizeTitleRefusesSeparators puts a line or paragraph separator
// between two visible parts.
func TestNormalizeTitleRefusesSeparators(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		head := rapid.StringMatching(`[a-zж]{1,20}`).Draw(t, "head")
		tail := rapid.StringMatching(`[a-zж]{1,20}`).Draw(t, "tail")
		sep := rapid.SampledFrom([]string{"\u2028", "\u2029"}).Draw(t, "separator")
		_, err := domain.NormalizeTitle(head + sep + tail)
		var fe *domain.FieldError
		if !errors.As(err, &fe) || fe.Reason != domain.ReasonInvalidText {
			t.Fatalf("NormalizeTitle(%q) = %v, want an invalid_text field error", head+sep+tail, err)
		}
	})
}

func TestNormalizeTitleProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		in := rapid.String().Draw(t, "title")
		got, err := domain.NormalizeTitle(in)
		if err != nil {
			var fe *domain.FieldError
			if !errors.As(err, &fe) || fe.Field != "title" {
				t.Fatalf("NormalizeTitle(%q) returned %v without a title FieldError", in, err)
			}
			return
		}
		n := utf8.RuneCountInString(got)
		if n < 1 || n > domain.MaxTitleLength {
			t.Fatalf("NormalizeTitle(%q) = %q with %d code points", in, got, n)
		}
		if strings.TrimFunc(got, unicode.IsSpace) != got {
			t.Fatalf("NormalizeTitle(%q) = %q is not trimmed", in, got)
		}
		if !strings.Contains(in, got) {
			t.Fatalf("NormalizeTitle(%q) = %q rewrote the text", in, got)
		}
		if !isSingleLine(got) {
			t.Fatalf("NormalizeTitle(%q) = %q is not one line of text", in, got)
		}
		if !hasContent(got) {
			t.Fatalf("NormalizeTitle(%q) = %q has only invisible characters", in, got)
		}
		again, err := domain.NormalizeTitle(got)
		if err != nil || again != got {
			t.Fatalf("NormalizeTitle is not idempotent on %q: %q, %v", got, again, err)
		}
	})
}

func FuzzNormalizeTitle(f *testing.F) {
	for _, s := range []string{"", " a ", "ж", "a\nb", "\xff", strings.Repeat("x", 201)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, err := domain.NormalizeTitle(in)
		if err != nil {
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("NormalizeTitle(%q) failed without ErrValidation: %v", in, err)
			}
			return
		}
		if !utf8.ValidString(got) || !isSingleLine(got) || !hasContent(got) {
			t.Fatalf("NormalizeTitle(%q) = %q contains invalid text", in, got)
		}
		if n := utf8.RuneCountInString(got); n < 1 || n > domain.MaxTitleLength {
			t.Fatalf("NormalizeTitle(%q) = %q has %d code points", in, got, n)
		}
	})
}

func TestValidProgramName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"one letter", "x", true},
		{"a name with a space and punctuation", "taskline-cli 0.3 (dev)", true},
		{"the longest name", strings.Repeat("ж", domain.MaxProgramName), true},
		{"a mark and a symbol", "café✓", true},
		{"empty", "", false},
		{"one space", " ", false},
		{"only spaces", strings.Repeat(" ", domain.MaxProgramName), false},
		{"a letter after spaces", "   x", true},
		{"a letter before spaces", "x   ", true},
		{"one code point too many", strings.Repeat("ж", domain.MaxProgramName+1), false},
		{"NUL", "cli\x00", false},
		{"a C0 control", "cli\tx", false},
		{"a line break", "cli\nx", false},
		{"DEL", "cli\x7f", false},
		{"a C1 control", "cli\u0085", false},
		{"a bidi override", "cli\u202egpj.exe", false},
		{"a bidi isolate", "\u2066cli", false},
		{"a zero-width space", "c\u200bli", false},
		{"a no-break space", "cli\u00a0x", false},
		{"a byte order mark", "\ufeffcli", false},
		{"invalid UTF-8", "cli\xff", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qt.Assert(t, domain.ValidProgramName(tc.in), qt.Equals, tc.want, qt.Commentf("%q", tc.in))
		})
	}
}
