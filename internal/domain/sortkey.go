package domain

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/go-extras/errx"
)

// SortKey orders the members of one list, such as the groups under one
// parent (docs/data-model.md, sort_key). It is a fractional key: 1 to
// [MaxSortKeyLength] characters of 0-9, A-Z and a-z that never ends in 0.
// Keys compare by their bytes, in which every digit sorts before every
// uppercase letter and every uppercase letter before every lowercase one,
// so "Z" < "a" and "1" < "10" < "2". Every client must compare them so:
// Swift compares the UTF-8 bytes, not with String's <, which follows
// Unicode collation. A key exists between any two keys, so placing a
// member changes only its own key until that key would grow past the
// limit ([PlaceKey]).
type SortKey string

// MaxSortKeyLength is the most characters in a sort key.
const MaxSortKeyLength = 128

// sortDigits are the characters of a sort key in byte order; the index of
// a character is its value.
const sortDigits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// ErrSortKeyExhausted reports that no key between two keys fits in
// [MaxSortKeyLength] characters, or that the two keys are equal. The
// members of the list then get new keys ([SpreadKeys]).
var ErrSortKeyExhausted = errx.NewSentinel("no sort key fits")

// ParseSortKey checks the rules of a stored sort key. Clients never send
// one, so a broken key is corrupt data and the error has no class.
func ParseSortKey(s string) (SortKey, error) {
	if s == "" || len(s) > MaxSortKeyLength {
		return "", errors.New("the sort key has " + strconv.Itoa(len(s)) + " characters; it needs 1 to " +
			strconv.Itoa(MaxSortKeyLength))
	}
	if strings.Trim(s, sortDigits) != "" {
		return "", errors.New("the sort key " + strconv.Quote(s) + " has a character other than 0-9, A-Z and a-z")
	}
	if s[len(s)-1] == '0' {
		return "", errors.New("the sort key " + strconv.Quote(s) + " ends in 0")
	}
	return SortKey(s), nil
}

// KeyBetween returns a key that sorts after lo and before hi. An empty lo
// has no lower bound and an empty hi no upper one, so KeyBetween("", "")
// is the key of the only member of a list. The new key is at most one
// character longer than the longer bound. It fails with
// [ErrSortKeyExhausted] when the key would be longer than
// [MaxSortKeyLength] or lo and hi are equal, and with an error without a
// class when a bound is not a valid key or lo sorts after hi.
func KeyBetween(lo, hi SortKey) (SortKey, error) {
	for _, k := range []SortKey{lo, hi} {
		if k == "" {
			continue
		}
		if _, err := ParseSortKey(string(k)); err != nil {
			return "", err
		}
	}
	if hi != "" && lo >= hi {
		if lo == hi {
			return "", errx.ClassifyNew("the sort keys are equal", ErrSortKeyExhausted)
		}
		return "", errors.New("the sort key " + strconv.Quote(string(lo)) + " sorts after " + strconv.Quote(string(hi)))
	}
	k := midpoint(string(lo), string(hi))
	if len(k) > MaxSortKeyLength {
		return "", errx.ClassifyNew("the sort key would have "+strconv.Itoa(len(k))+" characters", ErrSortKeyExhausted)
	}
	return SortKey(k), nil
}

// midpoint returns a key k with a < k < b in byte order, where an empty b
// has no upper bound. Neither a nor b ends in 0, and a < b when b is not
// empty. A key read past its end is padded with 0, which is why no key
// ends in 0: "1" and "10" would name the same position.
func midpoint(a, b string) string {
	if b != "" {
		// a < b, so a padded with 0 differs from b before b ends: n is
		// the length of their common prefix.
		n := len(b)
		for i := range len(b) {
			if digitAt(a, i) != b[i] {
				n = i
				break
			}
		}
		if n > 0 {
			return b[:n] + midpoint(rest(a, n), b[n:])
		}
	}
	lo, hi := 0, len(sortDigits)
	if a != "" {
		lo = strings.IndexByte(sortDigits, a[0])
	}
	if b != "" {
		hi = strings.IndexByte(sortDigits, b[0])
	}
	if hi-lo > 1 {
		// Above lo, so never 0.
		return sortDigits[(lo+hi)/2 : (lo+hi)/2+1]
	}
	if len(b) > 1 {
		// b's first digit alone sorts after a, whose first digit is lower,
		// and before b, which it starts.
		return b[:1]
	}
	return sortDigits[lo:lo+1] + midpoint(rest(a, 1), "")
}

func digitAt(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return '0'
}

func rest(s string, i int) string { return s[min(i, len(s)):] }

// SpreadKeys returns n keys in order, evenly spread and as short as the
// count allows: two characters for up to 1,921 keys. A list whose new
// member fits between no two keys takes them as the keys of all its
// members ([PlaceKey]).
func SpreadKeys(n int) []SortKey {
	if n < 1 {
		return nil
	}
	base := len(sortDigits)
	// The keys are numbers of width digits at least two apart, so one
	// that ends in 0 can move up by one and stay in order.
	width, space := 1, base
	for space < 2*(n+1) {
		width++
		space *= base
	}
	out := make([]SortKey, n)
	digits := make([]byte, width)
	for i := range n {
		v := (i + 1) * space / (n + 1)
		if v%base == 0 {
			v++
		}
		for j := width - 1; j >= 0; j-- {
			digits[j] = sortDigits[v%base]
			v /= base
		}
		out[i] = SortKey(digits)
	}
	return out
}

// PlaceKey returns the key of a new member at index i of a list whose
// members have keys, in order: it sorts after keys[i-1] and before
// keys[i]. When no such key fits ([ErrSortKeyExhausted]), the members get
// new keys: PlaceKey returns the new member's key and the keys of the
// others, in their order, from [SpreadKeys]. Otherwise respread is nil.
// An index outside 0 to len(keys) or a key that [KeyBetween] refuses is
// an error without a class.
func PlaceKey(keys []SortKey, i int) (key SortKey, respread []SortKey, err error) {
	if i < 0 || i > len(keys) {
		return "", nil, errors.New("the index " + strconv.Itoa(i) + " is outside the list of " + strconv.Itoa(len(keys)))
	}
	var lo, hi SortKey
	if i > 0 {
		lo = keys[i-1]
	}
	if i < len(keys) {
		hi = keys[i]
	}
	key, err = KeyBetween(lo, hi)
	if err == nil {
		return key, nil, nil
	}
	if !errors.Is(err, ErrSortKeyExhausted) {
		return "", nil, err
	}
	spread := SpreadKeys(len(keys) + 1)
	key = spread[i]
	return key, slices.Delete(spread, i, i+1), nil
}

// orderStep is the place in which [OrderKey] steps at an open end of a
// list: one unit in the fourth place, padded with 0.
const orderStep = 4

// firstKey is the key of the only task of a list: [KeyBetween] of two
// open ends.
const firstKey SortKey = "V"

// OrderKey returns a key for the manual order of tasks, between lo and hi
// (docs/data-model.md §5). Between two keys it is [KeyBetween]. At an
// open end it steps by one unit in the fourth place: the key after lo is
// lo, padded with 0 to four characters, plus one in its last place, with
// the carry and without trailing 0s, and the key before hi is hi minus one
// unit the same way. A list that grows at one end therefore keeps keys of
// four characters for millions of tasks, where a midpoint at the end would
// add a character about every six tasks. When the step runs out, because
// lo is all z or hi has nothing below it in its places, the key extends
// instead: lo followed by V, or a midpoint below hi. It never wraps
// around, so the key always sorts strictly between lo and hi by bytes, or
// [ErrSortKeyExhausted] reports that it would pass [MaxSortKeyLength].
// An empty list gets V.
func OrderKey(lo, hi SortKey) (SortKey, error) {
	if lo != "" && hi != "" {
		return KeyBetween(lo, hi)
	}
	if lo == "" && hi == "" {
		return firstKey, nil
	}
	if hi != "" {
		if _, err := ParseSortKey(string(hi)); err != nil {
			return "", err
		}
		if k, ok := stepDown(string(hi)); ok {
			return SortKey(k), nil
		}
		return KeyBetween("", hi)
	}
	if _, err := ParseSortKey(string(lo)); err != nil {
		return "", err
	}
	k := stepUp(string(lo))
	if len(k) > MaxSortKeyLength {
		return "", errx.ClassifyNew("the sort key would have "+strconv.Itoa(len(k))+" characters", ErrSortKeyExhausted)
	}
	return SortKey(k), nil
}

// padded returns k with 0s appended up to [orderStep] characters.
func padded(k string) []byte {
	return append([]byte(k), strings.Repeat("0", max(orderStep-len(k), 0))...)
}

// stepUp returns k plus one unit in the last of its places, padded to
// [orderStep], without trailing 0s; when every place is z, k followed by
// V.
func stepUp(k string) string {
	d := padded(k)
	for i := len(d) - 1; i >= 0; i-- {
		j := strings.IndexByte(sortDigits, d[i])
		if j+1 < len(sortDigits) {
			d[i] = sortDigits[j+1]
			return strings.TrimRight(string(d), "0")
		}
		d[i] = '0'
	}
	return k + string(firstKey)
}

// stepDown returns k minus one unit in the last of its places, padded to
// [orderStep], without trailing 0s, and false when nothing above the
// empty key is left in those places.
func stepDown(k string) (string, bool) {
	d := padded(k)
	for i := len(d) - 1; i >= 0; i-- {
		j := strings.IndexByte(sortDigits, d[i])
		if j > 0 {
			d[i] = sortDigits[j-1]
			s := strings.TrimRight(string(d), "0")
			return s, s != ""
		}
		d[i] = sortDigits[len(sortDigits)-1]
	}
	return "", false
}
