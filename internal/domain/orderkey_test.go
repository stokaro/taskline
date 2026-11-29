package domain_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

// TestOrderKeyFixedCases pins the keys of the manual order of tasks: one
// unit in the fourth place at an open end, with the carry, the extension
// when the stepped places run out, and a midpoint between two tasks.
func TestOrderKeyFixedCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		lo, hi domain.SortKey
		want   domain.SortKey
	}{
		{"empty list", "", "", "V"},
		{"after the first task", "V", "", "V001"},
		{"after a stepped key", "V001", "", "V002"},
		{"carry", "V00z", "", "V01"},
		{"carry into the first place", "Vzzz", "", "W"},
		{"after a long key steps its last place", "abcdefgz", "", "abcdefh"},
		{"the four places run out", "zzzz", "", "zzzzV"},
		{"after an extended key", "zzzzV", "", "zzzzW"},
		{"before the first task", "", "V", "Uzzz"},
		{"before a stepped key", "", "V001", "V"},
		{"borrow", "", "1", "0zzz"},
		{"between two tasks", "a", "b", "aV"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			got, err := domain.OrderKey(tc.lo, tc.hi)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

// TestOrderKeyBelowAKeyWithNothingBelowInItsPlaces checks the other way
// the step runs out: below 0001 the four places hold nothing, so the key
// extends to a midpoint below it.
func TestOrderKeyBelowAKeyWithNothingBelowInItsPlaces(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, hi := range []domain.SortKey{"0001", "00001", "1"} {
		got, err := domain.OrderKey("", hi)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", hi))
		_, err = domain.ParseSortKey(string(got))
		c.Assert(err, qt.IsNil, qt.Commentf("%q", got))
		c.Assert(got < hi, qt.IsTrue, qt.Commentf("%q before %q", got, hi))
	}
}

func TestOrderKeyRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, bad := range []domain.SortKey{"V0", "a-b", domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength+1))} {
		_, err := domain.OrderKey(bad, "")
		c.Assert(err, qt.IsNotNil, qt.Commentf("after %q", bad))
		_, err = domain.OrderKey("", bad)
		c.Assert(err, qt.IsNotNil, qt.Commentf("before %q", bad))
	}
	_, err := domain.OrderKey("b", "a")
	c.Assert(err, qt.IsNotNil, qt.Commentf("an inverted pair"))
	_, err = domain.OrderKey("a", "a")
	c.Assert(err, qt.IsNotNil, qt.Commentf("an empty gap"))

	// The step past a key of 128 z would need a 129th character.
	full := domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength))
	got, err := domain.OrderKey(full, "")
	c.Assert(err, qt.ErrorIs, domain.ErrSortKeyExhausted)
	c.Assert(got, qt.Equals, domain.SortKey(""))
	// One character less extends to the limit, and the next step stays
	// there.
	almost := domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength-1))
	got, err = domain.OrderKey(almost, "")
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, almost+"V")
	got, err = domain.OrderKey(got, "")
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.Equals, almost+"W")
	// Nothing is below 0…01 at the limit.
	floor := domain.SortKey(strings.Repeat("0", domain.MaxSortKeyLength-1) + "1")
	_, err = domain.OrderKey("", floor)
	c.Assert(err, qt.ErrorIs, domain.ErrSortKeyExhausted)
}

// TestOrderKeyProperties checks OrderKey on drawn bounds: the key is valid
// and sorts strictly between them by bytes, and a step at an open end adds
// at most one character to the four places it steps.
func TestOrderKeyProperties(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawKey(t, "a"), drawKey(t, "b")
		if a == b {
			t.Skip("equal keys")
		}
		lo, hi := min(a, b), max(a, b)
		for _, bounds := range [][2]domain.SortKey{{lo, hi}, {lo, ""}, {"", hi}} {
			got, err := domain.OrderKey(bounds[0], bounds[1])
			if err != nil {
				t.Fatalf("OrderKey(%q, %q): %v", bounds[0], bounds[1], err)
			}
			if _, err := domain.ParseSortKey(string(got)); err != nil {
				t.Fatalf("OrderKey(%q, %q) = %q: %v", bounds[0], bounds[1], got, err)
			}
			if bytes.Compare([]byte(got), []byte(bounds[0])) <= 0 ||
				(bounds[1] != "" && bytes.Compare([]byte(got), []byte(bounds[1])) >= 0) {
				t.Fatalf("OrderKey(%q, %q) = %q is not between them by bytes", bounds[0], bounds[1], got)
			}
			if bounds[1] == "" && len(got) > max(len(bounds[0]), 4)+1 {
				t.Fatalf("the key after %q is %q", bounds[0], got)
			}
		}
	})
}

// TestOrderKeyAppendsNeverWrapOrCollide appends and prepends tasks one by
// one from a drawn key, most of whose places are at the top or the bottom
// of the digits, so the stepped places run out early. Every key is valid
// and strictly after, or before, the one before it: the order extends,
// never wraps around and never repeats a key, until the length limit
// reports ErrSortKeyExhausted.
func TestOrderKeyAppendsNeverWrapOrCollide(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		top := rapid.SampledFrom([]byte("zzzzy")).Draw
		bottom := rapid.SampledFrom([]byte("00001")).Draw
		n := rapid.IntRange(1, domain.MaxSortKeyLength).Draw(t, "length")
		up, down := make([]byte, n), make([]byte, n)
		for i := range n {
			up[i], down[i] = top(t, "top"), bottom(t, "bottom")
		}
		down[n-1] = '1'
		steps := rapid.IntRange(1, 400).Draw(t, "steps")
		walk(t, domain.SortKey(up), steps, func(k domain.SortKey) (domain.SortKey, error) { return domain.OrderKey(k, "") }, 1)
		walk(t, domain.SortKey(down), steps, func(k domain.SortKey) (domain.SortKey, error) { return domain.OrderKey("", k) }, -1)
	})
}

// walk takes up to steps keys from start with next and checks that each
// sorts after (dir 1) or before (dir -1) the previous one, by bytes, and
// that the only error is the length limit.
func walk(t *rapid.T, start domain.SortKey, steps int, next func(domain.SortKey) (domain.SortKey, error), dir int) {
	seen := map[domain.SortKey]bool{start: true}
	k := start
	for range steps {
		got, err := next(k)
		if err != nil {
			if !errors.Is(err, domain.ErrSortKeyExhausted) || len(k) < domain.MaxSortKeyLength-1 {
				t.Fatalf("the step from %q: %v", k, err)
			}
			return
		}
		if _, err := domain.ParseSortKey(string(got)); err != nil {
			t.Fatalf("the step from %q gave %q: %v", k, got, err)
		}
		if bytes.Compare([]byte(got), []byte(k)) != dir || seen[got] {
			t.Fatalf("the step from %q gave %q, which wraps or collides", k, got)
		}
		seen[got] = true
		k = got
	}
}

// TestOrderKeyKeepsFourPlacesForALongList appends 100000 tasks to an
// empty list: every key keeps four characters at most, so a list that
// grows at its end does not grow its keys.
func TestOrderKeyKeepsFourPlacesForALongList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var k domain.SortKey
	for i := range 100_000 {
		next, err := domain.OrderKey(k, "")
		c.Assert(err, qt.IsNil)
		if len(next) > 4 || next <= k {
			c.Fatalf("task %d after %q got %q", i, k, next)
		}
		k = next
	}
}

// TestSortKeysCompareByBytes pins what the macOS app relies on when it
// orders tasks by their keys, comparing the UTF-8 bytes: every digit is
// one ASCII byte, the digits ascend by byte value, so the byte order of
// two keys is their digit order, a key that is a prefix of another first.
func TestSortKeysCompareByBytes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(slices.IsSorted([]byte(keyDigits)), qt.IsTrue)
	for _, d := range []byte(keyDigits) {
		c.Assert(d < 0x80, qt.IsTrue)
	}
	rapid.Check(t, func(t *rapid.T) {
		a, b := drawKey(t, "a"), drawKey(t, "b")
		values := func(k domain.SortKey) []int {
			out := make([]int, len(k))
			for i := range len(k) {
				out[i] = strings.IndexByte(keyDigits, k[i])
			}
			return out
		}
		byBytes := bytes.Compare([]byte(a), []byte(b))
		if byDigits := slices.Compare(values(a), values(b)); byBytes != byDigits {
			t.Fatalf("%q and %q compare %d by bytes and %d by digits", a, b, byBytes, byDigits)
		}
		if byString := strings.Compare(string(a), string(b)); byString != byBytes {
			t.Fatalf("%q and %q compare %d as strings and %d by bytes", a, b, byString, byBytes)
		}
	})
}
