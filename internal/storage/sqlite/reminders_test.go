package sqlite_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// fixtureID draws the next ID of the fixture's sequence as an ID of kind
// T.
func fixtureID[T any](f *fixture, from func(uuid.UUID) (T, error)) T {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := from(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

// reminder returns an active reminder of the task for the store's owner at
// the instant at, with a pending occurrence due then, as edit leaves it.
func (f *fixture) reminder(s *sqlite.Store, task domain.Task, at time.Time, edit func(r *domain.ReminderRecord)) domain.Reminder {
	f.c.Helper()
	now, owner := f.clock.Now(), s.Info().Owner
	r := domain.ReminderRecord{
		ID: fixtureID(f, domain.ReminderIDFrom), WorkspaceID: task.WorkspaceID(), TaskID: task.ID(), Recipient: owner, At: at,
		State: domain.ReminderActive, Generation: 1, Revision: 1, CreatedAt: now, CreatedBy: owner, UpdatedAt: now,
		Current: domain.OccurrenceRecord{
			ID: fixtureID(f, domain.OccurrenceIDFrom), Generation: 1, ActivationSeq: task.ActivationSeq(), DueAt: at,
			State: domain.OccurrencePending,
		},
	}
	if edit != nil {
		edit(&r)
	}
	m, err := domain.NewReminder(r)
	f.c.Assert(err, qt.IsNil)
	return m
}

func (f *fixture) insertReminders(s *sqlite.Store, rs ...domain.Reminder) {
	f.c.Helper()
	f.c.Assert(write(f.c, s, func(ctx context.Context, tx application.Tx) error {
		for i := range rs {
			if err := tx.InsertReminder(ctx, rs[i]); err != nil {
				return err
			}
		}
		return nil
	}), qt.IsNil)
}

func (f *fixture) updateReminder(s *sqlite.Store, m domain.Reminder, expected domain.Revision) error {
	f.c.Helper()
	return write(f.c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateReminder(ctx, m, expected) })
}

func remindersOf(c *qt.C, s *sqlite.Store, task domain.TaskID, recipient domain.PrincipalID) []domain.Reminder {
	c.Helper()
	return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Reminder, error) {
		return tx.Reminders(ctx, s.Info().Workspace, task, recipient)
	})
}

// sameReminders compares reminders with ==, which sees every field of the
// record; a reminder has no exported fields for a deep comparison.
func sameReminders(c *qt.C, got, want []domain.Reminder) {
	c.Helper()
	c.Assert(got, qt.HasLen, len(want))
	for i := range want {
		c.Assert(got[i] == want[i], qt.IsTrue, qt.Commentf("reminder %d:\ngot  %+v\nwant %+v", i, got[i].Record(), want[i].Record()))
	}
}

// TestReminderRoundTrip stores reminders with and without an occurrence,
// changes them at their revisions and reads them back: the latest
// occurrence comes with its reminder, and an older one stays readable by
// its ID with the state it closed in.
func TestReminderRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	task := f.newTask(s, "Reminded")
	f.insert(s, task)
	due := time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC)
	pending := f.reminder(s, task, due, nil)
	bare := f.reminder(s, task, due.Add(time.Hour), func(r *domain.ReminderRecord) { r.Current = domain.OccurrenceRecord{} })
	f.insertReminders(s, pending, bare)

	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{pending, bare})
	sameReminders(c, remindersOf(c, s, task.ID(), domain.PrincipalID{}), []domain.Reminder{pending, bare})
	c.Assert(remindersOf(c, s, task.ID(), fixtureID(f, domain.PrincipalIDFrom)), qt.HasLen, 0, qt.Commentf("another recipient has none"))

	snoozed, changed := pending.Snooze(due.Add(12*time.Hour), f.clock.Now())
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, snoozed, pending.Revision()), qt.IsNil)
	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{snoozed, bare})
	c.Assert(f.updateReminder(s, snoozed, pending.Revision()), qt.ErrorIs, application.ErrRevisionConflict)

	// The task leaves the alertable state and comes back: the snoozed
	// occurrence is canceled with its end, and a new generation brings the
	// snooze back in a new occurrence.
	suspended, changed := snoozed.Suspend(f.clock.Now())
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, suspended, snoozed.Revision()), qt.IsNil)
	next := fixtureID(f, domain.OccurrenceIDFrom)
	resumed, changed := suspended.Resume(2, next, f.clock.Now())
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, resumed, suspended.Revision()), qt.IsNil)
	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{resumed, bare})
	c.Assert(resumed.Record().Current.Generation, qt.Equals, int64(2))

	occurrence := func(id domain.OccurrenceID) application.StoredOccurrence {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) (application.StoredOccurrence, error) {
			return tx.Occurrence(ctx, ws, id)
		})
	}
	first := pending.Record().Current.ID
	c.Assert(occurrence(first), qt.Equals, application.StoredOccurrence{
		Reminder: pending.ID(), Task: task.ID(), OccurrenceRecord: suspended.Record().Current,
	})
	c.Assert(occurrence(first).State, qt.Equals, domain.OccurrenceCanceled)
	c.Assert(occurrence(first).SnoozedUntil, qt.Equals, due.Add(12*time.Hour), qt.Commentf("a canceled snooze keeps its end"))
	c.Assert(occurrence(next), qt.Equals, application.StoredOccurrence{
		Reminder: pending.ID(), Task: task.ID(), OccurrenceRecord: resumed.Record().Current,
	})

	done, changed := resumed.Acknowledge(f.clock.Now())
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, done, resumed.Revision()), qt.IsNil)
	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{done, bare})
	c.Assert(done.Record().Current.AcknowledgedAt.IsZero(), qt.IsFalse)

	err := s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		_, err := tx.Occurrence(ctx, ws, fixtureID(f, domain.OccurrenceIDFrom))
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// TestCorruptReminderRows: a reminder or an occurrence whose row no longer
// spells a valid record reads as corrupt, naming the row, and never as
// invalid input.
func TestCorruptReminderRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, update string
		occurrence   bool
		msg          string
	}{
		{"a time that does not parse", `UPDATE reminders SET remind_at = 'soon'`, false, `read reminder [0-9a-f-]+: .*`},
		{
			"a record the domain refuses", `UPDATE reminder_occurrences SET generation = 7`, false,
			`(?s)read reminder [0-9a-f-]+: .*generation the reminder never had.*`,
		},
		{
			"an occurrence time that does not parse", `UPDATE reminder_occurrences SET due_at = 'soon'`, true,
			`read occurrence [0-9a-f-]+: .*`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			task := f.newTask(s, "Reminded")
			f.insert(s, task)
			m := f.reminder(s, task, time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC), nil)
			f.insertReminders(s, m)
			f.exec(tc.update)

			err := s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
				if tc.occurrence {
					_, err := tx.Occurrence(ctx, s.Info().Workspace, m.Record().Current.ID)
					return err
				}
				_, err := tx.Reminders(ctx, s.Info().Workspace, task.ID(), s.Info().Owner)
				return err
			})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// TestPassedRemindersPages reads the active reminders whose instant is at
// or before a time and which have no open occurrence, page by page in ID
// order, and leaves out every other reminder.
func TestPassedRemindersPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	by := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	past := by.Add(-time.Hour)
	tasks := []domain.Task{f.newTask(s, "First"), f.newTask(s, "Second")}
	for _, task := range tasks {
		f.insert(s, task)
	}
	none := func(r *domain.ReminderRecord) { r.Current = domain.OccurrenceRecord{} }
	closed := func(state domain.OccurrenceState) func(r *domain.ReminderRecord) {
		return func(r *domain.ReminderRecord) {
			r.Current.State = state
			if state == domain.OccurrenceAcknowledged {
				r.State, r.Current.AcknowledgedAt = domain.ReminderDone, past
			}
		}
	}
	var passed []domain.Reminder
	for _, task := range tasks {
		passed = append(passed,
			f.reminder(s, task, past, none),
			f.reminder(s, task, past, closed(domain.OccurrenceCanceled)),
			f.reminder(s, task, past, closed(domain.OccurrenceSuperseded)),
			f.reminder(s, task, by, none),
		)
	}
	others := []domain.Reminder{
		f.reminder(s, tasks[0], past, nil),
		f.reminder(s, tasks[0], past, func(r *domain.ReminderRecord) {
			r.Current.State, r.Current.SnoozedUntil = domain.OccurrenceSnoozed, by.Add(time.Hour)
		}),
		f.reminder(s, tasks[1], by.Add(time.Microsecond), none),
		f.reminder(s, tasks[1], past, closed(domain.OccurrenceAcknowledged)),
		f.reminder(s, tasks[1], past, func(r *domain.ReminderRecord) {
			r.State, r.Current = domain.ReminderDisabled, domain.OccurrenceRecord{}
		}),
		f.reminder(s, tasks[1], past, func(r *domain.ReminderRecord) {
			r.State, r.Current = domain.ReminderCanceled, domain.OccurrenceRecord{}
		}),
	}
	f.insertReminders(s, append(slices.Clone(passed), others...)...)
	slices.SortFunc(passed, func(a, b domain.Reminder) int { return strings.Compare(a.ID().String(), b.ID().String()) })

	page := func(after domain.ReminderID, limit int) []domain.Reminder {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Reminder, error) {
			return tx.PassedReminders(ctx, ws, by, after, limit)
		})
	}
	var (
		got   []domain.Reminder
		after domain.ReminderID
		pages int
	)
	for {
		p := page(after, 3)
		c.Assert(len(p) <= 3, qt.IsTrue)
		got = append(got, p...)
		pages++
		if len(p) < 3 {
			break
		}
		after = p[len(p)-1].ID()
	}
	sameReminders(c, got, passed)
	c.Assert(pages, qt.Equals, 3, qt.Commentf("8 reminders in pages of 3"))
	sameReminders(c, page(domain.ReminderID{}, 100), passed)
	c.Assert(page(passed[len(passed)-1].ID(), 100), qt.HasLen, 0)
	c.Assert(view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Reminder, error) {
		return tx.PassedReminders(ctx, ws, past.Add(-time.Microsecond), domain.ReminderID{}, 100)
	}), qt.HasLen, 0, qt.Commentf("nothing passed before the earliest instant"))
}

// TestCompleteRacesSnooze completes tasks while it snoozes them, through
// the service on a real store, every pair at once. Whatever order a pair
// commits in, the completion applies; the snooze applies only before it,
// and is then suspended with the task, or is refused after it because a
// completed task has nothing to snooze. No occurrence stays open and no
// change is lost: each reminder has the revisions of the changes that
// applied.
func TestCompleteRacesSnooze(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	until := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

	// Half of the tasks have a pending reminder for the snooze to move;
	// the other half have none, so the snooze adds one.
	const n = 16
	tasks := make([]domain.Task, n)
	for i := range n {
		tasks[i] = f.newTask(s, "Raced")
		f.insert(s, tasks[i])
		if i%2 == 0 {
			f.insertReminders(s, f.reminder(s, tasks[i], time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC), nil))
		}
	}
	start := make(chan struct{})
	completes, snoozes := make([]error, n), make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		complete := application.CompleteTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), ExpectedRevision: 1}
		snooze := application.SnoozeTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Until: until}
		wg.Go(func() {
			<-start
			_, completes[i] = svc.CompleteTask(bounded(t), owner, complete)
		})
		wg.Go(func() {
			<-start
			_, snoozes[i] = svc.SnoozeTask(bounded(t), owner, snooze)
		})
	}
	close(start)
	wg.Wait()

	var before, after int
	for i, task := range tasks {
		c.Assert(completes[i], qt.IsNil, qt.Commentf("task %d", i))
		stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, task.ID())
		})
		c.Assert([]any{stored.Status(), stored.Revision()}, qt.DeepEquals, []any{domain.StatusCompleted, domain.Revision(2)},
			qt.Commentf("task %d: a snooze leaves the task's revision", i))
		rs := remindersOf(c, s, task.ID(), domain.PrincipalID{})
		for _, m := range rs {
			c.Assert(m.Open(), qt.IsFalse, qt.Commentf("task %d: an occurrence of a completed task stays open", i))
			c.Assert(m.Record().Current.State, qt.Equals, domain.OccurrenceCanceled, qt.Commentf("task %d", i))
		}
		if snoozes[i] != nil {
			after++
			c.Assert(snoozes[i], qt.ErrorIs, domain.ErrInvalidTransition, qt.Commentf("task %d", i))
			c.Assert(snoozes[i], qt.ErrorMatches, `.*this one is completed`, qt.Commentf("task %d", i))
			if i%2 == 0 {
				c.Assert(rs, qt.HasLen, 1)
				c.Assert([]any{rs[0].Revision(), rs[0].Record().Current.SnoozedUntil.IsZero()}, qt.DeepEquals, []any{domain.Revision(2), true},
					qt.Commentf("task %d: canceled by the completion only", i))
			} else {
				c.Assert(rs, qt.HasLen, 0, qt.Commentf("task %d: a refused snooze adds nothing", i))
			}
			continue
		}
		before++
		c.Assert(rs, qt.HasLen, 1, qt.Commentf("task %d", i))
		// Moved (2) or added (1) by the snooze, then canceled by the
		// completion, which keeps the end of the snooze.
		want := domain.Revision(3)
		if i%2 == 1 {
			want = 2
			c.Assert(rs[0].Record().BySnooze, qt.IsTrue)
		}
		c.Assert(rs[0].Revision(), qt.Equals, want, qt.Commentf("task %d", i))
		c.Assert(rs[0].Record().Current.SnoozedUntil, qt.Equals, until, qt.Commentf("task %d", i))
	}
	c.Logf("%d snoozes committed before the completion, %d after it", before, after)
}
