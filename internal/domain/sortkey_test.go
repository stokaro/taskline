package domain_test

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

const keyDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func TestParseSortKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, ok := range []string{"1", "V", "z", "a0z", "Zz", strings.Repeat("z", domain.MaxSortKeyLength)} {
		got, err := domain.ParseSortKey(ok)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", ok))
		c.Assert(string(got), qt.Equals, ok)
	}
	refused := map[string]string{
		"":         `the sort key has 0 characters; it needs 1 to 128`,
		"0":        `the sort key "0" ends in 0`,
		"a0":       `the sort key "a0" ends in 0`,
		"a-b":      `the sort key "a-b" has a character other than 0-9, A-Z and a-z`,
		"a b":      `the sort key "a b" has a character other than 0-9, A-Z and a-z`,
		"ž":        `the sort key "ž" has a character other than 0-9, A-Z and a-z`,
		"a\x00":    `the sort key "a\x00" has a character other than 0-9, A-Z and a-z`,
		"long key": `the sort key "long key" has a character other than 0-9, A-Z and a-z`,
		strings.Repeat("z", domain.MaxSortKeyLength+1): `the sort key has 129 characters; it needs 1 to 128`,
	}
	for in, msg := range refused {
		got, err := domain.ParseSortKey(in)
		c.Assert(err, qt.ErrorMatches, regexp.QuoteMeta(msg), qt.Commentf("%q", in))
		c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation, qt.Commentf("a stored key is corrupt, not invalid input"))
		c.Assert(got, qt.Equals, domain.SortKey(""))
	}
}

// TestKeyBetweenFixedCases pins the keys of the cases a client meets
// first, so a change of the algorithm shows in review: the first key of a
// list, the keys before and after it, and keys between neighbors that
// leave no digit between them.
func TestKeyBetweenFixedCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		lo, hi domain.SortKey
		want   domain.SortKey
	}{
		{"", "", "V"},
		{"V", "", "k"},
		{"", "V", "F"},
		{"a", "b", "aV"},
		{"a", "a1", "a0V"},
		{"", "1", "0V"},
		{"", "01", "00V"},
		{"y", "z", "yV"},
		{"z", "", "zV"},
		{"zz", "", "zzV"},
		{"Z", "a", "ZV"},
		{"1", "2", "1V"},
		{"1", "11", "10V"},
		{"az", "b", "azV"},
		{"a1", "b", "aV"},
		{"aV", "b", "ak"},
		{"a", "c", "b"},
		{"a", "bz", "b"},
	}
	for _, tc := range tests {
		t.Run(string(tc.lo)+"_"+string(tc.hi), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := domain.KeyBetween(tc.lo, tc.hi)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
			c.Assert(tc.lo < got, qt.IsTrue)
			c.Assert(tc.hi == "" || got < tc.hi, qt.IsTrue)
		})
	}
}

func TestKeyBetweenRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	full := domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength))
	_, err := domain.KeyBetween(full, "")
	c.Assert(err, qt.ErrorIs, domain.ErrSortKeyExhausted)
	c.Assert(err, qt.ErrorMatches, "the sort key would have 129 characters")
	_, err = domain.KeyBetween("a", "a")
	c.Assert(err, qt.ErrorIs, domain.ErrSortKeyExhausted)
	c.Assert(err, qt.ErrorMatches, "the sort keys are equal")

	_, err = domain.KeyBetween("b", "a")
	c.Assert(err, qt.ErrorMatches, `the sort key "b" sorts after "a"`)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrSortKeyExhausted)
	_, err = domain.KeyBetween("a0", "")
	c.Assert(err, qt.ErrorMatches, `the sort key "a0" ends in 0`)
	_, err = domain.KeyBetween("", "a-")
	c.Assert(err, qt.ErrorMatches, `the sort key "a-" has a character other than 0-9, A-Z and a-z`)

	// A key just short of the limit still has room after it.
	short := domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength-1))
	got, err := domain.KeyBetween(short, "")
	c.Assert(err, qt.IsNil)
	c.Assert(len(got), qt.Equals, domain.MaxSortKeyLength)
}

// drawKey draws a valid sort key, often a short one and often one with
// the extreme digits, where the algorithm has its edge cases.
func drawKey(t *rapid.T, label string) domain.SortKey {
	digit := rapid.OneOf(rapid.SampledFrom([]byte("0z1yVZa")), rapid.SampledFrom([]byte(keyDigits)))
	b := rapid.SliceOfN(digit, 1, 12).Draw(t, label)
	if b[len(b)-1] == '0' {
		b[len(b)-1] = '1'
	}
	return domain.SortKey(b)
}

// checkBetween checks every promise of KeyBetween for one pair of bounds.
func checkBetween(t interface {
	Fatalf(format string, args ...any)
}, lo, hi domain.SortKey,
) {
	got, err := domain.KeyBetween(lo, hi)
	if err != nil {
		if errors.Is(err, domain.ErrSortKeyExhausted) && max(len(lo), len(hi)) >= domain.MaxSortKeyLength {
			return
		}
		t.Fatalf("KeyBetween(%q, %q): %v", lo, hi, err)
	}
	if _, err := domain.ParseSortKey(string(got)); err != nil {
		t.Fatalf("KeyBetween(%q, %q) = %q: %v", lo, hi, got, err)
	}
	if got <= lo || (hi != "" && got >= hi) {
		t.Fatalf("KeyBetween(%q, %q) = %q is not between them", lo, hi, got)
	}
	if len(got) > max(len(lo), len(hi))+1 {
		t.Fatalf("KeyBetween(%q, %q) = %q grew by more than one character", lo, hi, got)
	}
}

func TestKeyBetweenProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawKey(t, "a"), drawKey(t, "b")
		if a == b {
			t.Skip("equal keys")
		}
		lo, hi := min(a, b), max(a, b)
		checkBetween(t, lo, hi)
		checkBetween(t, lo, "")
		checkBetween(t, "", hi)
	})
}

// TestRepeatedInsertsStayOrdered inserts at drawn positions of one list
// as clients do, and checks that the keys stay distinct and ordered; a
// respread gives every member a new key in the same order.
func TestRepeatedInsertsStayOrdered(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		var keys []domain.SortKey
		for range rapid.IntRange(1, 300).Draw(t, "inserts") {
			i := rapid.IntRange(0, len(keys)).Draw(t, "index")
			key, respread, err := domain.PlaceKey(keys, i)
			if err != nil {
				t.Fatalf("PlaceKey(%d of %d): %v", i, len(keys), err)
			}
			if respread != nil {
				if len(respread) != len(keys) {
					t.Fatalf("a respread of %d keys has %d", len(keys), len(respread))
				}
				keys = slices.Clone(respread)
			}
			keys = slices.Insert(keys, i, key)
			if !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != len(keys) {
				t.Fatalf("the keys %q are not distinct and ordered", keys)
			}
		}
	})
}

// TestPlaceKeyRespreadsAFullGap inserts between two keys that leave no
// room, so every member gets a new key from SpreadKeys.
func TestPlaceKeyRespreadsAFullGap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	lo := domain.SortKey(strings.Repeat("a", domain.MaxSortKeyLength))
	hi := domain.SortKey(strings.Repeat("a", domain.MaxSortKeyLength-1) + "b")
	keys := []domain.SortKey{"1", lo, hi}
	key, respread, err := domain.PlaceKey(keys, 2)
	c.Assert(err, qt.IsNil)
	spread := domain.SpreadKeys(4)
	c.Assert(key, qt.Equals, spread[2])
	c.Assert(respread, qt.DeepEquals, []domain.SortKey{spread[0], spread[1], spread[3]})

	key, respread, err = domain.PlaceKey(keys, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(respread, qt.IsNil, qt.Commentf("room before the first key"))
	c.Assert(key < "1", qt.IsTrue)

	key, respread, err = domain.PlaceKey(nil, 0)
	c.Assert(err, qt.IsNil)
	c.Assert(respread, qt.IsNil)
	c.Assert(key, qt.Equals, domain.SortKey("V"))
}

func TestPlaceKeyRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	keys := []domain.SortKey{"a", "b"}
	for _, i := range []int{-1, 3} {
		_, _, err := domain.PlaceKey(keys, i)
		c.Assert(err, qt.ErrorMatches, `the index -?\d is outside the list of 2`)
	}
	_, _, err := domain.PlaceKey([]domain.SortKey{"b", "a"}, 1)
	c.Assert(err, qt.ErrorMatches, `the sort key "b" sorts after "a"`, qt.Commentf("a broken list is not respread"))
	_, _, err = domain.PlaceKey([]domain.SortKey{"a0"}, 1)
	c.Assert(err, qt.ErrorMatches, `the sort key "a0" ends in 0`)
}

func TestSpreadKeys(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	c.Assert(domain.SpreadKeys(0), qt.IsNil)
	c.Assert(domain.SpreadKeys(-1), qt.IsNil)
	c.Assert(domain.SpreadKeys(1), qt.DeepEquals, []domain.SortKey{"V"})
	c.Assert(domain.SpreadKeys(3), qt.DeepEquals, []domain.SortKey{"F", "V", "k"})
	// 61 keys fall on multiples of 62, which end in 0; each moves up by
	// one, to the key that ends in 1.
	spread := domain.SpreadKeys(61)
	c.Assert(spread[0], qt.Equals, domain.SortKey("11"))
	c.Assert(spread[9], qt.Equals, domain.SortKey("A1"))
	c.Assert(spread[60], qt.Equals, domain.SortKey("z1"))
	for _, tc := range []struct{ n, width int }{{30, 1}, {31, 2}, {1921, 2}, {1922, 3}, {5000, 3}} {
		keys := domain.SpreadKeys(tc.n)
		c.Assert(keys, qt.HasLen, tc.n)
		c.Assert(slices.IsSorted(keys), qt.IsTrue, qt.Commentf("%d keys", tc.n))
		c.Assert(len(slices.Compact(slices.Clone(keys))), qt.Equals, tc.n)
		for _, k := range keys {
			c.Assert(len(k), qt.Equals, tc.width, qt.Commentf("%d keys: %q", tc.n, k))
			_, err := domain.ParseSortKey(string(k))
			c.Assert(err, qt.IsNil)
		}
	}
}

func TestSpreadKeysProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 4000).Draw(t, "n")
		keys := domain.SpreadKeys(n)
		if len(keys) != n || !slices.IsSorted(keys) || len(slices.Compact(slices.Clone(keys))) != n {
			t.Fatalf("SpreadKeys(%d) gave %d keys that are not distinct and ordered", n, len(keys))
		}
		for _, k := range keys {
			if _, err := domain.ParseSortKey(string(k)); err != nil {
				t.Fatalf("SpreadKeys(%d) gave %q: %v", n, k, err)
			}
		}
		// Every gap, the ends included, has room for another key.
		checkBetween(t, "", keys[0])
		checkBetween(t, keys[n-1], "")
		i := rapid.IntRange(0, n-1).Draw(t, "gap")
		if i > 0 {
			checkBetween(t, keys[i-1], keys[i])
		}
	})
}

// FuzzKeyBetween checks KeyBetween on any pair of strings: an invalid
// bound or an inverted pair is refused, and a result is a valid key
// strictly between the bounds that grows by one character at most.
func FuzzKeyBetween(f *testing.F) {
	for _, p := range [][2]string{{"", ""}, {"a", "b"}, {"a", "a1"}, {"", "01"}, {"z", ""}, {"b", "a"}, {"a0", ""}, {"a", "a"}} {
		f.Add(p[0], p[1])
	}
	f.Add(strings.Repeat("z", domain.MaxSortKeyLength), "")
	f.Fuzz(func(t *testing.T, lo, hi string) {
		valid := func(s string) bool {
			_, err := domain.ParseSortKey(s)
			return s == "" || err == nil
		}
		got, err := domain.KeyBetween(domain.SortKey(lo), domain.SortKey(hi))
		if !valid(lo) || !valid(hi) || (hi != "" && lo >= hi) {
			if err == nil {
				t.Fatalf("KeyBetween(%q, %q) = %q, want an error", lo, hi, got)
			}
			return
		}
		if err != nil {
			if errors.Is(err, domain.ErrSortKeyExhausted) && max(len(lo), len(hi)) >= domain.MaxSortKeyLength {
				return
			}
			t.Fatalf("KeyBetween(%q, %q): %v", lo, hi, err)
		}
		checkBetween(t, domain.SortKey(lo), domain.SortKey(hi))
	})
}
