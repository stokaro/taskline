package domain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

// civil returns the calendar date of t on its own clock.
func civil(t time.Time) domain.CivilDate {
	return domain.CivilDate{Year: t.Year(), Month: t.Month(), Day: t.Day()}
}

func before(a, b domain.CivilDate) bool {
	return a.Year < b.Year || a.Year == b.Year && (a.Month < b.Month || a.Month == b.Month && a.Day < b.Day)
}

// drawDate draws a date from 1970 to 2100, the range of the plan's zone
// matrix.
func drawDate(t *rapid.T) domain.CivilDate {
	day := rapid.IntRange(0, 47846).Draw(t, "days since 1970")
	d := time.Date(1970, time.January, 1+day, 0, 0, 0, 0, time.UTC)
	return civil(d)
}

// TestDateDeadlinesEndTheirDay: in every zone of the matrix, a date
// deadline becomes overdue when its local day has ended. One microsecond
// earlier the clock shows the date or an earlier one, never a later one,
// and at the overdue instant a later date. A day a zone skipped entirely
// ends where the next day begins.
func TestDateDeadlinesEndTheirDay(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		src := rapid.SampledFrom(zoneSources).Draw(t, "data")
		name := rapid.SampledFrom(matrix).Draw(t, "zone")
		date := drawDate(t)
		loc, err := src.Load(name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: date.String(), TimeZone: name}.Resolve(src)
		if err != nil {
			t.Fatalf("%s in %s: %v", date, name, err)
		}
		overdue := d.OverdueAt()
		if overdue.Location() != time.UTC || overdue != domain.Instant(overdue) {
			t.Fatalf("the overdue instant %v is not UTC in whole microseconds", overdue)
		}
		at, justBefore := civil(overdue.In(loc)), civil(overdue.Add(-time.Microsecond).In(loc))
		if !before(date, at) {
			t.Fatalf("%s in %s is overdue at %v, which is on %s", date, name, overdue.In(loc), at)
		}
		if before(date, justBefore) {
			t.Fatalf("%s in %s: one microsecond before %v is already on %s", date, name, overdue.In(loc), justBefore)
		}
	})
}

// preimages is the oracle of ResolveLocal: every instant whose wall clock
// in loc reads wall. It collects the offsets the zone has at each quarter
// hour within 15 hours of wall, as no offset period of the matrix zones
// since 1970 is shorter, and keeps each instant wall minus an offset that
// has that offset.
func preimages(wall time.Time, loc *time.Location) []time.Time {
	offsets := map[int]bool{}
	for k := -60; k <= 60; k++ {
		_, off := wall.Add(time.Duration(k) * 15 * time.Minute).In(loc).Zone()
		offsets[off] = true
	}
	var out []time.Time
	for off := range offsets {
		c := wall.Add(-time.Duration(off) * time.Second)
		if _, got := c.In(loc).Zone(); got == off {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out
}

// drawWall draws a wall-clock time from 1970 to 2100 in minutes, with a
// bias towards the early hours, when clocks change.
func drawWall(t *rapid.T) time.Time {
	date := drawDate(t)
	hour := rapid.OneOf(rapid.IntRange(0, 3), rapid.IntRange(0, 23)).Draw(t, "hour")
	minute := rapid.SampledFrom([]int{0, 15, 30, 45, rapid.IntRange(0, 59).Draw(t, "minute")}).Draw(t, "minutes")
	return time.Date(date.Year, date.Month, date.Day, hour, minute, 0, 0, time.UTC)
}

// TestResolveLocalMatchesTheOracle: in every zone of the matrix, the
// candidates of a wall-clock time are exactly the instants whose clock
// reads it, earliest first and in the zone; a time without one has the
// first instant after the gap.
func TestResolveLocalMatchesTheOracle(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		src := rapid.SampledFrom(zoneSources).Draw(t, "data")
		name := rapid.SampledFrom(matrix).Draw(t, "zone")
		loc, err := src.Load(name)
		if err != nil {
			t.Fatal(err)
		}
		wall := drawWall(t)
		r, err := domain.ResolveLocal(wall, loc)
		if err != nil {
			t.Fatalf("%s in %s: %v", wall.Format(time.DateTime), name, err)
		}
		want := preimages(wall, loc)
		got := make([]time.Time, len(r.Candidates))
		for i, c := range r.Candidates {
			if c.Location() != loc {
				t.Fatalf("candidate %v is not in %s", c, name)
			}
			got[i] = c.UTC()
		}
		if !slices.EqualFunc(got, want, time.Time.Equal) {
			t.Fatalf("%s in %s: candidates %v, want %v", wall.Format(time.DateTime), name, got, want)
		}
		checkNext(t, r, wall, loc)
	})
}

// checkNext checks the proposal of a nonexistent wall time: its clock
// reads the wall time or later, and the instant before it reads earlier.
// An existing wall time has none.
func checkNext(t *rapid.T, r domain.LocalResolution, wall time.Time, loc *time.Location) {
	if len(r.Candidates) > 0 {
		if !r.Next.IsZero() {
			t.Fatalf("an existing time proposes %v", r.Next)
		}
		return
	}
	reads := func(at time.Time) time.Time {
		l := at.In(loc)
		return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC)
	}
	if r.Next.IsZero() || r.Next.Location() != loc || reads(r.Next).Before(wall) || !reads(r.Next.Add(-time.Nanosecond)).Before(wall) {
		t.Fatalf("%s: the proposal %v is not the end of the gap", wall.Format(time.DateTime), r.Next)
	}
}

// fuzzZones are the zones the fuzz targets resolve in: the matrix and
// zones with unusual rules, such as a 30-minute daylight saving shift, a
// negative one, a removed day and offsets in minutes.
var fuzzZones = append(slices.Clone(matrix),
	"Australia/Lord_Howe", "Europe/Dublin", "Africa/Casablanca", "Pacific/Apia", "Asia/Kathmandu", "America/St_Johns",
	"Antarctica/Troll", "Africa/Monrovia", "America/Sao_Paulo", "Asia/Tehran")

// FuzzResolveLocal resolves arbitrary wall-clock times: it never panics,
// every candidate reads the wall time in its zone, at most two exist,
// earliest first, and a time with none has the end of its gap.
func FuzzResolveLocal(f *testing.F) {
	for _, seed := range []struct {
		zone uint8
		unix int64
	}{{1, 1792549800}, {1, 1774751400}, {6, 1775356200}, {12, 1325203200}, {0, -2208988800}, {7, 253402300799}} {
		f.Add(seed.zone, seed.unix, int32(0))
	}
	f.Fuzz(func(t *testing.T, zone uint8, unix int64, nanos int32) {
		name := fuzzZones[int(zone)%len(fuzzZones)]
		loc, err := zoneSources[int(zone)/len(fuzzZones)%len(zoneSources)].Load(name)
		if err != nil {
			t.Skip(err)
		}
		// From 1900 to 9999, the range of deadlines.
		const lo, span = -2208988800, 253402300800 + 2208988800
		wall := time.Unix(lo+(unix%span+span)%span, int64(nanos)%1e9).UTC()
		r, err := domain.ResolveLocal(wall, loc)
		if err != nil {
			t.Fatalf("%v in %s: %v", wall, name, err)
		}
		if len(r.Candidates) > 2 {
			t.Fatalf("%v in %s has %d candidates", wall, name, len(r.Candidates))
		}
		for i, c := range r.Candidates {
			l := c.In(loc)
			if got := time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC); !got.Equal(wall) {
				t.Fatalf("candidate %v of %v in %s reads %v", c, wall, name, got)
			}
			if i > 0 && !r.Candidates[i-1].Before(c) {
				t.Fatalf("the candidates of %v in %s are not in order: %v", wall, name, r.Candidates)
			}
		}
		if len(r.Candidates) == 0 && (r.Next.IsZero() || !r.Next.After(wall.Add(-15*time.Hour))) {
			t.Fatalf("%v in %s has no candidate and the proposal %v", wall, name, r.Next)
		}
	})
}

// FuzzDeadlineParams resolves arbitrary deadline inputs: it never panics,
// a refusal is a validation failure with no deadline, and an accepted
// deadline has its kind's shape, an overdue instant in range and
// survives a restore.
func FuzzDeadlineParams(f *testing.F) {
	for _, in := range []domain.DeadlineInput{
		{Kind: "none"},
		{Kind: "date", Date: "2026-12-04", TimeZone: "Europe/Prague"},
		{Kind: "datetime", At: "2026-12-04T14:30:00+01:00", TimeZone: "Europe/Prague"},
		{Kind: "datetime", Local: "2026-10-25T02:30", TimeZone: "Europe/Prague"},
		{Kind: "datetime", Local: "2026-03-29T02:30:59", TimeZone: "Europe/Prague"},
		{Kind: "date", Date: "9999-12-31", TimeZone: "Pacific/Kiritimati"},
		{Kind: "date", Date: "2026-02-29", TimeZone: "Local"},
		{Kind: "datetime", At: "2026-12-04T14:30:00", Local: "x", Date: "y", TimeZone: "../etc/passwd"},
	} {
		f.Add(string(in.Kind), in.Date, in.At, in.Local, in.TimeZone)
	}
	f.Fuzz(func(t *testing.T, kind, date, at, local, zone string) {
		in := domain.DeadlineInput{Kind: domain.DeadlineKind(kind), Date: date, At: at, Local: local, TimeZone: zone}
		d, err := in.Resolve(zones)
		if err != nil {
			if !errors.Is(err, domain.ErrValidation) || d != (domain.Deadline{}) {
				t.Fatalf("%+v: %v with %+v", in, err, d)
			}
			return
		}
		if d.Kind() != in.Kind {
			t.Fatalf("%+v resolved to kind %s", in, d.Kind())
		}
		back, err := domain.RestoreDeadline(d.Kind(), d.Date(), d.At(), d.Zone(), d.OverdueAt())
		if err != nil || back != d {
			t.Fatalf("%+v resolved to %+v, which restores to %+v, %v", in, d, back, err)
		}
		if d.Kind() != domain.DeadlineNone && (d.Zone() != zone || d.OverdueAt().IsZero()) {
			t.Fatalf("%+v resolved to %+v", in, d)
		}
	})
}
