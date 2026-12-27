package schedule_test

import (
	"strconv"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zones of the tests, whatever the host has

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/connectors/schedule"
)

// zones loads zones from the embedded database.
type zones struct{}

func (zones) Load(name string) (*time.Location, error) { return time.LoadLocation(name) }

func cronPlan(c *qt.C, expr, zone string) schedule.Plan {
	c.Helper()
	p, err := schedule.New(schedule.Schedule{Kind: schedule.KindCron, Cron: expr, Zone: zone}, zones{})
	c.Assert(err, qt.IsNil)
	return p
}

func utc(c *qt.C, s string) time.Time {
	c.Helper()
	t, err := time.Parse(time.RFC3339, s)
	c.Assert(err, qt.IsNil)
	return t
}

func TestParseCron(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, ok := range []string{
		"* * * * *", "*/15 * * * *", "0 9 * * 1-5", "0,30 8-18/2 1,15 * 0", "5/10 * * * *", "0 0 * * 7", "59 23 31 12 6",
	} {
		_, err := schedule.ParseCron(ok)
		c.Assert(err, qt.IsNil, qt.Commentf(ok))
	}
	for _, bad := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *",
		"5-1 * * * *", "MON * * * *", "@daily", "-1 * * * *", "+1 * * * *", "1- * * * *", "* * L * *", "1,,2 * * * *",
	} {
		_, err := schedule.ParseCron(bad)
		c.Assert(err, qt.IsNotNil, qt.Commentf("%q", bad))
	}
}

func TestNewRefusesBadSchedules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for name, s := range map[string]schedule.Schedule{
		"cron without a zone":     {Kind: schedule.KindCron, Cron: "0 9 * * *"},
		"cron in the local zone":  {Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "Local"},
		"unknown zone":            {Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "Mars/Olympus"},
		"a day that never comes":  {Kind: schedule.KindCron, Cron: "0 0 31 2 *", Zone: "UTC"},
		"cron with an interval":   {Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "UTC", Every: time.Hour},
		"interval too short":      {Kind: schedule.KindInterval, Every: 30 * time.Second},
		"interval too long":       {Kind: schedule.KindInterval, Every: 8 * 24 * time.Hour},
		"interval with fractions": {Kind: schedule.KindInterval, Every: time.Minute + time.Millisecond},
		"interval with a cron":    {Kind: schedule.KindInterval, Every: time.Hour, Cron: "* * * * *"},
		"unknown kind":            {Kind: "event"},
	} {
		_, err := schedule.New(s, zones{})
		c.Assert(err, qt.IsNotNil, qt.Commentf(name))
	}
}

// A local time that does not exist runs once at the first valid instant
// after the gap, under the name of the slot it was meant to be; one that
// occurs twice runs once, at its first occurrence.
func TestCronAcrossDaylightSavingTransitions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	berlin := cronPlan(c, "30 2 * * *", "Europe/Berlin")

	// 29 March 2026: 02:00 CET jumps to 03:00 CEST, at 01:00 UTC.
	s, ok := berlin.Next(utc(c, "2026-03-28T12:00:00Z"))
	c.Assert(ok, qt.IsTrue)
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-03-29T02:30", At: utc(c, "2026-03-29T01:00:00Z")})
	s, _ = berlin.Next(s.At)
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-03-30T02:30", At: utc(c, "2026-03-30T00:30:00Z")})

	// 25 October 2026: 03:00 CEST falls back to 02:00 CET; 02:30 occurs
	// at 00:30 and at 01:30 UTC, and runs at the first.
	s, _ = berlin.Next(utc(c, "2026-10-24T12:00:00Z"))
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-10-25T02:30", At: utc(c, "2026-10-25T00:30:00Z")})
	s, _ = berlin.Next(s.At)
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-10-26T02:30", At: utc(c, "2026-10-26T01:30:00Z")})

	// Every slot of the gap runs once, at its end.
	quarter := cronPlan(c, "*/15 * * * *", "Europe/Berlin")
	s, _ = quarter.Next(utc(c, "2026-03-29T00:50:00Z"))
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-03-29T02:00", At: utc(c, "2026-03-29T01:00:00Z")})
	s, _ = quarter.Next(s.At)
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-03-29T03:15", At: utc(c, "2026-03-29T01:15:00Z")})

	// West of UTC, 8 March 2026: 02:00 EST jumps to 03:00 EDT, at 07:00 UTC.
	york := cronPlan(c, "30 2 * * *", "America/New_York")
	s, _ = york.Next(utc(c, "2026-03-07T12:00:00Z"))
	c.Assert(s, qt.DeepEquals, schedule.Slot{Local: "2026-03-08T02:30", At: utc(c, "2026-03-08T07:00:00Z")})

	// A zone with a half-hour transition (Lord Howe, 2:00 to 2:30).
	howe := cronPlan(c, "10 2 * * *", "Australia/Lord_Howe")
	s, _ = howe.Next(utc(c, "2026-10-03T00:00:00Z"))
	c.Assert(s.Local, qt.Equals, "2026-10-04T02:10")
	c.Assert(s.At.In(time.UTC), qt.Equals, utc(c, "2026-10-03T15:30:00Z"))
}

// When both day fields are restricted, either one matches.
func TestCronDayFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := cronPlan(c, "0 9 13 * 5", "UTC")
	var got []string
	at := utc(c, "2026-11-01T00:00:00Z")
	for range 6 {
		s, _ := p.Next(at)
		got, at = append(got, s.Local), s.At
	}
	// Fridays are 6, 13 (also the 13th), 20 and 27 November and 4 and 11
	// December.
	c.Assert(got, qt.DeepEquals, []string{
		"2026-11-06T09:00", "2026-11-13T09:00", "2026-11-20T09:00", "2026-11-27T09:00", "2026-12-04T09:00", "2026-12-11T09:00",
	})
	sunday := cronPlan(c, "0 9 * * 7", "UTC")
	s, _ := sunday.Next(at)
	c.Assert(s.At.Weekday(), qt.Equals, time.Sunday)
}

func TestIntervalDue(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p, err := schedule.New(schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour, Zone: "Europe/Berlin"}, zones{})
	c.Assert(err, qt.IsNil)
	set := utc(c, "2026-03-29T00:10:00Z")

	// A new schedule is due at once.
	first := p.Due(set, schedule.Slot{At: set})
	c.Assert(first.Slot.At, qt.Equals, set)
	c.Assert(first.Next.At, qt.Equals, set.Add(time.Hour))

	// Elapsed time, unaffected by the transition.
	none := p.Due(set.Add(59*time.Minute), first.Slot)
	c.Assert(none.Slot.IsZero(), qt.IsTrue)
	c.Assert(none.Next.At, qt.Equals, set.Add(time.Hour))
	due := p.Due(set.Add(61*time.Minute), first.Slot)
	c.Assert(due.Slot.At, qt.Equals, set.Add(time.Hour))
	c.Assert(due.Missed, qt.Equals, 0)

	// An outage of a day makes one catch-up due, the latest slot.
	late := p.Due(set.Add(24*time.Hour+5*time.Minute), first.Slot)
	c.Assert(late.Slot.At, qt.Equals, set.Add(24*time.Hour))
	c.Assert(late.Missed, qt.Equals, 23)
	c.Assert(late.Next.At, qt.Equals, set.Add(25*time.Hour))

	// A clock set back replays nothing.
	back := p.Due(set.Add(-3*time.Hour), late.Slot)
	c.Assert(back.Slot.IsZero(), qt.IsTrue)
}

func TestCronDueCoalescesMissedSlots(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	daily := cronPlan(c, "0 9 * * *", "America/New_York")
	set := utc(c, "2026-11-01T12:00:00Z")
	c.Assert(daily.Due(set, schedule.Slot{At: set}).Slot.IsZero(), qt.IsTrue, qt.Commentf("a new cron schedule waits"))
	last, _ := daily.Next(set)
	c.Assert(last.Local, qt.Equals, "2026-11-01T09:00") // 14:00 UTC, the day the clocks fall back

	got := daily.Due(utc(c, "2026-11-05T20:00:00Z"), last)
	c.Assert(got.Slot.Local, qt.Equals, "2026-11-05T09:00")
	c.Assert(got.Missed, qt.Equals, 3)
	c.Assert(got.Truncated, qt.IsFalse)
	c.Assert(got.Next.Local, qt.Equals, "2026-11-06T09:00")
	c.Assert(daily.Due(utc(c, "2026-11-01T00:00:00Z"), last).Slot.IsZero(), qt.IsTrue, qt.Commentf("clock set back"))

	// A month without the core: one catch-up, the count truncated.
	minutely := cronPlan(c, "* * * * *", "UTC")
	from := schedule.Slot{Local: "2026-11-01T00:00", At: utc(c, "2026-11-01T00:00:00Z")}
	month := minutely.Due(utc(c, "2026-12-01T00:00:30Z"), from)
	c.Assert(month.Slot.Local, qt.Equals, "2026-12-01T00:00")
	c.Assert(month.Truncated, qt.IsTrue)
	c.Assert(month.Next.Local, qt.Equals, "2026-12-01T00:01")
}

func TestJitterAndBackoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	j := schedule.Jitter("conn/acme/web", time.Minute)
	c.Assert(j, qt.Equals, schedule.Jitter("conn/acme/web", time.Minute))
	c.Assert(j >= 0 && j < time.Minute, qt.IsTrue)
	c.Assert(schedule.Jitter("x", 0), qt.Equals, time.Duration(0))

	now := utc(c, "2026-11-01T00:00:00Z")
	prev := time.Duration(0)
	for n := 1; n <= 30; n++ {
		wait := schedule.RetryAt(now, n, 0, "k").Sub(now)
		base := min(schedule.BackoffBase<<min(n-1, 19), schedule.BackoffMax)
		c.Assert(wait >= base && wait <= base+base/4, qt.IsTrue, qt.Commentf("attempt %d waits %v", n, wait))
		c.Assert(wait >= prev || base == schedule.BackoffMax, qt.IsTrue)
		prev = wait
	}
	c.Assert(schedule.RetryAt(now, 1, 3*time.Hour, "k"), qt.Equals, now.Add(3*time.Hour))
}

// Whatever the expression, zone and instants: the next slot is later, a
// catch-up is never in the future and the slot after it is, and a clock
// set back before the last slot makes nothing due.
func TestScheduleProperties(t *testing.T) {
	t.Parallel()
	exprs := []string{"* * * * *", "*/7 * * * *", "30 2 * * *", "0 9 * * 1-5", "15 1,2,3 * * 0", "0 0 1 * *", "0 12 13 * 5"}
	names := []string{"UTC", "Europe/Berlin", "America/New_York", "Australia/Lord_Howe", "Asia/Kathmandu", "America/Santiago"}
	rapid.Check(t, func(rt *rapid.T) {
		p, err := schedule.New(schedule.Schedule{
			Kind: schedule.KindCron, Cron: rapid.SampledFrom(exprs).Draw(rt, "cron"), Zone: rapid.SampledFrom(names).Draw(rt, "zone"),
		}, zones{})
		if err != nil {
			rt.Fatalf("new: %v", err)
		}
		base := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		after := base.Add(time.Duration(rapid.Int64Range(0, 365*24*60).Draw(rt, "after")) * time.Minute)
		last, ok := p.Next(after)
		if !ok || !last.At.After(after) {
			rt.Fatalf("next of %v is %v", after, last)
		}
		now := last.At.Add(time.Duration(rapid.Int64Range(-600, 20*24*60).Draw(rt, "elapsed")) * time.Minute)
		due := p.Due(now, last)
		if !due.Slot.IsZero() && (due.Slot.At.After(now) || !due.Slot.At.After(last.At)) {
			rt.Fatalf("catch-up %v at %v after %v", due.Slot, now, last)
		}
		if !due.Next.At.After(now) {
			rt.Fatalf("next %v is not after %v", due.Next, now)
		}
		if now.Before(last.At) && !due.Slot.IsZero() {
			rt.Fatalf("a clock set back made %v due", due.Slot)
		}
	})
}

// TestScheduleBounds accepts each value at its limit and refuses the next.
func TestScheduleBounds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	padded := func(size int) string {
		const every = "* * * * *"
		return every + strings.Repeat(" ", size-len(every))
	}
	for expr, ok := range map[string]bool{
		"*/1 * * * *": true, "*/59 * * * *": true, "*/60 * * * *": false, "5-5 * * * *": true, "6-5 * * * *": false,
		padded(schedule.MaxCronLength): true, padded(schedule.MaxCronLength + 1): false,
	} {
		_, err := schedule.ParseCron(expr)
		c.Check(err == nil, qt.Equals, ok, qt.Commentf("%q", strings.TrimSpace(expr)))
	}
	for _, tc := range []struct {
		every time.Duration
		ok    bool
	}{
		{schedule.MinInterval, true},
		{schedule.MinInterval - time.Second, false},
		{schedule.MaxInterval, true},
		{schedule.MaxInterval + time.Second, false},
	} {
		_, err := schedule.New(schedule.Schedule{Kind: schedule.KindInterval, Every: tc.every}, zones{})
		c.Check(err == nil, qt.Equals, tc.ok, qt.Commentf("every %v", tc.every))
	}
	for zone, ok := range map[string]bool{"": true, "Europe/Berlin": true, "Local": false, "Mars/Olympus": false} {
		_, err := schedule.New(schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour, Zone: zone}, zones{})
		c.Check(err == nil, qt.Equals, ok, qt.Commentf("an interval shown in %q", zone))
	}
}

// TestMissedIntervalsAreCounted up to the limit, which is no truncation yet.
func TestMissedIntervalsAreCounted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p, err := schedule.New(schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, zones{})
	c.Assert(err, qt.IsNil)
	last := schedule.Slot{Local: "2026-11-01T00:00:00Z", At: utc(c, "2026-11-01T00:00:00Z")}
	for _, tc := range []struct {
		hours, missed int
		truncated     bool
	}{
		{0, 0, false},
		{1, 0, false},
		{2, 1, false},
		{schedule.MaxCatchUpCount + 1, schedule.MaxCatchUpCount, false},
		{schedule.MaxCatchUpCount + 2, schedule.MaxCatchUpCount, true},
	} {
		due := p.Due(last.At.Add(time.Duration(tc.hours)*time.Hour), last)
		c.Check([]any{due.Missed, due.Truncated, due.Slot.IsZero()}, qt.DeepEquals, []any{tc.missed, tc.truncated, tc.hours == 0},
			qt.Commentf("after %d hours", tc.hours))
	}

	// A cron schedule counts the same way, slot by slot.
	hourly, last := cronPlan(c, "0 * * * *", "UTC"), schedule.Slot{Local: "2026-11-01T00:00", At: last.At}
	for _, tc := range []struct {
		hours, missed int
		truncated     bool
	}{
		{1, 0, false},
		{schedule.MaxCatchUpCount, schedule.MaxCatchUpCount - 1, false},
		{schedule.MaxCatchUpCount + 1, schedule.MaxCatchUpCount, false},
		{schedule.MaxCatchUpCount + 2, schedule.MaxCatchUpCount, true},
	} {
		due := hourly.Due(last.At.Add(time.Duration(tc.hours)*time.Hour), last)
		c.Check([]any{due.Missed, due.Truncated}, qt.DeepEquals, []any{tc.missed, tc.truncated}, qt.Commentf("after %d hours", tc.hours))
		c.Check(due.Slot.At, qt.Equals, last.At.Add(time.Duration(tc.hours)*time.Hour))
	}
}

func TestBackoffGrowsToItsLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now := utc(c, "2026-11-29T14:00:00Z")
	c.Assert(schedule.RetryAt(now, 0, 0, "k"), qt.Equals, schedule.RetryAt(now, 1, 0, "k"))
	for failures, base := range map[int]time.Duration{
		1: time.Minute, 2: 2 * time.Minute, 9: 256 * time.Minute, 10: schedule.BackoffMax, 19: schedule.BackoffMax,
		20: schedule.BackoffMax, 21: schedule.BackoffMax, 1000: schedule.BackoffMax,
	} {
		wait := schedule.RetryAt(now, failures, 0, "k").Sub(now)
		c.Check(wait >= base && wait < base+base/4, qt.IsTrue, qt.Commentf("%d failures wait %v", failures, wait))
	}
	c.Assert(schedule.RetryAt(now, 1, time.Hour, "k"), qt.Equals, now.Add(time.Hour))
	for _, tc := range []struct{ bound, longest time.Duration }{
		{0, 0}, {time.Second - 1, 0}, {time.Second, 0}, {2 * time.Second, time.Second}, {time.Minute, 59 * time.Second},
	} {
		var longest time.Duration
		for i := range 2000 {
			longest = max(longest, schedule.Jitter(strconv.Itoa(i), tc.bound))
		}
		c.Check(longest, qt.Equals, tc.longest, qt.Commentf("jitter within %v", tc.bound))
	}
}
