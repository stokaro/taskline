package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestParseInstantTakesRFC3339Exactly: the instants RFC 3339 writes are
// taken, lowercase t and z included, and the forms Go's parser also takes
// are refused.
func TestParseInstantTakesRFC3339Exactly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"2026-12-04T14:30:00+01:00", "2026-12-04T13:30:00Z"},
		{"2026-12-04t14:30:00z", "2026-12-04T14:30:00Z"},
		{"2026-12-04T14:30:00Z", "2026-12-04T14:30:00Z"},
		{"2026-12-04T14:30:00-00:00", "2026-12-04T14:30:00Z"},
		{"2026-12-04T14:30:00.5+23:59", "2026-12-03T14:31:00.5Z"},
		{"2026-12-04T14:30:00.1234567891-23:59", "2026-12-05T14:29:00.123456Z"},
		{"2026-12-04T23:59:59.999999Z", "2026-12-04T23:59:59.999999Z"},
	} {
		t.Run(tc.in, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			got, err := domain.ParseInstant(tc.in)
			c.Assert(err, qt.IsNil)
			c.Assert(got.Location(), qt.Equals, time.UTC)
			c.Assert(got.Format(time.RFC3339Nano), qt.Equals, tc.want)
		})
	}
	for _, in := range []string{
		"",
		"2026-12-04",
		"2026-12-04T14:30:00",
		"2026-12-04T14:30Z",
		"2026-12-04T4:30:00Z",
		"2026-12-04T14:30:00,5Z",
		"2026-12-04T14:30:00.Z",
		"2026-12-04T14:30:00.5",
		"2026-12-04T14:30:00+24:00",
		"2026-12-04T14:30:00+01:60",
		"2026-12-04T14:30:00+0100",
		"2026-12-04T14:30:00+01",
		"2026-12-04T14:30:00+01:00:00",
		"2026-12-04T14:30:00+1:00",
		"2026-12-04 14:30:00Z",
		"2026-12-04T14:30:00ZZ",
		"2026-12-04T14:30:00 Z",
		"+2026-12-04T14:30:00Z",
		"2026-13-04T14:30:00Z",
		"2026-02-29T14:30:00Z",
		"2026-12-04T24:00:00Z",
		"2026-12-04T14:60:00Z",
		"2016-12-31T23:59:60Z",
		"1899-12-31T23:59:59Z",
		"1900-01-01T00:00:00+00:01",
	} {
		t.Run("refuses "+in, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			_, err := domain.ParseInstant(in)
			assertFieldError(c, err, "deadline.at", domain.ReasonInvalidValue)
		})
	}
}

// TestFormatInstantKeepsOffsetSeconds: an offset with seconds, which RFC
// 3339 cannot write, is written with them; every other instant is RFC
// 3339 in its zone, with a fraction only when there is one.
func TestFormatInstantKeepsOffsetSeconds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	// The offsets of Europe/Dublin in 1916: Dublin Mean Time, and the
	// summer time one hour ahead of it.
	mean1916, summer1916 := time.FixedZone("", -(25*60+21)), time.FixedZone("", 34*60+39)
	at := time.Date(1916, 5, 21, 2, 25, 21, 0, time.UTC)
	c.Assert(domain.FormatInstant(at), qt.Equals, "1916-05-21T02:25:21Z")
	c.Assert(domain.FormatInstant(at.In(summer1916)), qt.Equals, "1916-05-21T03:00:00+00:34:39")
	c.Assert(domain.FormatInstant(at.In(mean1916)), qt.Equals, "1916-05-21T02:00:00-00:25:21")
	c.Assert(domain.FormatInstant(at.Add(500*time.Millisecond).In(summer1916)), qt.Equals,
		"1916-05-21T03:00:00.5+00:34:39")
	c.Assert(domain.FormatInstant(at.In(time.FixedZone("", 3600))), qt.Equals, "1916-05-21T03:25:21+01:00")
	c.Assert(domain.FormatInstant(at.Add(1500*time.Microsecond).In(time.FixedZone("", -3600))), qt.Equals,
		"1916-05-21T01:25:21.0015-01:00")
}
