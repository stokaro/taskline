package application

import (
	"errors"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/connectors/schedule"
)

// AdaptiveBounds allows an interval schedule to shorten or lengthen
// its elapsed cadence around the preferred interval. Zero disables it.
type AdaptiveBounds struct {
	Minimum time.Duration
	Maximum time.Duration
}

func (b AdaptiveBounds) check(preferred schedule.Schedule) error {
	if b == (AdaptiveBounds{}) {
		return nil
	}
	if preferred.Kind != schedule.KindInterval || b.Minimum < schedule.MinInterval || b.Maximum > schedule.MaxInterval ||
		b.Minimum > preferred.Every || preferred.Every > b.Maximum || b.Minimum == b.Maximum ||
		b.Minimum%time.Second != 0 || b.Maximum%time.Second != 0 {
		return errors.New("adaptive bounds must surround the preferred interval and use distinct whole-second values within scheduler limits")
	}
	return nil
}

// AdaptiveCadence records the proposed interval and changes accumulated
// during the pending occurrence. A retry or continuation keeps those changes.
type AdaptiveCadence struct {
	AdaptiveBounds
	Interval time.Duration
	Changed  bool
}

func (c AdaptiveCadence) check(preferred schedule.Schedule, pending Occurrence) error {
	if err := c.AdaptiveBounds.check(preferred); err != nil {
		return err
	}
	if c.Interval < c.Minimum || c.Interval > c.Maximum || c.Interval%time.Second != 0 ||
		(c.Changed && (pending.IsZero() || c.Interval == 0)) {
		return errors.New("the adaptive interval and accumulated changes must agree with the policy and pending occurrence")
	}
	return nil
}

func sourceDue(p schedule.Plan, s SourceSchedule, now time.Time) schedule.CatchUp {
	last := s.Last
	if s.Cadence.Interval != 0 {
		if s.LastAttemptAt.After(last.At) {
			at := s.LastAttemptAt.UTC().Truncate(time.Second)
			last = schedule.Slot{At: at, Local: at.Format(time.RFC3339)}
		}
		p = p.WithInterval(s.Cadence.Interval)
	}
	return p.Due(now, last)
}

func updateCadence(s *SourceSchedule, r *SourceRun) {
	c := &s.Cadence
	if c.Interval == 0 || r.Occurrence.Revision != s.Revision {
		return
	}
	c.Changed = c.Changed || r.Changes > 0
	if r.InFlight || r.State == RunStateFailed {
		return
	}
	switch {
	case c.Changed || strings.HasPrefix(r.Occurrence.Slot, "requested:"):
		c.Interval = c.Minimum
	case r.Coverage == CoverageComplete:
		c.Interval = min(c.Maximum, max(s.Schedule.Every, c.Interval*2))
	}
	c.Changed = false
}
