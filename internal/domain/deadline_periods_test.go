package domain_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestDeadlinesAtTheTurnOfALeapYear: after a zone's last listed
// transition Go derives its offset periods from the zone's rule, and the
// last period of a leap year ends at December 31 00:00 UTC, before the
// instant it was asked about. The deadlines around the turn of 2028 and
// 2040 resolve to the end of their local day, in zones with northern and
// southern daylight saving time and a negative offset, on the pinned data
// (where the derived periods start in 2008) and on the host's.
func TestDeadlinesAtTheTurnOfALeapYear(t *testing.T) {
	t.Parallel()
	for _, src := range zoneSources {
		for _, name := range []string{"Europe/Prague", "America/New_York", "Australia/Sydney"} {
			for _, year := range []int{2028, 2040} {
				t.Run(fmt.Sprintf("%T/%s/%d", src, name, year), func(t *testing.T) {
					t.Parallel()
					c := qt.New(t)
					loc, err := src.Load(name)
					c.Assert(err, qt.IsNil)
					for _, day := range []time.Time{
						time.Date(year, time.December, 30, 0, 0, 0, 0, time.UTC),
						time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC),
						time.Date(year+1, time.January, 1, 0, 0, 0, 0, time.UTC),
					} {
						date := day.Format(time.DateOnly)
						d, resolveErr := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: date, TimeZone: name}.Resolve(src)
						c.Assert(resolveErr, qt.IsNil, qt.Commentf("%s", date))
						// No clock changes near the turn of the year in these
						// zones, so the next local midnight is unambiguous.
						end := time.Date(day.Year(), day.Month(), day.Day()+1, 0, 0, 0, 0, loc).UTC()
						c.Assert(d.OverdueAt(), qt.Equals, end, qt.Commentf("%s", date))
					}
					local := fmt.Sprintf("%d-12-31T12:00", year)
					d, err := domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: local, TimeZone: name}.Resolve(src)
					c.Assert(err, qt.IsNil)
					c.Assert(d.At(), qt.Equals, time.Date(year, time.December, 31, 12, 0, 0, 0, loc).UTC())
				})
			}
		}
	}
}

// junctionZones are the zones of TestResolveLocalAtJunctions.
var junctionZones = []string{"America/Indiana/Winamac", "America/Metlakatla", "America/Ciudad_Juarez"}

// TestResolveLocalAtJunctions: where Go moves from a zone's listed
// transitions to its rule, an offset period can start before the one that
// precedes it ended. Wall times next to such a junction in the pinned data
// have exactly the candidates of the oracle. Before the periods were cut
// to start where the walk stands, Winamac 03:01, which its jump from CST
// to EDT skips, got a candidate, and Metlakatla 00:29 and Ciudad Juarez
// 22:29, each an hour before a repeated hour, got a second one.
func TestResolveLocalAtJunctions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		zone, wall string
		candidates []string
		next       string
	}{
		{"America/Indiana/Winamac", "2007-03-11T03:01:00Z", nil, "2007-03-11T08:00:00Z"},
		{"America/Indiana/Winamac", "2007-03-11T02:29:00Z", nil, "2007-03-11T08:00:00Z"},
		{"America/Metlakatla", "2019-01-20T00:29:00Z", []string{"2019-01-20T08:29:00Z"}, ""},
		{"America/Metlakatla", "2019-01-20T01:29:00Z", []string{"2019-01-20T09:29:00Z", "2019-01-20T10:29:00Z"}, ""},
		{"America/Ciudad_Juarez", "2022-11-29T22:29:00Z", []string{"2022-11-30T04:29:00Z"}, ""},
		{"America/Ciudad_Juarez", "2022-11-29T23:29:00Z", []string{"2022-11-30T05:29:00Z", "2022-11-30T06:29:00Z"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.zone+"/"+tc.wall, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			loc := load(c, tc.zone)
			wall := utc(c, tc.wall)
			r, err := domain.ResolveLocal(wall, loc)
			c.Assert(err, qt.IsNil)
			var got []string
			for _, cand := range r.Candidates {
				got = append(got, cand.UTC().Format(time.RFC3339))
			}
			c.Assert(got, qt.DeepEquals, tc.candidates)
			var oracle []string
			for _, at := range preimages(wall, loc) {
				oracle = append(oracle, at.Format(time.RFC3339))
			}
			c.Assert(got, qt.DeepEquals, oracle, qt.Commentf("the oracle disagrees"))
			if tc.next == "" {
				c.Assert(r.Next.IsZero(), qt.IsTrue)
				return
			}
			c.Assert(r.Next.UTC().Format(time.RFC3339), qt.Equals, tc.next)
		})
	}
}

// TestResolveLocalStopsOnEndlessPeriods: a zone whose offset changes every
// 15 minutes has more periods around a wall time than the walk visits.
// Resolving there fails as an internal error, never as invalid input, and
// never loops.
func TestResolveLocalStopsOnEndlessPeriods(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	from := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	loc, err := time.LoadLocationFromTZData("Test/Flicker", flickerZone(c, from, 15*time.Minute, 1000))
	c.Assert(err, qt.IsNil)
	wall := from.Add(100 * time.Hour)

	_, err = domain.ResolveLocal(wall, loc)
	c.Assert(err, qt.ErrorMatches, `the offset periods of the time zone Test/Flicker around .* do not advance`)
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsFalse)

	flicker := fixedZones{"Test/Flicker": loc}
	for _, in := range []domain.DeadlineInput{
		{Kind: domain.DeadlineDate, Date: "2026-12-05", TimeZone: "Test/Flicker"},
		{Kind: domain.DeadlineDatetime, Local: "2026-12-05T04:00", TimeZone: "Test/Flicker"},
	} {
		_, err := in.Resolve(flicker)
		c.Assert(err, qt.ErrorMatches, `.* do not advance`, qt.Commentf("%+v", in))
		c.Assert(errors.Is(err, domain.ErrValidation), qt.IsFalse, qt.Commentf("%+v", in))
	}
}

// fixedZones loads the zones of a map.
type fixedZones map[string]*time.Location

func (z fixedZones) Load(name string) (*time.Location, error) {
	if loc, ok := z[name]; ok {
		return loc, nil
	}
	return nil, errors.New("no zone " + name)
}

// flickerZone returns TZif version 2 data (RFC 8536) for a zone that
// switches between UTC and one hour ahead every step, n times from from.
// The version 1 block is empty, so every time is 64 bits.
func flickerZone(c *qt.C, from time.Time, step time.Duration, n uint32) []byte {
	c.Helper()
	times := make([]int64, n)
	types := make([]uint8, n)
	for i := range n {
		times[i] = from.Add(time.Duration(i) * step).Unix()
		types[i] = []uint8{0, 1}[i%2]
	}
	type ttinfo struct {
		UTOff            int32
		IsDST, NameIndex uint8
	}
	header := func(counts [6]uint32) []any {
		// magic, version '2', 15 unused bytes, then isutcnt, isstdcnt,
		// leapcnt, timecnt, typecnt and charcnt
		return []any{[4]byte{'T', 'Z', 'i', 'f'}, [16]byte{'2'}, counts}
	}
	parts := append(header([6]uint32{}), header([6]uint32{0, 0, 0, n, 2, 4})...)
	parts = append(parts, times, types, []ttinfo{{0, 0, 0}, {3600, 1, 2}}, [4]byte{'A', 0, 'B', 0})
	var b []byte
	for _, part := range parts {
		var err error
		b, err = binary.Append(b, binary.BigEndian, part)
		c.Assert(err, qt.IsNil)
	}
	return b
}

// TestFlickerZone: the generated zone has the periods it claims, so the
// test above fails for the reason it names.
func TestFlickerZone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	from := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	loc, err := time.LoadLocationFromTZData("Test/Flicker", flickerZone(c, from, 15*time.Minute, 1000))
	c.Assert(err, qt.IsNil)
	at := from.Add(100*time.Hour + 5*time.Minute)
	start, end := at.In(loc).ZoneBounds()
	c.Assert([]time.Time{start.UTC(), end.UTC()}, qt.DeepEquals,
		[]time.Time{from.Add(100 * time.Hour), from.Add(100*time.Hour + 15*time.Minute)})
	_, off := at.In(loc).Zone()
	c.Assert(slices.Contains([]int{0, 3600}, off), qt.IsTrue)
}
