// Package schedule holds the rules of the source scheduler
// (docs/refresh-and-reconciliation.md §2): when a fixed interval or a
// five-field cron schedule is due, how missed slots coalesce into one
// catch-up, which intended slot names an occurrence, and how jitter and
// backoff spread retries. It is pure: it reads no clock and keeps no
// state, so the scheduler, the store and property tests share it.
//
// An interval is elapsed time from the last occurrence. A cron schedule
// runs in its saved IANA zone: a local time that occurs twice runs once,
// at its first occurrence, and a local time that does not exist runs once
// at the first valid instant after the gap. A clock set back never makes
// an occurrence due again, and a clock set forward, or an outage, makes
// one catch-up due, never one per missed slot.
package schedule

import (
	"errors"
	"hash/fnv"
	"sort"
	"strconv"
	"time"
)

// Kind is the kind of a schedule.
type Kind string

// Kinds.
const (
	KindInterval Kind = "interval"
	KindCron     Kind = "cron"
)

// Bounds of a schedule.
const (
	MinInterval = time.Minute
	MaxInterval = 7 * 24 * time.Hour
	// MaxCatchUpCount is the most missed slots a catch-up counts; more
	// are reported as truncated.
	MaxCatchUpCount = 10000
	// A cron slot is looked for this many days ahead; a schedule that
	// names a day that never comes, such as 31 February, has none.
	searchDays = 5*366 + 1
)

// Schedule is a schedule as it is stored.
type Schedule struct {
	Kind Kind
	// Every is the interval of an interval schedule.
	Every time.Duration
	// Cron is the expression of a cron schedule.
	Cron string
	// Zone is the IANA name of the zone a cron schedule runs in. An
	// interval schedule may name one for display; it does not change
	// the cadence.
	Zone string
}

// Zones loads time zones by IANA name; the Database of internal/platform/tz
// implements it.
type Zones interface {
	Load(name string) (*time.Location, error)
}

// Plan is a checked schedule.
type Plan struct {
	s    Schedule
	cron Cron
	loc  *time.Location
}

// New checks the schedule and returns its plan.
func New(s Schedule, zones Zones) (Plan, error) {
	p := Plan{s: s, loc: time.UTC}
	if s.Zone != "" || s.Kind == KindCron {
		if s.Zone == "" || s.Zone == "Local" {
			return Plan{}, errors.New("a cron schedule names an IANA time zone")
		}
		loc, err := zones.Load(s.Zone)
		if err != nil {
			return Plan{}, errors.New("unknown time zone " + strconv.Quote(s.Zone))
		}
		p.loc = loc
	}
	switch s.Kind {
	case KindInterval:
		if s.Every < MinInterval || s.Every > MaxInterval || s.Every%time.Second != 0 || s.Cron != "" {
			return Plan{}, errors.New("an interval schedule runs every whole number of seconds from " + MinInterval.String() +
				" to " + MaxInterval.String() + ", without a cron expression")
		}
	case KindCron:
		if s.Every != 0 {
			return Plan{}, errors.New("a cron schedule has no interval")
		}
		c, err := ParseCron(s.Cron)
		if err != nil {
			return Plan{}, err
		}
		if _, ok := c.next(time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC), p.loc); !ok {
			return Plan{}, errors.New("the cron expression " + strconv.Quote(s.Cron) + " names no day that occurs")
		}
		p.cron = c
	default:
		return Plan{}, errors.New("unknown schedule kind " + strconv.Quote(string(s.Kind)))
	}
	return p, nil
}

// Schedule returns the schedule the plan was made from.
func (p Plan) Schedule() Schedule { return p.s }

// WithInterval applies a policy-validated cadence to an interval plan.
func (p Plan) WithInterval(every time.Duration) Plan {
	p.s.Every = every
	return p
}

// Slot is one intended occurrence of a schedule.
type Slot struct {
	// Local names the slot: for a cron schedule the intended local time
	// in the schedule's zone, to the minute, such as 2026-03-29T02:30,
	// even when the gap of a transition moved its instant; for an
	// interval the instant in UTC. With the schedule's revision it is
	// the occurrence's durable identity.
	Local string
	// At is when the slot is due, before jitter.
	At time.Time
}

// IsZero reports whether s is the zero Slot.
func (s Slot) IsZero() bool { return s.At.IsZero() }

// localLayout formats the intended local time of a cron slot.
const localLayout = "2006-01-02T15:04"

// Next returns the first slot due strictly after the instant, and false
// when the schedule has none within five years.
func (p Plan) Next(after time.Time) (Slot, bool) {
	if p.s.Kind == KindInterval {
		at := after.UTC().Truncate(time.Second).Add(p.s.Every)
		return Slot{Local: at.Format(time.RFC3339), At: at}, true
	}
	return p.cron.next(after, p.loc)
}

// CatchUp is what is due at an instant.
type CatchUp struct {
	// Slot is the latest slot due, which the one catch-up run takes as
	// its occurrence; zero when nothing is due.
	Slot Slot
	// Missed counts the earlier due slots the catch-up stands for.
	Missed int
	// Truncated reports that more slots were missed than are counted
	// ([MaxCatchUpCount]).
	Truncated bool
	// Next is the first slot after now.
	Next Slot
}

// Due returns what is due at now for a schedule whose last occurrence was
// the slot last. A schedule that has had none passes a slot with no Local
// and the instant it was set at: a new interval schedule is then due at
// once, and a new cron schedule waits for its first slot. A now before
// the last occurrence makes nothing due: a clock set back replays
// nothing.
func (p Plan) Due(now time.Time, last Slot) CatchUp {
	if p.s.Kind == KindInterval {
		return p.intervalDue(now, last)
	}
	var out CatchUp
	cursor := last.At
	// take adds the next slot to out, and reports false once it is not due.
	take := func() bool {
		s, ok := p.cron.next(cursor, p.loc)
		if !ok {
			return false
		}
		if s.At.After(now) {
			out.Next = s
			return false
		}
		if !out.Slot.IsZero() {
			out.Missed++
		}
		out.Slot, cursor = s, s.At
		return true
	}
	for range MaxCatchUpCount + 1 {
		if !take() {
			return out
		}
	}
	// Skip ahead: the slots of the last two days are enough to find the
	// latest one due. Any of them is one more than the catch-up counts.
	if skip := now.Add(-48 * time.Hour); skip.After(cursor) {
		cursor = skip
	}
	for take() {
	}
	out.Truncated = out.Missed > MaxCatchUpCount
	out.Missed = min(out.Missed, MaxCatchUpCount)
	return out
}

func (p Plan) intervalDue(now time.Time, last Slot) CatchUp {
	now = now.UTC().Truncate(time.Second)
	if last.Local == "" {
		slot := Slot{Local: now.Format(time.RFC3339), At: now}
		next, _ := p.Next(now)
		return CatchUp{Slot: slot, Next: next}
	}
	k := int64(now.Sub(last.At) / p.s.Every)
	if k < 1 {
		next, _ := p.Next(last.At)
		return CatchUp{Next: next}
	}
	at := last.At.UTC().Add(time.Duration(k) * p.s.Every)
	out := CatchUp{Slot: Slot{Local: at.Format(time.RFC3339), At: at}, Missed: int(min(k-1, MaxCatchUpCount))}
	out.Truncated = k-1 > MaxCatchUpCount
	out.Next, _ = p.Next(at)
	return out
}

// next returns the first slot of the cron after the instant in loc.
func (c Cron) next(after time.Time, loc *time.Location) (Slot, bool) {
	local := after.In(loc)
	times := c.times()
	for i := range searchDays {
		day := time.Date(local.Year(), local.Month(), local.Day()+i, 0, 0, 0, 0, time.UTC)
		if !c.matchesDay(day) {
			continue
		}
		for _, hm := range times {
			wall := time.Date(day.Year(), day.Month(), day.Day(), hm[0], hm[1], 0, 0, time.UTC)
			at := resolve(wall, loc)
			if at.After(after) {
				return Slot{Local: wall.Format(localLayout), At: at}, true
			}
		}
	}
	return Slot{}, false
}

// resolve returns the instant of the local wall time in loc: its first
// occurrence when it occurs twice, and the first valid instant after the
// gap when it does not occur.
func resolve(wall time.Time, loc *time.Location) time.Time {
	_, before := wall.Add(-48 * time.Hour).In(loc).Zone()
	_, after := wall.Add(48 * time.Hour).In(loc).Zone()
	var best time.Time
	for _, off := range []int{before, after} {
		at := wall.Add(-time.Duration(off) * time.Second)
		if sameWall(at.In(loc), wall) && (best.IsZero() || at.Before(best)) {
			best = at
		}
	}
	if !best.IsZero() {
		return best
	}
	// The wall time falls in a gap: find the transition between the two
	// readings of it.
	earliest := wall.Add(-time.Duration(max(before, after)) * time.Second)
	_, start := earliest.In(loc).Zone()
	gap := max(before, after) - min(before, after)
	seconds := sort.Search(gap, func(s int) bool {
		_, off := earliest.Add(time.Duration(s) * time.Second).In(loc).Zone()
		return off != start
	})
	return earliest.Add(time.Duration(seconds) * time.Second).UTC()
}

func sameWall(t, wall time.Time) bool {
	y, m, d := t.Date()
	wy, wm, wd := wall.Date()
	return y == wy && m == wm && d == wd && t.Hour() == wall.Hour() && t.Minute() == wall.Minute()
}

// Jitter returns a delay from 0 up to bound, fixed for the key, so the
// schedules of many connections do not all fire at the same second and a
// restart does not move one.
func Jitter(key string, bound time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	spread := int64(h.Sum64()>>1) % max(int64(bound/time.Second), 1)
	return time.Duration(spread) * time.Second
}

// Backoff bounds.
const (
	BackoffBase = time.Minute
	BackoffMax  = 6 * time.Hour
)

// RetryAt returns when a scan that failed the given number of times in a
// row is tried again: exponential backoff from [BackoffBase] up to
// [BackoffMax], spread by up to a quarter with jitter fixed for the key
// and the attempt, and never before the wait the source asked for.
func RetryAt(now time.Time, failures int, retryAfter time.Duration, key string) time.Time {
	failures = max(failures, 1)
	// Twenty doublings are far beyond BackoffMax and do not overflow.
	wait := min(BackoffBase<<(min(failures, 20)-1), BackoffMax)
	wait += Jitter(key+"#"+strconv.Itoa(failures), wait/4)
	return now.Add(max(wait, retryAfter))
}
