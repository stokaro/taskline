package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestPlannedReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now, at := created.Add(time.Hour), created.Add(26*time.Hour)
	task := activeTask(c)
	m, err := domain.PlannedReminder(reminderOf(c), occurrence(c, firstUUID), task, fixed(c).owner, at, now)
	c.Assert(err, qt.IsNil)
	r := m.Record()
	c.Assert([]any{r.At, r.State, r.Generation, r.BySnooze, r.Revision, r.CreatedAt, r.UpdatedAt, r.TaskID == task.ID()}, qt.DeepEquals,
		[]any{at, domain.ReminderActive, int64(1), false, domain.Revision(1), now, now, true})
	c.Assert(r.Current, qt.Equals, domain.OccurrenceRecord{
		ID: occurrence(c, firstUUID), Generation: 1, ActivationSeq: 1, DueAt: at, State: domain.OccurrencePending,
	})
	c.Assert(m.SnoozedUntil().IsZero(), qt.IsTrue, qt.Commentf("a planned reminder is not a snooze"))

	for _, tc := range []struct {
		name   string
		task   domain.Task
		at     time.Time
		reason string
		msg    string
	}{
		{"now", task, now, domain.ReasonInvalidValue, "remind_at: the reminder must be after the current time"},
		{"past", task, now.Add(-time.Microsecond), domain.ReasonInvalidValue, "remind_at: the reminder must be after the current time"},
		{
			"completed", apply(c, task, domain.ActionComplete), at, domain.ReasonInvalidTransition,
			"id: only an active task that is not archived takes a new reminder; this one is completed",
		},
		{
			"archived", apply(c, task, domain.ActionArchive), at, domain.ReasonInvalidTransition,
			"id: only an active task that is not archived takes a new reminder; this one is archived",
		},
		{"deleted", apply(c, task, domain.ActionDelete), at, domain.ReasonDeleted, "id: the task is deleted; only the owner can restore it"},
	} {
		_, err := domain.PlannedReminder(reminderOf(c), occurrence(c, firstUUID), tc.task, fixed(c).owner, tc.at, now)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, tc.msg, qt.Commentf("%s", tc.name))
		assertFieldError(c, err, fieldOf(tc.msg), tc.reason)
	}
}

func TestReschedule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at, now := created.Add(2*time.Hour), created.Add(time.Hour)
	later := at.Add(24 * time.Hour)
	task := activeTask(c)
	second := occurrence(c, secondUUID)

	m := planned(c, at)
	next, changed, err := m.Reschedule(later, second, task, now)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	r := next.Record()
	c.Assert([]any{r.At, r.State, r.Generation, r.Revision, r.UpdatedAt}, qt.DeepEquals,
		[]any{later, domain.ReminderActive, int64(2), domain.Revision(2), now})
	c.Assert(r.Current, qt.Equals, domain.OccurrenceRecord{
		ID: second, Generation: 2, ActivationSeq: 1, DueAt: later, State: domain.OccurrencePending,
	}, qt.Commentf("the new generation has an occurrence of its own, so the old notification is stale"))

	_, changed, err = next.Reschedule(later, occurrence(c, firstUUID), task, now)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse, qt.Commentf("the reminder already alerts then"))

	// An explicit time ends a snooze, also at the reminder's own instant,
	// and makes a snooze's one-off reminder an ordinary one.
	snoozedOne, ok := m.Snooze(at.Add(time.Hour), now)
	c.Assert(ok, qt.IsTrue)
	back, changed, err := snoozedOne.Reschedule(at, second, task, now)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert([]any{back.Record().Current.State, back.Record().Current.DueAt, back.SnoozedUntil().IsZero(), back.Record().Generation},
		qt.DeepEquals, []any{domain.OccurrencePending, at, true, int64(2)})
	bySnooze, changed, err := snoozed(c, at, now).Reschedule(at, second, task, now)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{changed, bySnooze.Record().BySnooze, bySnooze.Record().Current.State}, qt.DeepEquals,
		[]any{true, false, domain.OccurrencePending})

	// A done reminder is active again; a removed one stays removed.
	done, ok := m.Acknowledge(at)
	c.Assert(ok, qt.IsTrue)
	revived, changed, err := done.Reschedule(later, second, task, at)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{changed, revived.Record().State, revived.Open(), revived.Record().Generation}, qt.DeepEquals,
		[]any{true, domain.ReminderActive, true, int64(2)})
	removed, ok := m.Remove(now)
	c.Assert(ok, qt.IsTrue)
	_, _, err = removed.Reschedule(later, second, task, now)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(err, qt.ErrorMatches, "reminder_id: the reminder was removed; add a new one")

	_, _, err = m.Reschedule(now, second, task, now)
	c.Assert(err, qt.ErrorMatches, "remind_at: the reminder must be after the current time")
	_, _, err = m.Reschedule(later, second, apply(c, task, domain.ActionDelete), now)
	c.Assert(err, qt.ErrorMatches, "id: the task is deleted; only the owner can restore it")
}

// TestRescheduleWhileNotAlertable moves a reminder of an archived task: it
// gets no occurrence, the snooze the archive kept is gone, and the task's
// return brings only the new instant.
func TestRescheduleWhileNotAlertable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at, now := created.Add(2*time.Hour), created.Add(time.Hour)
	later := at.Add(24 * time.Hour)
	archived := apply(c, activeTask(c), domain.ActionArchive)

	m, ok := planned(c, at).Snooze(at.Add(3*time.Hour), now)
	c.Assert(ok, qt.IsTrue)
	suspended, ok := m.Suspend(now)
	c.Assert(ok, qt.IsTrue)

	next, changed, err := suspended.Reschedule(later, occurrence(c, secondUUID), archived, now)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	r := next.Record()
	c.Assert([]any{r.At, r.State, r.Generation, next.Open(), r.Current.ID == occurrence(c, firstUUID), r.Current.State}, qt.DeepEquals,
		[]any{later, domain.ReminderActive, int64(2), false, true, domain.OccurrenceCanceled},
		qt.Commentf("a task that is not alertable has no open occurrence"))
	_, changed, err = next.Reschedule(later, occurrence(c, secondUUID), archived, now)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse)

	resumed, ok := next.Resume(2, occurrence(c, secondUUID), now.Add(time.Minute))
	c.Assert(ok, qt.IsTrue)
	o := resumed.Record().Current
	c.Assert([]any{o.State, o.DueAt, o.SnoozedUntil.IsZero(), o.Generation, o.ActivationSeq}, qt.DeepEquals,
		[]any{domain.OccurrencePending, later, true, int64(3), int64(2)},
		qt.Commentf("the schedule changed in between, so the old snooze does not come back"))
}

func TestRemoveReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at, now := created.Add(2*time.Hour), created.Add(time.Hour)
	m := planned(c, at)

	removed, ok := m.Remove(now)
	c.Assert(ok, qt.IsTrue)
	r := removed.Record()
	c.Assert([]any{r.State, r.Current.State, r.Revision, removed.Open()}, qt.DeepEquals,
		[]any{domain.ReminderCanceled, domain.OccurrenceCanceled, domain.Revision(2), false})

	// Nothing brings a removed reminder back.
	for name, change := range map[string]func(domain.Reminder) (domain.Reminder, bool){
		"remove":      func(m domain.Reminder) (domain.Reminder, bool) { return m.Remove(now) },
		"snooze":      func(m domain.Reminder) (domain.Reminder, bool) { return m.Snooze(at.Add(time.Hour), now) },
		"end snooze":  func(m domain.Reminder) (domain.Reminder, bool) { return m.EndSnooze(now) },
		"acknowledge": func(m domain.Reminder) (domain.Reminder, bool) { return m.Acknowledge(now) },
		"suspend":     func(m domain.Reminder) (domain.Reminder, bool) { return m.Suspend(now) },
		"resume": func(m domain.Reminder) (domain.Reminder, bool) {
			return m.Resume(2, occurrence(c, secondUUID), now)
		},
		"expire": func(m domain.Reminder) (domain.Reminder, bool) { return m.Expire(at.Add(time.Hour)) },
	} {
		next, changed := change(removed)
		c.Assert(changed, qt.IsFalse, qt.Commentf("%s", name))
		c.Assert(next, qt.Equals, removed, qt.Commentf("%s", name))
	}

	// A snooze the task's exit kept is removed with its reminder, and a
	// done reminder has nothing left to remove.
	held, ok := m.Snooze(at.Add(time.Hour), now)
	c.Assert(ok, qt.IsTrue)
	held, ok = held.Suspend(now)
	c.Assert(ok, qt.IsTrue)
	gone, ok := held.Remove(now)
	c.Assert(ok, qt.IsTrue)
	_, ok = gone.Resume(2, occurrence(c, secondUUID), now)
	c.Assert(ok, qt.IsFalse)
	done, ok := m.Acknowledge(at)
	c.Assert(ok, qt.IsTrue)
	_, ok = done.Remove(at)
	c.Assert(ok, qt.IsFalse)
}
