package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// The fixed IDs of the reminder tests.
const (
	reminderUUID = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a50"
	firstUUID    = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a51"
	secondUUID   = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a52"
)

func reminderOf(c *qt.C) domain.ReminderID {
	c.Helper()
	id, err := domain.ParseReminderID(reminderUUID)
	c.Assert(err, qt.IsNil)
	return id
}

func occurrence(c *qt.C, s string) domain.OccurrenceID {
	c.Helper()
	id, err := domain.ParseOccurrenceID(s)
	c.Assert(err, qt.IsNil)
	return id
}

// activeTask is a new, open task.
func activeTask(c *qt.C) domain.Task {
	c.Helper()
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	return task
}

func apply(c *qt.C, task domain.Task, a domain.Action) domain.Task {
	c.Helper()
	next, _, err := task.Apply(domain.Transition{Action: a}, created, fixed(c).owner)
	c.Assert(err, qt.IsNil)
	return next
}

// snoozed is the reminder that a snooze of an active task until the time
// until makes at the time now.
func snoozed(c *qt.C, until, now time.Time) domain.Reminder {
	c.Helper()
	m, err := domain.SnoozeReminder(reminderOf(c), occurrence(c, firstUUID), activeTask(c), fixed(c).owner, until, now)
	c.Assert(err, qt.IsNil)
	return m
}

// planned is an absolute reminder at the time at with a pending
// occurrence, as a store would hold it.
func planned(c *qt.C, at time.Time) domain.Reminder {
	c.Helper()
	f := fixed(c)
	m, err := domain.NewReminder(domain.ReminderRecord{
		ID: reminderOf(c), WorkspaceID: f.workspace, TaskID: f.task, Recipient: f.owner, At: at, State: domain.ReminderActive,
		Generation: 1, Revision: 1, CreatedAt: created, CreatedBy: f.owner, UpdatedAt: created,
		Current: domain.OccurrenceRecord{
			ID: occurrence(c, firstUUID), Generation: 1, ActivationSeq: 1, DueAt: at, State: domain.OccurrencePending,
		},
	})
	c.Assert(err, qt.IsNil)
	return m
}

func TestSnoozeReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now, until := created.Add(time.Hour), created.Add(2*time.Hour)
	m := snoozed(c, until, now)
	r := m.Record()
	c.Assert([]any{r.At, r.State, r.Generation, r.BySnooze, r.Revision, r.CreatedAt, r.UpdatedAt}, qt.DeepEquals,
		[]any{until, domain.ReminderActive, int64(1), true, domain.Revision(1), now, now})
	c.Assert(r.Current, qt.Equals, domain.OccurrenceRecord{
		ID: occurrence(c, firstUUID), Generation: 1, ActivationSeq: 1, DueAt: until, SnoozedUntil: until, State: domain.OccurrenceSnoozed,
	})
	c.Assert(m.Open(), qt.IsTrue)
	c.Assert(r.Current.Effective(), qt.Equals, until)

	task := activeTask(c)
	for _, tc := range []struct {
		name   string
		task   domain.Task
		until  time.Time
		reason string
		msg    string
	}{
		{"now", task, now, domain.ReasonInvalidValue, "until: the snooze must end after the current time"},
		{"past", task, now.Add(-time.Second), domain.ReasonInvalidValue, "until: the snooze must end after the current time"},
		{
			"completed", apply(c, task, domain.ActionComplete), until, domain.ReasonInvalidTransition,
			"id: only an active task that is not archived has reminders to snooze; this one is completed",
		},
		{
			"archived", apply(c, task, domain.ActionArchive), until, domain.ReasonInvalidTransition,
			"id: only an active task that is not archived has reminders to snooze; this one is archived",
		},
		{
			"deleted", apply(c, task, domain.ActionDelete), until, domain.ReasonDeleted,
			"id: the task is deleted; only the owner can restore it",
		},
	} {
		_, err := domain.SnoozeReminder(reminderOf(c), occurrence(c, firstUUID), tc.task, fixed(c).owner, tc.until, now)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, tc.msg, qt.Commentf("%s", tc.name))
		assertFieldError(c, err, fieldOf(tc.msg), tc.reason)
	}
}

func fieldOf(msg string) string {
	for i := range len(msg) {
		if msg[i] == ':' {
			return msg[:i]
		}
	}
	return ""
}

// TestReminderSnooze: a snooze moves an open occurrence that alerts before
// its end, and leaves alone one that alerts at or after it, and a closed
// one.
func TestReminderSnooze(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(time.Hour)
	m := planned(c, at)
	later, changed := m.Snooze(at.Add(time.Minute), created)
	c.Assert(changed, qt.IsTrue)
	r := later.Record()
	c.Assert([]any{r.Current.State, r.Current.SnoozedUntil, r.Current.DueAt, r.Revision, r.UpdatedAt}, qt.DeepEquals,
		[]any{domain.OccurrenceSnoozed, at.Add(time.Minute), at, domain.Revision(2), created})
	for _, until := range []time.Time{at, at.Add(-time.Minute)} {
		same, moved := m.Snooze(until, created)
		c.Assert(moved, qt.IsFalse)
		c.Assert(same, qt.Equals, m)
	}
	again, changed := later.Snooze(at.Add(2*time.Minute), created)
	c.Assert(changed, qt.IsTrue, qt.Commentf("a longer snooze moves a snoozed occurrence"))
	c.Assert(again.Record().Current.SnoozedUntil, qt.Equals, at.Add(2*time.Minute))
	_, changed = later.Snooze(at, created)
	c.Assert(changed, qt.IsFalse, qt.Commentf("a shorter snooze never moves an alert earlier"))
	done, _ := m.Acknowledge(at)
	_, changed = done.Snooze(at.Add(time.Hour), at)
	c.Assert(changed, qt.IsFalse)
}

// TestReminderEndSnooze: End Snooze cancels a reminder that a snooze
// created, and returns any other occurrence to its due time, or
// acknowledges it when that time has passed.
func TestReminderEndSnooze(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	now := created.Add(time.Hour)
	bySnooze := snoozed(c, now.Add(time.Hour), now)
	ended, changed := bySnooze.EndSnooze(now.Add(time.Minute))
	c.Assert(changed, qt.IsTrue)
	c.Assert([]any{ended.Record().State, ended.Record().Current.State, ended.Open()}, qt.DeepEquals,
		[]any{domain.ReminderCanceled, domain.OccurrenceCanceled, false})

	at := created.Add(2 * time.Hour)
	s, _ := planned(c, at).Snooze(at.Add(time.Hour), created)
	back, changed := s.EndSnooze(now)
	c.Assert(changed, qt.IsTrue)
	r := back.Record()
	c.Assert([]any{r.State, r.Current.State, r.Current.SnoozedUntil.IsZero(), r.Current.Effective()}, qt.DeepEquals,
		[]any{domain.ReminderActive, domain.OccurrencePending, true, at})
	late, changed := s.EndSnooze(at)
	c.Assert(changed, qt.IsTrue)
	r = late.Record()
	c.Assert([]any{r.State, r.Current.State, r.Current.AcknowledgedAt, r.Current.SnoozedUntil.IsZero()}, qt.DeepEquals,
		[]any{domain.ReminderDone, domain.OccurrenceAcknowledged, at, true})

	_, changed = planned(c, at).EndSnooze(now)
	c.Assert(changed, qt.IsFalse, qt.Commentf("a pending occurrence has no snooze to end"))
	_, changed = ended.EndSnooze(now)
	c.Assert(changed, qt.IsFalse)
}

// TestReminderEndSnoozeOfASuspendedTask: End Snooze while the task is not
// alertable ends the snooze that the task's exit canceled, so the task's
// return does not bring it back. A reminder that a snooze created is
// canceled; any other keeps its own instant, or is done when that passed.
// A suspended reminder with no snooze, or a pending occurrence of an
// earlier generation, has nothing to end.
func TestReminderEndSnoozeOfASuspendedTask(t *testing.T) {
	t.Parallel()
	at := created.Add(2 * time.Hour)
	until := created.Add(3 * time.Hour)
	held := func(c *qt.C, m domain.Reminder) domain.Reminder {
		c.Helper()
		off, changed := m.Suspend(created)
		c.Assert(changed, qt.IsTrue)
		return off
	}
	for _, tc := range []struct {
		name  string
		make  func(c *qt.C) domain.Reminder
		now   time.Time
		state domain.ReminderState
	}{
		{"made by a snooze", func(c *qt.C) domain.Reminder { return held(c, snoozed(c, until, created)) }, created, domain.ReminderCanceled},
		{
			"made by a snooze, its end passed", func(c *qt.C) domain.Reminder { return held(c, snoozed(c, until, created)) }, until,
			domain.ReminderCanceled,
		},
		{"its instant ahead", func(c *qt.C) domain.Reminder {
			s, _ := planned(c, at).Snooze(until, created)
			return held(c, s)
		}, created, domain.ReminderActive},
		{"its instant passed", func(c *qt.C) domain.Reminder {
			s, _ := planned(c, at).Snooze(until, created)
			return held(c, s)
		}, at, domain.ReminderDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			off := tc.make(c)
			ended, changed := off.EndSnooze(tc.now)
			c.Assert(changed, qt.IsTrue)
			r := ended.Record()
			c.Assert([]any{r.State, r.Current.State, r.Current.SnoozedUntil.IsZero(), r.Revision}, qt.DeepEquals,
				[]any{tc.state, domain.OccurrenceCanceled, true, off.Revision() + 1})
			_, changed = ended.EndSnooze(tc.now)
			c.Assert(changed, qt.IsFalse, qt.Commentf("nothing is left to end"))
			back, changed := ended.Resume(2, occurrence(c, secondUUID), tc.now)
			if tc.state != domain.ReminderActive {
				c.Assert(changed, qt.IsFalse, qt.Commentf("a reminder that is no longer active stays as it is"))
				return
			}
			c.Assert(changed, qt.IsTrue)
			c.Assert([]any{back.Record().Current.State, back.Record().Current.Effective()}, qt.DeepEquals,
				[]any{domain.OccurrencePending, at}, qt.Commentf("the return brings back the instant, not the snooze"))
		})
	}

	c := qt.New(t)
	_, changed := held(c, planned(c, at)).EndSnooze(created)
	c.Assert(changed, qt.IsFalse, qt.Commentf("a canceled pending occurrence had no snooze"))
}

func TestReminderAcknowledge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(time.Hour)
	done, changed := planned(c, at).Acknowledge(at)
	c.Assert(changed, qt.IsTrue)
	r := done.Record()
	c.Assert([]any{r.State, r.Current.State, r.Current.AcknowledgedAt, r.Revision}, qt.DeepEquals,
		[]any{domain.ReminderDone, domain.OccurrenceAcknowledged, at, domain.Revision(2)})
	_, changed = done.Acknowledge(at)
	c.Assert(changed, qt.IsFalse)

	// An alert that has not fired cannot be seen: before its time, and
	// while it is snoozed until later, an acknowledgement changes nothing,
	// so answering an old banner does not end a snooze.
	early := planned(c, at)
	c.Assert(early.Alerted(at.Add(-time.Microsecond)), qt.IsFalse)
	_, changed = early.Acknowledge(at.Add(-time.Microsecond))
	c.Assert(changed, qt.IsFalse)
	snoozedOne, _ := early.Snooze(at.Add(time.Hour), at)
	c.Assert([]any{snoozedOne.Alerted(at.Add(30 * time.Minute)), snoozedOne.Alerted(at.Add(time.Hour))}, qt.DeepEquals, []any{false, true})
	same, changed := snoozedOne.Acknowledge(at.Add(30 * time.Minute))
	c.Assert(changed, qt.IsFalse)
	c.Assert(same, qt.Equals, snoozedOne)
	seen, changed := snoozedOne.Acknowledge(at.Add(time.Hour))
	c.Assert(changed, qt.IsTrue)
	c.Assert(seen.Record().Current.SnoozedUntil.IsZero(), qt.IsTrue)
}

// TestReminderSuspendAndResume: leaving the alertable state cancels the
// open occurrence and keeps the reminder; coming back starts a new
// generation that brings back a snooze still ahead, or the instant if it
// is ahead, and otherwise makes the reminder done.
func TestReminderSuspendAndResume(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(3 * time.Hour)
	pending := planned(c, at)
	off, changed := pending.Suspend(created)
	c.Assert(changed, qt.IsTrue)
	c.Assert([]any{off.Record().State, off.Record().Current.State, off.Open()}, qt.DeepEquals,
		[]any{domain.ReminderActive, domain.OccurrenceCanceled, false})
	_, changed = off.Suspend(created)
	c.Assert(changed, qt.IsFalse)

	on, changed := off.Resume(2, occurrence(c, secondUUID), created.Add(time.Hour))
	c.Assert(changed, qt.IsTrue)
	c.Assert(on.Record().Generation, qt.Equals, int64(2))
	c.Assert(on.Record().Current, qt.Equals, domain.OccurrenceRecord{
		ID: occurrence(c, secondUUID), Generation: 2, ActivationSeq: 2, DueAt: at, State: domain.OccurrencePending,
	})
	_, changed = on.Resume(3, occurrence(c, firstUUID), created)
	c.Assert(changed, qt.IsFalse, qt.Commentf("an open occurrence is not replaced"))

	gone, changed := off.Resume(2, occurrence(c, secondUUID), at)
	c.Assert(changed, qt.IsTrue)
	c.Assert([]any{gone.Record().State, gone.Record().Generation, gone.Record().Current.ID == occurrence(c, firstUUID), gone.Open()},
		qt.DeepEquals, []any{domain.ReminderDone, int64(2), true, false}, qt.Commentf("an instant that passed is not created again"))

	s, _ := pending.Snooze(at.Add(time.Hour), created)
	s, _ = s.Suspend(created)
	c.Assert(s.Record().Current.SnoozedUntil, qt.Equals, at.Add(time.Hour), qt.Commentf("the canceled snooze keeps its end"))
	back, _ := s.Resume(2, occurrence(c, secondUUID), at)
	c.Assert(back.Record().Current, qt.Equals, domain.OccurrenceRecord{
		ID: occurrence(c, secondUUID), Generation: 2, ActivationSeq: 2, DueAt: at, SnoozedUntil: at.Add(time.Hour),
		State: domain.OccurrenceSnoozed,
	}, qt.Commentf("the snooze survives the round trip"))
	expired, _ := s.Resume(2, occurrence(c, secondUUID), at.Add(time.Hour))
	c.Assert(expired.Record().State, qt.Equals, domain.ReminderDone)

	acked, _ := pending.Acknowledge(at)
	c.Assert(acked.Record().State, qt.Equals, domain.ReminderDone)
	_, changed = acked.Resume(2, occurrence(c, secondUUID), created)
	c.Assert(changed, qt.IsFalse, qt.Commentf("a done reminder stays done"))
	ended, _ := snoozed(c, at, created).EndSnooze(created)
	_, changed = ended.Resume(2, occurrence(c, secondUUID), created)
	c.Assert(changed, qt.IsFalse)
}

// TestReminderExpire: an active reminder without an open occurrence is
// done once its instant passed.
func TestReminderExpire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(time.Hour)
	off, _ := planned(c, at).Suspend(created)
	_, changed := off.Expire(at.Add(-time.Second))
	c.Assert(changed, qt.IsFalse)
	done, changed := off.Expire(at)
	c.Assert(changed, qt.IsTrue)
	c.Assert(done.Record().State, qt.Equals, domain.ReminderDone)
	_, changed = done.Expire(at)
	c.Assert(changed, qt.IsFalse)
	_, changed = planned(c, at).Expire(at.Add(time.Hour))
	c.Assert(changed, qt.IsFalse, qt.Commentf("an open occurrence keeps its reminder"))

	s, _ := planned(c, at).Snooze(at.Add(time.Hour), created)
	s, _ = s.Suspend(created)
	_, changed = s.Expire(at.Add(time.Minute))
	c.Assert(changed, qt.IsFalse, qt.Commentf("a canceled snooze still ahead keeps the reminder"))
	_, changed = s.Expire(at.Add(time.Hour))
	c.Assert(changed, qt.IsTrue)
}

func TestReminderSnoozedUntil(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(time.Hour)
	c.Assert(planned(c, at).SnoozedUntil().IsZero(), qt.IsTrue)
	s, _ := planned(c, at).Snooze(at.Add(time.Hour), created)
	c.Assert(s.SnoozedUntil(), qt.Equals, at.Add(time.Hour))
	off, _ := s.Suspend(created)
	c.Assert(off.SnoozedUntil().IsZero(), qt.IsTrue, qt.Commentf("a canceled snooze is not shown"))
}

// TestNewReminderRefuses: stored data that breaks a rule is corrupt.
func TestNewReminderRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	good := planned(c, created.Add(time.Hour)).Record()
	for _, tc := range []struct {
		name   string
		change func(*domain.ReminderRecord)
		msg    string
	}{
		{"no ID", func(r *domain.ReminderRecord) { r.ID = domain.ReminderID{} }, "an identifier is missing"},
		{"no recipient", func(r *domain.ReminderRecord) { r.Recipient = domain.PrincipalID{} }, "an identifier is missing"},
		{"no time", func(r *domain.ReminderRecord) { r.At = time.Time{} }, "a time is missing"},
		{"state", func(r *domain.ReminderRecord) { r.State, r.Current = "paused", domain.OccurrenceRecord{} }, "the state paused is unknown"},
		{
			"generation", func(r *domain.ReminderRecord) { r.Generation, r.Current = 0, domain.OccurrenceRecord{} },
			"the generation and the revision start at 1",
		},
		{"revision", func(r *domain.ReminderRecord) { r.Revision = 0 }, "the generation and the revision start at 1"},
		{"occurrence state", func(r *domain.ReminderRecord) { r.Current.State = "late" }, "the occurrence state late is unknown"},
		{
			"future generation", func(r *domain.ReminderRecord) { r.Current.Generation, r.Current.State = 2, domain.OccurrenceCanceled },
			"the occurrence is of a generation the reminder never had",
		},
		{"no activation", func(r *domain.ReminderRecord) { r.Current.ActivationSeq = 0 }, "the occurrence has no activation or due time"},
		{"no due time", func(r *domain.ReminderRecord) { r.Current.DueAt = time.Time{} }, "the occurrence has no activation or due time"},
		{
			"snooze without end", func(r *domain.ReminderRecord) { r.Current.State = domain.OccurrenceSnoozed },
			"a snoozed occurrence has no end",
		},
		{
			"acknowledged without time", func(r *domain.ReminderRecord) { r.Current.State = domain.OccurrenceAcknowledged },
			"the acknowledgement time does not fit the state",
		},
		{
			"time without acknowledgement", func(r *domain.ReminderRecord) { r.Current.AcknowledgedAt = created },
			"the acknowledgement time does not fit the state",
		},
		{
			"open in a done reminder", func(r *domain.ReminderRecord) { r.State = domain.ReminderDone },
			"an open occurrence belongs to the current generation of an active reminder",
		},
		{
			"open in an old generation", func(r *domain.ReminderRecord) { r.Generation = 2 },
			"an open occurrence belongs to the current generation of an active reminder",
		},
	} {
		r := good
		tc.change(&r)
		_, err := domain.NewReminder(r)
		c.Assert(err, qt.ErrorIs, domain.ErrInvalidReminder, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, "reminder "+r.ID.String()+": "+tc.msg, qt.Commentf("%s", tc.name))
	}
	none := good
	none.Current = domain.OccurrenceRecord{}
	_, err := domain.NewReminder(none)
	c.Assert(err, qt.IsNil, qt.Commentf("a reminder may have no occurrence"))
}

func TestOccurrenceStates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var open []domain.OccurrenceState
	for _, s := range domain.OccurrenceStates() {
		if s.Open() {
			open = append(open, s)
		}
	}
	c.Assert(open, qt.DeepEquals, []domain.OccurrenceState{domain.OccurrencePending, domain.OccurrenceSnoozed})
	c.Assert(domain.ReminderStates(), qt.HasLen, 4)
}
