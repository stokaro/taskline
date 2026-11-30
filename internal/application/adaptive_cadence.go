package application

import (
	"context"
	"errors"
	"slices"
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
	Reason   CadenceReason
}

// CadenceReason explains the last selection of an adaptive interval.
// The schedule's eligibility reason separately explains pauses and retries.
type CadenceReason string

// Adaptive interval choices in order of precedence.
const (
	CadenceRequested CadenceReason = "requested"
	CadenceChanged   CadenceReason = "source_changed"
	CadenceDeadline  CadenceReason = "linked_deadline"
	CadenceDisputed  CadenceReason = "disputed_context"
	CadencePinned    CadenceReason = "linked_pin"
	CadenceCurrent   CadenceReason = "current_task"
	CadenceIdle      CadenceReason = "unchanged"
	CadencePartial   CadenceReason = "partial"
)

// CadenceReasons lists the reasons that can be stored or sent to clients.
func CadenceReasons() []CadenceReason {
	return []CadenceReason{
		CadenceRequested, CadenceChanged, CadenceDeadline, CadenceDisputed, CadencePinned, CadenceCurrent, CadenceIdle, CadencePartial,
	}
}

func (c AdaptiveCadence) check(preferred schedule.Schedule, pending Occurrence) error {
	if err := c.AdaptiveBounds.check(preferred); err != nil {
		return err
	}
	if c.Interval < c.Minimum || c.Interval > c.Maximum || c.Interval%time.Second != 0 ||
		(c.Changed && (pending.IsZero() || c.Interval == 0)) {
		return errors.New("the adaptive interval and accumulated changes must agree with the policy and pending occurrence")
	}
	if c.Reason != "" && (c.Interval == 0 || !slices.Contains(CadenceReasons(), c.Reason)) {
		return errors.New("the cadence reason must explain an enabled adaptive interval")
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

func updateCadence(ctx context.Context, tx ReadTx, s *SourceSchedule, r *SourceRun, now time.Time) error {
	c := &s.Cadence
	if c.Interval == 0 || r.Occurrence.Revision != s.Revision {
		return nil
	}
	c.Changed = c.Changed || r.Changes > 0
	if r.InFlight || r.State == RunStateFailed {
		return nil
	}
	var priority CadenceReason
	var err error
	requested := strings.HasPrefix(r.Occurrence.Slot, "requested:")
	if !c.Changed && !requested {
		priority, err = tx.SourceTaskPriority(ctx, s.Workspace, s.Connection, s.Resource, now, c.Maximum)
		if err != nil {
			return err
		}
	}
	switch {
	case requested:
		c.Interval, c.Reason = c.Minimum, CadenceRequested
	case c.Changed:
		c.Interval, c.Reason = c.Minimum, CadenceChanged
	case priority != "":
		c.Interval, c.Reason = c.Minimum, priority
	case r.Coverage == CoverageComplete:
		c.Interval = min(c.Maximum, max(s.Schedule.Every, c.Interval*2))
		c.Reason = CadenceIdle
	default:
		c.Reason = CadencePartial
	}
	c.Changed = false
	return nil
}
