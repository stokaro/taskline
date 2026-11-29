package domain_test

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/iotest"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

func TestParseClientNameAccepts(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"a", "0", "9", "z", "claude-personal", "claude-acme", "codex-personal", "a-b-c", "a--b", "x1", "1x",
		strings.Repeat("a", domain.MaxClientNameLength),
		"a" + strings.Repeat("-", domain.MaxClientNameLength-2) + "z",
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			n, err := domain.ParseClientName(in)
			c.Assert(err, qt.IsNil)
			c.Assert(n.String(), qt.Equals, in)
			c.Assert(n.IsZero(), qt.IsFalse)
		})
	}
}

func TestParseClientNameRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, reason string
	}{
		{"empty", "", domain.ReasonRequired},
		{"too long", strings.Repeat("a", domain.MaxClientNameLength+1), domain.ReasonTooLong},
		{"uppercase", "Claude", domain.ReasonInvalidValue},
		{"leading hyphen", "-claude", domain.ReasonInvalidValue},
		{"trailing hyphen", "claude-", domain.ReasonInvalidValue},
		{"hyphen alone", "-", domain.ReasonInvalidValue},
		{"underscore", "claude_personal", domain.ReasonInvalidValue},
		{"dot", "claude.personal", domain.ReasonInvalidValue},
		{"path separator", "../claude", domain.ReasonInvalidValue},
		{"slash", "a/b", domain.ReasonInvalidValue},
		{"space", "claude personal", domain.ReasonInvalidValue},
		{"non-ASCII letter", "claudé", domain.ReasonInvalidValue},
		{"fullwidth letter", "ｃlaude", domain.ReasonInvalidValue},
		{"NUL", "a\x00b", domain.ReasonInvalidValue},
		{"newline", "a\nb", domain.ReasonInvalidValue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			n, err := domain.ParseClientName(tc.in)
			assertFieldError(c, err, "name", tc.reason)
			c.Assert(n.IsZero(), qt.IsTrue)
		})
	}
}

// TestParseClientNameProperties checks the rule against its definition on
// strings drawn mostly from the name alphabet, where the edge cases are.
func TestParseClientNameProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		in := rapid.OneOf(rapid.StringMatching(`[a-z0-9-]{0,70}`), rapid.String()).Draw(t, "name")
		n, err := domain.ParseClientName(in)
		want := len(in) >= 1 && len(in) <= domain.MaxClientNameLength &&
			strings.Trim(in, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" &&
			in[0] != '-' && in[len(in)-1] != '-'
		if want != (err == nil) {
			t.Fatalf("ParseClientName(%q) = %v, want accepted %v", in, err, want)
		}
		if err == nil && n.String() != in {
			t.Fatalf("ParseClientName(%q) returned %q", in, n)
		}
		if err != nil && !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("ParseClientName(%q) failed without ErrValidation: %v", in, err)
		}
	})
}

func FuzzParseClientName(f *testing.F) {
	for _, s := range []string{"", "a", "-a", "a-", "claude-personal", "A", "a_b", strings.Repeat("z", 65)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		n, err := domain.ParseClientName(in)
		if err != nil {
			if !n.IsZero() || !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("ParseClientName(%q) = %q, %v", in, n, err)
			}
			return
		}
		if n.String() != in || len(in) > domain.MaxClientNameLength {
			t.Fatalf("ParseClientName(%q) accepted %q", in, n)
		}
		for _, r := range in {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				t.Fatalf("ParseClientName(%q) accepted the character %q", in, r)
			}
		}
	})
}

func TestScopes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	c.Assert(domain.DefaultScopes.String(), qt.Equals, "read write")
	c.Assert(domain.DefaultScopes.Names(), qt.DeepEquals, []string{"read", "write"})
	c.Assert(domain.ScopeRead.String(), qt.Equals, "read")
	c.Assert(domain.Scopes(0).Names(), qt.IsNil)
	c.Assert(domain.DefaultScopes.Has(domain.ScopeWrite), qt.IsTrue)
	c.Assert(domain.DefaultScopes.Has(domain.DefaultScopes), qt.IsTrue)
	c.Assert(domain.ScopeRead.Has(domain.ScopeWrite), qt.IsFalse)
	c.Assert(domain.ScopeRead.Has(domain.DefaultScopes), qt.IsFalse)
	c.Assert(domain.ScopeWrite.Has(domain.ScopeRead), qt.IsFalse)

	c.Assert(domain.ScopeAdmin.String(), qt.Equals, "admin")
	c.Assert(domain.AllScopes.Names(), qt.DeepEquals, []string{"read", "write", "admin"})
	c.Assert(domain.ScopeAdmin.Has(domain.ScopeRead), qt.IsFalse)

	c.Assert(domain.ScopeRead.Valid(), qt.IsTrue)
	c.Assert(domain.DefaultScopes.Valid(), qt.IsTrue)
	c.Assert(domain.ScopeAdmin.Valid(), qt.IsTrue)
	c.Assert(domain.ScopeWrite.Valid(), qt.IsFalse)
	c.Assert(domain.Scopes(0).Valid(), qt.IsFalse)
	c.Assert((domain.ScopeRead | domain.ScopeAdmin).Valid(), qt.IsFalse)
	c.Assert(domain.AllScopes.Valid(), qt.IsFalse)
	c.Assert((domain.DefaultScopes | 8).Valid(), qt.IsFalse)
}

func TestParseScopes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   []string
		want domain.Scopes
		ok   bool
	}{
		{"read", []string{"read"}, domain.ScopeRead, true},
		{"read write", []string{"read", "write"}, domain.DefaultScopes, true},
		{"any order", []string{"write", "read"}, domain.DefaultScopes, true},
		{"write without read", []string{"write"}, 0, false},
		{"none", nil, 0, false},
		{"repeated", []string{"read", "read"}, 0, false},
		{"admin", []string{"admin"}, domain.ScopeAdmin, true},
		{"admin with read", []string{"read", "admin"}, 0, false},
		{"admin with write", []string{"admin", "write"}, 0, false},
		{"every scope", []string{"read", "write", "admin"}, 0, false},
		{"uppercase", []string{"READ"}, 0, false},
		{"empty name", []string{""}, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.ParseScopes(tc.in)
			if !tc.ok {
				assertFieldError(c, err, "scopes", domain.ReasonInvalidValue)
				c.Assert(got, qt.Equals, domain.Scopes(0))
				return
			}
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

// TestScopesProperties checks that every set a client may hold survives
// both encodings, and that the checks agree with set inclusion.
func TestScopesProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfDistinct(rapid.SampledFrom([]string{"read", "write", "admin"}), rapid.ID[string]).Draw(t, "names")
		s, err := domain.ParseScopes(names)
		joined := " " + strings.Join(names, " ") + " "
		admin := strings.Contains(joined, " admin ")
		valid := admin && len(names) == 1 || !admin && strings.Contains(joined, " read ")
		if valid != (err == nil) {
			t.Fatalf("ParseScopes(%q) = %v, %v", names, s, err)
		}
		if err != nil {
			return
		}
		again, err := domain.ParseScopeString(s.String())
		if err != nil || again != s {
			t.Fatalf("ParseScopeString(%q) = %v, %v; want %v", s.String(), again, err, s)
		}
		if len(s.Names()) != len(names) {
			t.Fatalf("%v has names %q, parsed from %q", s, s.Names(), names)
		}
		want := domain.Scopes(rapid.Uint8Range(0, 7).Draw(t, "want"))
		if s.Has(want) != (s&want == want) {
			t.Fatalf("%v.Has(%v) = %v", s, want, s.Has(want))
		}
		if !s.Valid() || s.Has(domain.ScopeRead) == s.Has(domain.ScopeAdmin) {
			t.Fatalf("%v is not a set a client may hold", s)
		}
	})
}

func TestParseScopeStringRefusesNonCanonical(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		"", "write read", "read  write", " read", "read write ", "write", "read,write", "read admin", "admin read", "admin ",
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			_, err := domain.ParseScopeString(in)
			c.Assert(err, qt.ErrorIs, domain.ErrInvalidScopes)
		})
	}
}

func newToken(c *qt.C, seed byte) domain.ClientToken {
	c.Helper()
	tok, err := domain.NewClientToken(bytes.NewReader(bytes.Repeat([]byte{seed}, 32)))
	c.Assert(err, qt.IsNil)
	return tok
}

func TestClientToken(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	tok := newToken(c, 0xab)
	s := tok.Reveal()
	c.Assert(s, qt.Equals, "tlmcp_q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s")
	c.Assert(len(s), qt.Equals, domain.ClientTokenLength)
	c.Assert(tok.IsZero(), qt.IsFalse)
	c.Assert(domain.ClientToken{}.IsZero(), qt.IsTrue)

	parsed, err := domain.ParseClientToken(s)
	c.Assert(err, qt.IsNil)
	c.Assert(parsed, qt.Equals, tok)

	// No formatting verb reveals the token.
	for _, verb := range []string{"%v", "%s", "%+v", "%#v", "%q"} {
		out := fmt.Sprintf(verb, tok)
		c.Assert(strings.Contains(out, s[len(domain.ClientTokenPrefix):]), qt.IsFalse, qt.Commentf("%s: %s", verb, out))
	}
	c.Assert(fmt.Sprint(struct{ T domain.ClientToken }{tok}), qt.Not(qt.Contains), s)
}

func TestNewClientTokenNeedsRandomness(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := domain.NewClientToken(bytes.NewReader(make([]byte, 31)))
	c.Assert(err, qt.IsNotNil)
	_, err = domain.NewClientToken(iotest.ErrReader(errors.New("no entropy")))
	c.Assert(err, qt.ErrorMatches, ".*no entropy")

	a, b := newToken(c, 1), newToken(c, 2)
	c.Assert(a, qt.Not(qt.Equals), b)
}

func TestParseClientTokenRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	good := newToken(c, 7).Reveal()
	body := good[len(domain.ClientTokenPrefix):]
	for name, in := range map[string]string{
		"empty":           "",
		"no prefix":       body,
		"other prefix":    "tlmcx_" + body,
		"short":           good[:len(good)-1],
		"long":            good + "A",
		"padding":         good[:len(good)-1] + "=",
		"standard base64": good[:len(good)-1] + "+",
		"space":           good[:len(good)-1] + " ",
		"trailing bits":   good[:len(good)-1] + "t",
		"newline":         good + "\n",
		"line breaks":     domain.ClientTokenPrefix + strings.Repeat("A", 39) + "\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			tok, err := domain.ParseClientToken(in)
			c.Assert(err, qt.ErrorIs, domain.ErrInvalidClientToken)
			c.Assert(tok.IsZero(), qt.IsTrue)
			if len(in) > len(domain.ClientTokenPrefix)+4 {
				c.Assert(err.Error(), qt.Not(qt.Contains), in[len(domain.ClientTokenPrefix):])
			}
		})
	}
}

func FuzzParseClientToken(f *testing.F) {
	f.Add("tlmcp_q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s")
	f.Add("tlmcp_")
	f.Add("a")
	f.Add("")
	f.Add(domain.ClientTokenPrefix + strings.Repeat("A", 39) + "\r\n\r\n")
	_, refused := domain.ParseClientToken("")
	f.Fuzz(func(t *testing.T, in string) {
		tok, err := domain.ParseClientToken(in)
		if err != nil {
			if !tok.IsZero() || !errors.Is(err, domain.ErrInvalidClientToken) {
				t.Fatalf("ParseClientToken(%q) = %v, %v", in, tok, err)
			}
			// The message is the same for every input, so it cannot
			// reveal any part of one.
			if err.Error() != refused.Error() {
				t.Fatalf("ParseClientToken(%q) = %q, which depends on the input", in, err)
			}
			return
		}
		if tok.Reveal() != in || len(in) != domain.ClientTokenLength {
			t.Fatalf("ParseClientToken(%q) accepted a token of length %d", in, len(in))
		}
		if !tok.Hash().Matches(tok) {
			t.Fatalf("the hash of %q does not match it", in)
		}
		if got := domain.RedactClientTokens(in); strings.Contains(got, in[len(domain.ClientTokenPrefix):]) {
			t.Fatalf("RedactClientTokens(%q) = %q", in, got)
		}
	})
}

func TestClientTokenHash(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	tok, other := newToken(c, 1), newToken(c, 2)
	h := tok.Hash()
	c.Assert(h.Matches(tok), qt.IsTrue)
	c.Assert(h.Matches(other), qt.IsFalse)
	c.Assert(h.Matches(domain.ClientToken{}), qt.IsFalse)
	c.Assert(domain.ClientTokenHash{}.Matches(tok), qt.IsFalse)
	c.Assert(h.Equal(tok.Hash()), qt.IsTrue)
	c.Assert(h.Equal(other.Hash()), qt.IsFalse)
	// Two zero hashes match nothing, not even each other.
	var none, alsoNone domain.ClientTokenHash
	c.Assert(none.Equal(alsoNone), qt.IsFalse)
	c.Assert(domain.ClientTokenHash{}.IsZero(), qt.IsTrue)
	c.Assert(h.IsZero(), qt.IsFalse)
	// The SHA-256 of the encoded token, so a stored hash can be checked
	// with any tool.
	c.Assert(h.String(), qt.Equals, "5ede75fbcd5de67f8a986c2ae0b3145950c657a29ceabe0992a98421dd4f396b")
	c.Assert(h.String(), qt.Not(qt.Contains), tok.Reveal())

	parsed, err := domain.ParseClientTokenHash(h.String())
	c.Assert(err, qt.IsNil)
	c.Assert(parsed, qt.Equals, h)
	for _, bad := range []string{"", strings.ToUpper(h.String()), h.String()[:63], h.String() + "0", "zz" + h.String()[2:]} {
		_, err := domain.ParseClientTokenHash(bad)
		c.Assert(err, qt.ErrorIs, domain.ErrInvalidClientToken, qt.Commentf("%q", bad))
	}
}

func TestRedactClientTokens(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	tok := newToken(c, 9).Reveal()
	const redacted = "tlmcp_[redacted]"
	tests := []struct {
		name, in, want string
	}{
		{"no token", "nothing to hide", "nothing to hide"},
		{"whole token", tok, "tlmcp_[redacted]"},
		{"in text", "token=" + tok + ", next", "token=tlmcp_[redacted], next"},
		{"quoted", `"` + tok + `"`, `"tlmcp_[redacted]"`},
		{"two tokens", tok + " " + tok, redacted + " " + redacted},
		{"partial", "tlmcp_abc", "tlmcp_[redacted]"},
		{"edges of the alphabet", "tlmcp_azAZ09-_ next", "tlmcp_[redacted] next"},
		{"prefix alone", "tlmcp_", "tlmcp_"},
		{"prefix then space", "tlmcp_ x", "tlmcp_ x"},
		{"adjacent", tok + tok, "tlmcp_[redacted]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			c.Assert(domain.RedactClientTokens(tc.in), qt.Equals, tc.want)
		})
	}
}

func FuzzRedactClientTokens(f *testing.F) {
	f.Add("tlmcp_q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s", "x")
	f.Add("", "")
	f.Add("q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s", "0")
	f.Fuzz(func(t *testing.T, before, after string) {
		tok := "tlmcp_q6urq6urq6urq6urq6urq6urq6urq6urq6urq6urq6s"
		body := tok[len(domain.ClientTokenPrefix):]
		got := domain.RedactClientTokens(before + tok + " " + after)
		// The text around the token may hold the body without the prefix;
		// that is not a token and stays.
		if strings.Count(got, body) > strings.Count(before, body)+strings.Count(after, body) {
			t.Fatalf("RedactClientTokens kept the token: %q", got)
		}
		if again := domain.RedactClientTokens(got); again != got {
			t.Fatalf("RedactClientTokens is not idempotent: %q, then %q", got, again)
		}
	})
}
