package domain

import "time"

// ParseInstant parses an instant written as an RFC 3339 date-time (section
// 5.6): YYYY-MM-DDTHH:MM:SS, an optional fraction after a dot, and Z or an
// offset from -23:59 to +23:59, with T and Z in either case. It returns the
// instant in UTC, truncated to microseconds, from 1900-01-01 to 9999-12-31.
// A leap second is refused, since a [time.Time] cannot hold one.
//
// [time.Parse] differs from RFC 3339 both ways: it refuses a lowercase t
// or z and takes a one-digit hour, a comma before the fraction and an
// offset of 24 hours.
func ParseInstant(s string) (time.Time, error) {
	t, ok := parseRFC3339(s)
	if !ok {
		return time.Time{}, Invalid(fieldDeadlineAt, ReasonInvalidValue,
			"the instant must be RFC 3339 with an offset, such as 2026-12-04T14:30:00+01:00")
	}
	if t = Instant(t); !inRange(t) {
		return time.Time{}, Invalid(fieldDeadlineAt, ReasonInvalidValue, "the instant must be from 1900-01-01 to 9999-12-31 UTC")
	}
	return t, nil
}

// FormatInstant writes t in its zone as RFC 3339, with a fraction only
// when it is not zero. RFC 3339 has no seconds in an offset, and
// [time.Time.Format] drops them, which names another instant. Some zones
// had such offsets before about 1972 (Europe/Dublin was +00:34:39 in the
// summer of 1916), and FormatInstant writes them with their seconds, so a
// person reads the clock and the offset of the zone. [ParseInstant] does
// not take that form; to send such an instant, write it in UTC.
func FormatInstant(t time.Time) string {
	if _, offset := t.Zone(); offset%60 != 0 {
		return t.Format("2006-01-02T15:04:05.999999999Z07:00:00")
	}
	return t.Format(time.RFC3339Nano)
}

// parseRFC3339 parses s if it is an RFC 3339 date-time. It checks the
// shape and the offset, and [time.Parse] checks the ranges of the date and
// the clock.
func parseRFC3339(s string) (time.Time, bool) {
	const clock = len("2006-01-02T15:04:05")
	if len(s) <= clock || !dateTimeShape(s[:clock]) {
		return time.Time{}, false
	}
	rest := s[clock:]
	if rest[0] == '.' {
		n := 1
		for n < len(rest) && isDigit(rest[n]) {
			n++
		}
		if n == 1 {
			return time.Time{}, false
		}
		rest = rest[n:]
	}
	if rest != "Z" && rest != "z" && !numericOffset(rest) {
		return time.Time{}, false
	}
	b := []byte(s)
	b[len("2006-01-02")] = 'T'
	if last := len(b) - 1; b[last] == 'z' {
		b[last] = 'Z'
	}
	t, err := time.Parse(time.RFC3339Nano, string(b))
	return t, err == nil
}

// dateTimeShape reports whether s is digits and separators in the shape
// YYYY-MM-DDTHH:MM:SS, with T in either case.
func dateTimeShape(s string) bool {
	for i := range len(s) {
		var ok bool
		switch c := s[i]; i {
		case 4, 7:
			ok = c == '-'
		case 10:
			ok = c == 'T' || c == 't'
		case 13, 16:
			ok = c == ':'
		default:
			ok = isDigit(c)
		}
		if !ok {
			return false
		}
	}
	return true
}

// numericOffset reports whether s is an RFC 3339 offset +HH:MM or -HH:MM
// with an hour up to 23 and a minute up to 59.
func numericOffset(s string) bool {
	if len(s) != len("+07:00") || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return false
	}
	h, err := digits(s[1:3])
	if err != nil || h > 23 {
		return false
	}
	m, err := digits(s[4:6])
	return err == nil && m <= 59
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }
