package mcp

import (
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"
)

// maxInteger is the largest integer argument, 2^53-1: the range that
// every JSON implementation represents exactly (RFC 8259, section 6).
// The input schemas state it.
const maxInteger = 1<<53 - 1

// maxIntegerDigits is the number of decimal digits of maxInteger.
const maxIntegerDigits = 16

// errNotInteger is the cause of a refused integer argument; decode turns
// it into "the argument X has the wrong type".
var errNotInteger = errors.New("not an integer")

// wholeNumber is an integer argument. JSON Schema counts every number with a
// zero fractional part as an integer, so 2.0 and 1e1 are accepted as the
// input schemas promise; 1.5, 1e-400, a string or a number beyond
// maxInteger is not.
type wholeNumber int64

// UnmarshalJSONFrom implements [json.UnmarshalerFrom].
func (n *wholeNumber) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if tok.Kind() != '0' {
		return errNotInteger
	}
	v, ok := exactInteger(tok.String())
	if !ok {
		return errNotInteger
	}
	*n = wholeNumber(v)
	return nil
}

// exactInteger returns the value of the JSON number s, and whether it is
// an integer no larger than maxInteger in magnitude. It works on the
// decimal digits, so no rounding turns 4503599627370496.5 into an
// integer, and its cost is linear in the length of s whatever the
// exponent says.
func exactInteger(s string) (int64, bool) {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	mantissa, exp, _ := strings.Cut(strings.ToLower(s), "e")
	whole, frac, _ := strings.Cut(mantissa, ".")
	// The value is digits times ten to the power shift.
	digits := strings.TrimLeft(whole+frac, "0")
	significant := strings.TrimRight(digits, "0")
	shift := len(digits) - len(significant) - len(frac) + exponent(exp)
	if significant == "" {
		return 0, true
	}
	if shift < 0 || len(significant)+shift > maxIntegerDigits {
		return 0, false
	}
	v, err := strconv.ParseInt(significant+strings.Repeat("0", shift), 10, 64)
	if err != nil || v > maxInteger {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// exponent returns the exponent of a JSON number, clamped to a billion in
// magnitude. A number has fewer digits than that, so the clamp does not
// change whether it is an integer or too large. The JSON grammar leaves
// only decimal digits after the sign.
func exponent(s string) int {
	const limit = 1_000_000_000
	neg := strings.HasPrefix(s, "-")
	e := 0
	for _, d := range strings.TrimLeft(s, "+-") {
		e = min(e*10+int(d-'0'), limit)
	}
	if neg {
		return -e
	}
	return e
}
