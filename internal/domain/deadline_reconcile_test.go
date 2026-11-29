package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestReconcileDeadline: a date deadline's overdue time follows a change
// of its zone's offset, with the revision, the update time and the updater
// kept; a datetime deadline and none are left alone without loading a
// zone; a zone that no longer loads fails as invalid input.
func TestReconcileDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	before := fixedZones{"Test/Shift": time.FixedZone("Test/Shift", 3600)}
	after := fixedZones{"Test/Shift": time.FixedZone("Test/Shift", 2*3600)}
	create := func(in domain.DeadlineInput) domain.Task {
		c.Helper()
		d, err := in.Resolve(before)
		c.Assert(err, qt.IsNil)
		nt := newTask(c)
		nt.Deadline = d
		task, err := domain.CreateTask(nt)
		c.Assert(err, qt.IsNil)
		return task
	}

	task := create(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Test/Shift"})
	c.Assert(task.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC))
	same, moved, err := task.ReconcileDeadline(before)
	c.Assert(err, qt.IsNil)
	c.Assert(moved, qt.IsFalse)
	c.Assert(same, qt.Equals, task)

	next, moved, err := task.ReconcileDeadline(after)
	c.Assert(err, qt.IsNil)
	c.Assert(moved, qt.IsTrue)
	c.Assert(next.Deadline().OverdueAt(), qt.Equals, time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC))
	c.Assert([]any{next.Deadline().Kind(), next.Deadline().Date(), next.Deadline().Zone()}, qt.DeepEquals,
		[]any{domain.DeadlineDate, task.Deadline().Date(), "Test/Shift"})
	c.Assert(next.Revision(), qt.Equals, task.Revision())
	c.Assert(next.Record().UpdatedAt, qt.Equals, task.Record().UpdatedAt)
	c.Assert(next.Record().UpdatedBy, qt.Equals, task.Record().UpdatedBy)
	c.Assert(task.ChangedFields(next), qt.DeepEquals, []string{"deadline"})

	_, _, err = task.ReconcileDeadline(fixedZones{})
	var fe *domain.FieldError
	c.Assert(err, qt.ErrorAs, &fe)
	c.Assert([]string{fe.Field, fe.Reason}, qt.DeepEquals, []string{"deadline.time_zone", domain.ReasonInvalidValue})

	for _, in := range []domain.DeadlineInput{
		{Kind: domain.DeadlineDatetime, At: "2026-12-04T10:00:00Z", TimeZone: "Test/Shift"},
		{Kind: domain.DeadlineNone},
	} {
		task := create(in)
		got, moved, err := task.ReconcileDeadline(fixedZones{})
		c.Assert(err, qt.IsNil, qt.Commentf("%+v reads no zone", in))
		c.Assert(moved, qt.IsFalse)
		c.Assert(got, qt.Equals, task)
	}
}
