package domain_test

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// matrix is the zone matrix of docs/quality-and-testing.md and of the
// plan: no DST, northern and southern DST, a half-hour and a 45-minute
// offset, a zone that skips midnight and one at +14.
var matrix = []string{
	"UTC", "Europe/Prague", "America/New_York", "Asia/Kolkata", "Australia/Sydney", "America/Santiago", "Pacific/Chatham",
	"Pacific/Kiritimati",
}

func load(c *qt.C, name string) *time.Location {
	c.Helper()
	loc, err := zones.Load(name)
	c.Assert(err, qt.IsNil)
	return loc
}

func utc(c *qt.C, s string) time.Time {
	c.Helper()
	t, err := time.Parse(time.RFC3339Nano, s)
	c.Assert(err, qt.IsNil)
	return t.UTC()
}

func TestParseCivilDate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, s := range []string{"2026-12-04", "2028-02-29", "2000-02-29", "1900-01-01", "9999-12-31", "2026-01-31"} {
		d, err := domain.ParseCivilDate(s)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", s))
		c.Assert(d.String(), qt.Equals, s)
		c.Assert(d.Valid(), qt.IsTrue)
	}
	for _, s := range []string{
		"2026-02-29", "2100-02-29", "1899-12-31", "10000-01-01", "2026-1-04", "2026-13-01", "2026-12-32", "2026-00-10",
		"2026-12-00", "+026-12-04", "2026/12/04", "", "2026-12-0a", "2026-12-04T00:00", " 2026-12-04", "0000-01-01",
	} {
		_, err := domain.ParseCivilDate(s)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%q", s))
	}
	c.Assert(domain.CivilDate{Year: 900, Month: 3, Day: 7}.String(), qt.Equals, "0900-03-07")
	c.Assert(domain.CivilDate{}.IsZero(), qt.IsTrue)
}

func TestCheckZoneName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, s := range []string{
		"UTC", "Europe/Prague", "America/Port-au-Prince", "Etc/GMT+5", "Etc/GMT-14", "America/Argentina/Rio_Gallegos", "EST5EDT",
		"Etc/GMT+10", "Etc/GMT-9", "Europe/Zurich", "America/Mazatlan", strings.Repeat("A", domain.MaxZoneName),
	} {
		c.Assert(domain.CheckZoneName(s), qt.IsNil, qt.Commentf("%s", s))
	}
	for _, s := range []string{
		"", "Local", strings.Repeat("A", domain.MaxZoneName+1), "/Europe/Prague", "Europe/Prague/", "Europe//Prague", "../etc",
		"Europe/Prague ", "Europe/Pr ague", "5Europe", "Europe/_Prague", "Europe\\Prague", "Europe/Прага", "Europe/Prague\x00",
	} {
		c.Assert(domain.CheckZoneName(s), qt.IsNotNil, qt.Commentf("%q", s))
	}
}

// TestCheckZoneNameRefusesWhatIsNotAZone: a tz directory holds files that
// are not zones. Each is refused by the syntax check, so a request, a
// stored row and every platform see the same set.
func TestCheckZoneNameRefusesWhatIsNotAZone(t *testing.T) {
	t.Parallel()
	const variant = " not an IANA name; name the zone, such as Europe/Prague"
	tests := map[string]string{
		"Local":               "the name Local is not a time zone; name the zone, such as Europe/Prague",
		"localtime":           "the name localtime is not a time zone; name the zone, such as Europe/Prague",
		"posixrules":          "the name posixrules is not a time zone; name the zone, such as Europe/Prague",
		"Factory":             "the name Factory is not a time zone; name the zone, such as Europe/Prague",
		"posix/Europe/Prague": `the time zone "posix/Europe/Prague" is a variant under posix/,` + variant,
		"right/Europe/Prague": `the time zone "right/Europe/Prague" is a variant under right/,` + variant,
		"SystemV/EST5":        `the time zone "SystemV/EST5" is a variant under SystemV/,` + variant,
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			c.Assert(domain.CheckZoneName(name), qt.ErrorMatches, regexp.QuoteMeta(want))

			_, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: name}.Resolve(zones)
			var fe *domain.FieldError
			c.Assert(errors.As(err, &fe), qt.IsTrue)
			c.Assert([]string{fe.Field, fe.Reason, fe.Message}, qt.DeepEquals,
				[]string{"deadline.time_zone", domain.ReasonInvalidValue, want})

			at := time.Date(2026, time.December, 4, 23, 0, 0, 0, time.UTC)
			_, err = domain.RestoreDeadline(domain.DeadlineDate, domain.CivilDate{Year: 2026, Month: time.December, Day: 4},
				time.Time{}, name, at)
			c.Assert(err, qt.ErrorMatches, regexp.QuoteMeta(want))
		})
	}
	// The tree names alone, and names that only start like a tree, are
	// left to the database.
	c := qt.New(t)
	for _, name := range []string{"posix", "rightful/Zone", "SystemVI/Zone"} {
		c.Assert(domain.CheckZoneName(name), qt.IsNil, qt.Commentf("%s", name))
	}
}

// TestResolveLocalFixedCases pins the clock changes of the plan: a gap
// gives the first instant after it, an overlap both instants, earlier
// first.
func TestResolveLocalFixedCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		zone, wall string
		candidates []string
		next       string
	}{
		{"Europe/Prague", "2026-03-29T02:30:00Z", nil, "2026-03-29T01:00:00Z"},
		{"Europe/Prague", "2026-10-25T02:30:00Z", []string{"2026-10-25T00:30:00Z", "2026-10-25T01:30:00Z"}, ""},
		{"Europe/Prague", "2026-12-04T14:30:00Z", []string{"2026-12-04T13:30:00Z"}, ""},
		{"America/New_York", "2026-03-08T02:30:00Z", nil, "2026-03-08T07:00:00Z"},
		{"America/New_York", "2026-11-01T01:30:00Z", []string{"2026-11-01T05:30:00Z", "2026-11-01T06:30:00Z"}, ""},
		{"Australia/Sydney", "2026-04-05T02:30:00Z", []string{"2026-04-04T15:30:00Z", "2026-04-04T16:30:00Z"}, ""},
		{"Australia/Sydney", "2026-10-04T02:30:00Z", nil, "2026-10-03T16:00:00Z"},
		{"America/Santiago", "2026-09-06T00:00:00Z", nil, "2026-09-06T04:00:00Z"},
		{"Asia/Kolkata", "2026-12-04T14:30:00Z", []string{"2026-12-04T09:00:00Z"}, ""},
		{"Pacific/Chatham", "2026-04-05T02:50:00Z", []string{"2026-04-04T13:05:00Z", "2026-04-04T14:05:00Z"}, ""},
		{"UTC", "2026-03-29T02:30:00Z", []string{"2026-03-29T02:30:00Z"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.zone+"/"+tc.wall, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			loc := load(c, tc.zone)
			r, err := domain.ResolveLocal(utc(c, tc.wall), loc)
			c.Assert(err, qt.IsNil)
			var got []string
			for _, cand := range r.Candidates {
				c.Assert(cand.Location(), qt.Equals, loc, qt.Commentf("a candidate is shown in its zone"))
				got = append(got, cand.UTC().Format(time.RFC3339))
			}
			c.Assert(got, qt.DeepEquals, tc.candidates)
			if tc.next == "" {
				c.Assert(r.Next.IsZero(), qt.IsTrue)
				return
			}
			c.Assert(r.Next.UTC().Format(time.RFC3339), qt.Equals, tc.next)
			c.Assert(r.Next.Location(), qt.Equals, loc)
		})
	}
}

// TestDateDeadlines pins the overdue instant of date deadlines: the end of
// the local day, on 23- and 25-hour days, in a zone that skips midnight
// and at a half-hour offset.
func TestDateDeadlines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		zone, date, overdue string
	}{
		{"Europe/Prague", "2026-12-04", "2026-12-04T23:00:00Z"},
		{"Europe/Prague", "2026-03-28", "2026-03-28T23:00:00Z"},
		{"Europe/Prague", "2026-03-29", "2026-03-29T22:00:00Z"}, // 23 hours
		{"Europe/Prague", "2026-10-24", "2026-10-24T22:00:00Z"},
		{"Europe/Prague", "2026-10-25", "2026-10-25T23:00:00Z"}, // 25 hours
		{"America/Santiago", "2026-09-05", "2026-09-06T04:00:00Z"},
		{"Asia/Kolkata", "2026-12-04", "2026-12-04T18:30:00Z"},
		{"Pacific/Kiritimati", "2026-12-04", "2026-12-04T10:00:00Z"},
		{"UTC", "2028-02-29", "2028-03-01T00:00:00Z"},
		{"UTC", "9999-12-30", "9999-12-31T00:00:00Z"},
		{"Pacific/Kiritimati", "9999-12-31", "9999-12-31T10:00:00Z"},
		{"Europe/Prague", "1900-01-01", "1900-01-01T23:00:00Z"},
	}
	for _, tc := range tests {
		t.Run(tc.zone+"/"+tc.date, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			d, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: tc.date, TimeZone: tc.zone}.Resolve(zones)
			c.Assert(err, qt.IsNil)
			c.Assert(d.Kind(), qt.Equals, domain.DeadlineDate)
			c.Assert(d.Date().String(), qt.Equals, tc.date)
			c.Assert(d.Zone(), qt.Equals, tc.zone)
			c.Assert(d.At().IsZero(), qt.IsTrue)
			c.Assert(d.OverdueAt(), qt.Equals, utc(c, tc.overdue))
		})
	}
	c := qt.New(t)
	_, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "9999-12-31", TimeZone: "America/New_York"}.Resolve(zones)
	assertFieldError(c, err, "deadline.date", domain.ReasonInvalidValue)
}

func TestDatetimeDeadlines(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct{ at, want string }{
		{"2026-12-04T14:30:00+01:00", "2026-12-04T13:30:00Z"},
		{"2026-12-04T13:30:00Z", "2026-12-04T13:30:00Z"},
		{"2026-12-04T13:30:00.1234567Z", "2026-12-04T13:30:00.123456Z"},
		{"1900-01-01T00:00:00Z", "1900-01-01T00:00:00Z"},
		{"9999-12-31T23:59:59.999999Z", "9999-12-31T23:59:59.999999Z"},
		{"9999-12-31T23:59:59.9999999Z", "9999-12-31T23:59:59.999999Z"},
	} {
		d, err := domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: tc.at, TimeZone: "Europe/Prague"}.Resolve(zones)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.at))
		want, err := time.Parse(time.RFC3339Nano, tc.want)
		c.Assert(err, qt.IsNil)
		c.Assert(d.At(), qt.Equals, want.UTC(), qt.Commentf("UTC, whole microseconds"))
		c.Assert(d.OverdueAt(), qt.Equals, d.At())
		c.Assert(d.Date().IsZero(), qt.IsTrue)
	}
	d, err := domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-10-25T03:30", TimeZone: "Europe/Prague"}.Resolve(zones)
	c.Assert(err, qt.IsNil)
	c.Assert(d.At(), qt.Equals, utc(c, "2026-10-25T02:30:00Z"))
	d, err = domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-04T14:30:15", TimeZone: "Asia/Kolkata"}.Resolve(zones)
	c.Assert(err, qt.IsNil)
	c.Assert(d.At(), qt.Equals, utc(c, "2026-12-04T09:00:15Z"))
}

// TestLocalTimesThatAClockChangeSkipsOrRepeats are refused with the
// instants to choose from.
func TestLocalTimesThatAClockChangeSkipsOrRepeats(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, err := domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-10-25T02:30", TimeZone: "Europe/Prague"}.Resolve(zones)
	fe := localTimeError(c, err, domain.ReasonAmbiguousTime)
	c.Assert(formatted(fe.Candidates), qt.DeepEquals, []string{"2026-10-25T02:30:00+02:00", "2026-10-25T02:30:00+01:00"})
	c.Assert(fe.Message, qt.Contains, "happens more than once in Europe/Prague")

	_, err = domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-03-29T02:30", TimeZone: "Europe/Prague"}.Resolve(zones)
	fe = localTimeError(c, err, domain.ReasonNonexistentTime)
	c.Assert(formatted(fe.Candidates), qt.DeepEquals, []string{"2026-03-29T03:00:00+02:00"})
	c.Assert(fe.Message, qt.Contains, "the next valid time is 2026-03-29T03:00:00+02:00")

	// Europe/Dublin had offsets with seconds in 1916; the candidates keep
	// them, and so does the message.
	_, err = domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "1916-05-21T02:30", TimeZone: "Europe/Dublin"}.Resolve(zones)
	fe = localTimeError(c, err, domain.ReasonNonexistentTime)
	c.Assert(formatted(fe.Candidates), qt.DeepEquals, []string{"1916-05-21T03:00:00+00:34:39"})
	c.Assert(fe.Candidates[0].Equal(utc(c, "1916-05-21T02:25:21Z")), qt.IsTrue)
	c.Assert(fe.Message, qt.Contains, "the next valid time is 1916-05-21T03:00:00+00:34:39")
	_, err = domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "1916-10-01T02:30", TimeZone: "Europe/Dublin"}.Resolve(zones)
	fe = localTimeError(c, err, domain.ReasonAmbiguousTime)
	c.Assert(formatted(fe.Candidates), qt.DeepEquals, []string{"1916-10-01T02:30:00+00:34:39", "1916-10-01T02:30:00Z"})
}

// localTimeError checks that err refuses the local time with the reason
// and returns the field error.
func localTimeError(c *qt.C, err error, reason string) *domain.FieldError {
	c.Helper()
	assertFieldError(c, err, "deadline.local", reason)
	fe, _ := errors.AsType[*domain.FieldError](err)
	return fe
}

func formatted(ts []time.Time) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = domain.FormatInstant(t)
	}
	return out
}

// TestDeadlineInputRefuses reports each invalid member, joined.
func TestDeadlineInputRefuses(t *testing.T) {
	t.Parallel()
	const prague = "Europe/Prague"
	tests := []struct {
		name string
		in   domain.DeadlineInput
		want map[string]string
	}{
		{"no kind", domain.DeadlineInput{}, map[string]string{"deadline.kind": domain.ReasonRequired}},
		{"unknown kind", domain.DeadlineInput{Kind: "soon"}, map[string]string{"deadline.kind": domain.ReasonInvalidValue}},
		{
			"none with members",
			domain.DeadlineInput{Kind: domain.DeadlineNone, Date: "2026-12-04", At: "x", Local: "y", TimeZone: prague},
			map[string]string{
				"deadline.date": domain.ReasonInvalidValue, "deadline.at": domain.ReasonInvalidValue,
				"deadline.local": domain.ReasonInvalidValue, "deadline.time_zone": domain.ReasonInvalidValue,
			},
		},
		{
			"date without date or zone",
			domain.DeadlineInput{Kind: domain.DeadlineDate},
			map[string]string{"deadline.date": domain.ReasonRequired, "deadline.time_zone": domain.ReasonRequired},
		},
		{
			"date with a datetime's members",
			domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-02-29", At: "x", Local: "y", TimeZone: "Local"},
			map[string]string{
				"deadline.date": domain.ReasonInvalidValue, "deadline.at": domain.ReasonInvalidValue,
				"deadline.local": domain.ReasonInvalidValue, "deadline.time_zone": domain.ReasonInvalidValue,
			},
		},
		{
			"unknown zone",
			domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Nowhere/City"},
			map[string]string{"deadline.time_zone": domain.ReasonInvalidValue},
		},
		{
			"datetime without an instant",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, TimeZone: prague},
			map[string]string{"deadline.at": domain.ReasonRequired},
		},
		{
			"datetime with both",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00Z", Local: "2026-12-04T14:30", TimeZone: prague},
			map[string]string{"deadline.local": domain.ReasonInvalidValue},
		},
		{
			"datetime with a date and no zone",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00Z", Date: "2026-12-04"},
			map[string]string{"deadline.date": domain.ReasonInvalidValue, "deadline.time_zone": domain.ReasonRequired},
		},
		{
			"an instant without an offset",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T14:30:00", TimeZone: prague},
			map[string]string{"deadline.at": domain.ReasonInvalidValue},
		},
		{
			"a leap second",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2016-12-31T23:59:60Z", TimeZone: prague},
			map[string]string{"deadline.at": domain.ReasonInvalidValue},
		},
		{
			"an instant before 1900",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "1899-12-31T23:59:59Z", TimeZone: prague},
			map[string]string{"deadline.at": domain.ReasonInvalidValue},
		},
		{
			"a local second 60",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-31T23:59:60", TimeZone: prague},
			map[string]string{"deadline.local": domain.ReasonInvalidValue},
		},
		{
			"a local time with an offset",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-31T23:59+01:00", TimeZone: prague},
			map[string]string{"deadline.local": domain.ReasonInvalidValue},
		},
		{
			"a local time before 1900",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "1899-12-31T23:59", TimeZone: "UTC"},
			map[string]string{"deadline.local": domain.ReasonInvalidValue},
		},
		{
			"a local time past the last instant",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "9999-12-31T23:00", TimeZone: "America/New_York"},
			map[string]string{"deadline.local": domain.ReasonInvalidValue},
		},
		{
			"a local time in a bad zone",
			domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-31T25:00", TimeZone: "Nowhere/City"},
			map[string]string{"deadline.local": domain.ReasonInvalidValue, "deadline.time_zone": domain.ReasonInvalidValue},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			d, err := tc.in.Resolve(zones)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			c.Assert(d.IsZero(), qt.IsTrue)
			got := map[string]string{}
			for _, fe := range fieldErrors(err) {
				got[fe.Field] = fe.Reason
			}
			c.Assert(got, qt.DeepEquals, tc.want)
		})
	}
}

func fieldErrors(err error) []*domain.FieldError {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		var out []*domain.FieldError
		for _, e := range joined.Unwrap() {
			out = append(out, fieldErrors(e)...)
		}
		return out
	}
	if fe, ok := errors.AsType[*domain.FieldError](err); ok {
		return []*domain.FieldError{fe}
	}
	return nil
}

// TestDeadlineNone: kind none and the zero Deadline are one value.
func TestDeadlineNone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	d, err := domain.DeadlineInput{Kind: domain.DeadlineNone}.Resolve(nil)
	c.Assert(err, qt.IsNil)
	c.Assert(d, qt.Equals, domain.Deadline{})
	c.Assert(d.IsZero(), qt.IsTrue)
	c.Assert(d.Kind(), qt.Equals, domain.DeadlineNone)
	c.Assert(d.OverdueAt().IsZero(), qt.IsTrue)
	c.Assert(domain.DeadlineKinds(), qt.DeepEquals, []domain.DeadlineKind{"none", "date", "datetime"})

	_, err = domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "UTC"}.Resolve(nil)
	c.Assert(err, qt.ErrorMatches, "no time zone database is configured")
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
}

// TestRestoreDeadline accepts every deadline Resolve makes and refuses
// each shape no command writes. It checks only the syntax of the zone, so
// a zone the database dropped stays readable.
func TestRestoreDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, in := range []domain.DeadlineInput{
		{Kind: domain.DeadlineNone},
		{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"},
		{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00.5Z", TimeZone: "Asia/Kolkata"},
	} {
		d, err := in.Resolve(zones)
		c.Assert(err, qt.IsNil)
		back, err := domain.RestoreDeadline(d.Kind(), d.Date(), d.At(), d.Zone(), d.OverdueAt())
		c.Assert(err, qt.IsNil)
		c.Assert(back, qt.Equals, d)
	}
	date := domain.CivilDate{Year: 2026, Month: 12, Day: 4}
	at := utc(c, "2026-12-04T13:30:00Z")
	gone, err := domain.RestoreDeadline(domain.DeadlineDate, date, time.Time{}, "Mars/Olympus_Mons", at)
	c.Assert(err, qt.IsNil, qt.Commentf("only the syntax of the zone is checked"))
	c.Assert(gone.Zone(), qt.Equals, "Mars/Olympus_Mons")
	early := utc(c, "1899-12-31T23:59:59Z")

	for name, args := range map[string]struct {
		kind      domain.DeadlineKind
		date      domain.CivilDate
		at        time.Time
		zone      string
		overdueAt time.Time
	}{
		"none with a zone":            {domain.DeadlineNone, domain.CivilDate{}, time.Time{}, "UTC", time.Time{}},
		"none with a date":            {domain.DeadlineNone, date, time.Time{}, "", time.Time{}},
		"none with an instant":        {domain.DeadlineNone, domain.CivilDate{}, at, "", time.Time{}},
		"none with an overdue time":   {domain.DeadlineNone, domain.CivilDate{}, time.Time{}, "", at},
		"date without a date":         {domain.DeadlineDate, domain.CivilDate{}, time.Time{}, "UTC", at},
		"date with an instant":        {domain.DeadlineDate, date, at, "UTC", at},
		"date without overdue time":   {domain.DeadlineDate, date, time.Time{}, "UTC", time.Time{}},
		"date overdue too early":      {domain.DeadlineDate, date, time.Time{}, "UTC", utc(c, "2026-12-04T08:59:59.999999Z")},
		"date overdue too late":       {domain.DeadlineDate, date, time.Time{}, "UTC", utc(c, "2026-12-05T15:00:00.000001Z")},
		"date without a zone":         {domain.DeadlineDate, date, time.Time{}, "", at},
		"datetime with a date":        {domain.DeadlineDatetime, date, at, "UTC", at},
		"datetime without an instant": {domain.DeadlineDatetime, domain.CivilDate{}, time.Time{}, "UTC", time.Time{}},
		"datetime overdue elsewhere":  {domain.DeadlineDatetime, domain.CivilDate{}, at, "UTC", at.Add(time.Second)},
		"datetime with Local":         {domain.DeadlineDatetime, domain.CivilDate{}, at, "Local", at},
		"datetime before 1900":        {domain.DeadlineDatetime, domain.CivilDate{}, early, "UTC", early},
		"unknown kind":                {"soon", domain.CivilDate{}, time.Time{}, "", time.Time{}},
	} {
		_, err = domain.RestoreDeadline(args.kind, args.date, args.at, args.zone, args.overdueAt)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%s", name))
	}
	// Every zone ends a day within 15 hours of midnight UTC.
	for _, overdue := range []string{"2026-12-04T09:00:00Z", "2026-12-05T15:00:00Z"} {
		_, err = domain.RestoreDeadline(domain.DeadlineDate, date, time.Time{}, "UTC", utc(c, overdue))
		c.Assert(err, qt.IsNil, qt.Commentf("%s", overdue))
	}
}

// TestEditingTheZoneOfADeadline: a datetime keeps its instant in a new
// zone, while a date moves its overdue instant to the end of the day in
// the new zone.
func TestEditingTheZoneOfADeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	set := func(task domain.Task, in domain.DeadlineInput) domain.Task {
		c.Helper()
		next, fields, err := task.Update(domain.TaskPatch{Deadline: domain.Set(in)}, created.Add(time.Hour), fixed(c).other, zones)
		c.Assert(err, qt.IsNil)
		c.Assert(fields, qt.DeepEquals, []string{"deadline"})
		return next
	}
	task := set(edited(c), domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00Z", TimeZone: "Europe/Prague"})
	moved := set(task, domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00Z", TimeZone: "Asia/Kolkata"})
	c.Assert(moved.Deadline().At(), qt.Equals, task.Deadline().At())
	c.Assert(moved.Deadline().Zone(), qt.Equals, "Asia/Kolkata")

	task = set(task, domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"})
	moved = set(task, domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Asia/Kolkata"})
	c.Assert(task.Deadline().OverdueAt(), qt.Equals, utc(c, "2026-12-04T23:00:00Z"))
	c.Assert(moved.Deadline().OverdueAt(), qt.Equals, utc(c, "2026-12-04T18:30:00Z"))

	// The same deadline again changes nothing; clearing removes it.
	same, fields, err := moved.Update(domain.TaskPatch{Deadline: domain.Set(domain.DeadlineInput{
		Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Asia/Kolkata",
	})}, created.Add(2*time.Hour), fixed(c).other, zones)
	c.Assert(err, qt.IsNil)
	c.Assert(fields, qt.IsNil)
	c.Assert(same, qt.Equals, moved)
	for _, p := range []domain.Patch[domain.DeadlineInput]{
		domain.Clear[domain.DeadlineInput](), domain.Set(domain.DeadlineInput{Kind: domain.DeadlineNone}),
	} {
		none, cleared, clearErr := moved.Update(domain.TaskPatch{Deadline: p}, created.Add(2*time.Hour), fixed(c).other, zones)
		c.Assert(clearErr, qt.IsNil)
		c.Assert(cleared, qt.DeepEquals, []string{"deadline"})
		c.Assert(none.Deadline(), qt.Equals, domain.Deadline{})
	}
	// An invalid deadline is reported with the other fields, and nothing
	// changes.
	_, _, err = moved.Update(domain.TaskPatch{
		Title: domain.Clear[string](), Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, TimeZone: "Local"}),
	}, created.Add(2*time.Hour), fixed(c).other, zones)
	got := map[string]string{}
	for _, fe := range fieldErrors(err) {
		got[fe.Field] = fe.Reason
	}
	c.Assert(got, qt.DeepEquals, map[string]string{
		"title": domain.ReasonRequired, "deadline.date": domain.ReasonRequired, "deadline.time_zone": domain.ReasonInvalidValue,
	})
}

// TestCreateTaskKeepsTheDeadline: a new task takes the resolved deadline.
func TestCreateTaskKeepsTheDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	d, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"}.Resolve(zones)
	c.Assert(err, qt.IsNil)
	in := newTask(c)
	in.Deadline = d
	task, err := domain.CreateTask(in)
	c.Assert(err, qt.IsNil)
	c.Assert(task.Deadline(), qt.Equals, d)
	back, err := domain.RestoreTask(task.Record())
	c.Assert(err, qt.IsNil)
	c.Assert(back, qt.Equals, task)
	c.Assert(domain.Task{}.ChangedFields(task), qt.Contains, "deadline")
}
