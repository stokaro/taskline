package sqlite_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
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
// its ID with the state it closed in. A done reminder leaves the task's
// list and stays readable by its ID.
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

	done, changed := resumed.Acknowledge(resumed.Record().Current.Effective())
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, done, resumed.Revision()), qt.IsNil)
	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{bare})
	sameReminders(c, remindersOf(c, s, task.ID(), domain.PrincipalID{}), []domain.Reminder{bare})
	c.Assert(done.Record().Current.AcknowledgedAt.IsZero(), qt.IsFalse)
	reminder := func(id domain.ReminderID) (domain.Reminder, error) {
		var m domain.Reminder
		err := s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
			var err error
			m, err = tx.Reminder(ctx, ws, id)
			return err
		})
		return m, err
	}
	got, err := reminder(done.ID())
	c.Assert(err, qt.IsNil)
	sameReminders(c, []domain.Reminder{got}, []domain.Reminder{done})
	_, err = reminder(fixtureID(f, domain.ReminderIDFrom))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		_, oerr := tx.Occurrence(ctx, ws, fixtureID(f, domain.OccurrenceIDFrom))
		return oerr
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
	for pages < len(passed) {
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

// heldStore holds the write transaction of the first command open until
// a second command asks for its own, so the two overlap and the first
// commits first, whatever the scheduler does.
type heldStore struct {
	*sqlite.Store
	calls  atomic.Int32
	held   chan struct{} // closed once the first command's transaction did its work
	second chan struct{} // closed once the second command asks for a transaction
}

func newHeldStore(s *sqlite.Store) *heldStore {
	return &heldStore{Store: s, held: make(chan struct{}), second: make(chan struct{})}
}

func (h *heldStore) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	switch h.calls.Add(1) {
	case 1:
		return h.Store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
			err := fn(ctx, tx)
			close(h.held)
			<-h.second
			return err
		})
	case 2:
		close(h.second)
	}
	return h.Store.Update(ctx, fn)
}

// TestCompleteAndSnoozeInEitherOrder forces each order of a completion
// and a snooze of the same task that overlap on a real store. A snooze
// that commits first applies, moving the pending reminder or adding one,
// and the completion then suspends it, keeping the end of the snooze for
// a reopen. A snooze that commits after the completion is refused, since
// a completed task has nothing to snooze, and leaves the reminders as the
// completion left them.
func TestCompleteAndSnoozeInEitherOrder(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                 string
		snoozeFirst, pending bool
	}{
		{"snooze first, moving a reminder", true, true},
		{"snooze first, adding a reminder", true, false},
		{"complete first, with a reminder", false, true},
		{"complete first, without one", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			h := newHeldStore(s)
			svc := application.New(application.Config{
				Store: h, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Zones: tz.Database{},
			})
			owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
			ws := s.Info().Workspace
			task := f.newTask(s, "Raced")
			f.insert(s, task)
			if tc.pending {
				f.insertReminders(s, f.reminder(s, task, time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC), nil))
			}
			complete := func() error {
				_, err := svc.CompleteTask(bounded(t), owner, application.CompleteTask{Workspace: ws, Key: f.key(), ID: task.ID(), ExpectedRevision: 1})
				return err
			}
			snooze := func() error {
				_, err := svc.SnoozeTask(bounded(t), owner, application.SnoozeTask{Workspace: ws, Key: f.key(), ID: task.ID(), Until: until})
				return err
			}
			first, second := complete, snooze
			if tc.snoozeFirst {
				first, second = snooze, complete
			}
			done := make(chan error, 1)
			go func() { done <- first() }()
			<-h.held
			secondErr := second()
			c.Assert(<-done, qt.IsNil)

			stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
				return tx.Task(ctx, ws, task.ID())
			})
			c.Assert([]any{stored.Status(), stored.Revision()}, qt.DeepEquals, []any{domain.StatusCompleted, domain.Revision(2)},
				qt.Commentf("a snooze leaves the task's revision"))
			rs := remindersOf(c, s, task.ID(), domain.PrincipalID{})
			for _, m := range rs {
				c.Assert([]any{m.Open(), m.Record().Current.State}, qt.DeepEquals, []any{false, domain.OccurrenceCanceled},
					qt.Commentf("no occurrence of a completed task stays open"))
			}
			if !tc.snoozeFirst {
				c.Assert(secondErr, qt.ErrorIs, domain.ErrInvalidTransition)
				c.Assert(secondErr, qt.ErrorMatches, `.*this one is completed`)
				if !tc.pending {
					c.Assert(rs, qt.HasLen, 0, qt.Commentf("a refused snooze adds nothing"))
					return
				}
				c.Assert(rs, qt.HasLen, 1)
				c.Assert([]any{rs[0].Revision(), rs[0].Record().Current.SnoozedUntil.IsZero()}, qt.DeepEquals,
					[]any{domain.Revision(2), true}, qt.Commentf("canceled by the completion only"))
				return
			}
			c.Assert(secondErr, qt.IsNil)
			c.Assert(rs, qt.HasLen, 1)
			// Moved (2) or added (1) by the snooze, then canceled by the
			// completion, which keeps the end of the snooze.
			want := []any{domain.Revision(3), false, until}
			if !tc.pending {
				want = []any{domain.Revision(2), true, until}
			}
			r := rs[0].Record()
			c.Assert([]any{r.Revision, r.BySnooze, r.Current.SnoozedUntil}, qt.DeepEquals, want)
		})
	}
}

// TestCompleteRacesSnooze completes tasks while it snoozes them, through
// the service on a real store, every pair at once, and leaves the order
// to the scheduler; TestCompleteAndSnoozeInEitherOrder forces each one.
// Whatever order a pair commits in, the completion applies; the snooze
// applies only before it, and is then suspended with the task, or is
// refused after it because a completed task has nothing to snooze. No
// occurrence stays open and no change is lost: each reminder has the
// revisions of the changes that applied.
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

// TestUpgradeFromSchema9ToReminders upgrades a store with a task that
// schema 9 holds, written with its columns. The task has no reminders, so
// it shows none and no snooze; a snooze after the upgrade adds the first
// one, snoozed until the time given, and leaves the task's revision.
func TestUpgradeFromSchema9ToReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:9]
	v9, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v9.Info()
	c.Assert(v9.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 9)

	ws, owner, at := info.Workspace.String(), info.Owner.String(), "2026-11-26T08:00:00.000000Z"
	id := f.taskID()
	_, err = foreignKeys(c, f).ExecContext(bounded(t), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency,
		created_at, created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment)
		VALUES (?, ?, 1, 'Old', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'V', 'inherited')`, ws, id.String(), at, owner, at, owner)
	c.Assert(err, qt.IsNil)

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	svc := f.service(upgraded)
	actor := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	got, err := svc.GetTask(bounded(t), actor, application.GetTask{Workspace: info.Workspace, ID: id})
	c.Assert(err, qt.IsNil)
	c.Assert([]any{got.Reminders, got.SnoozedUntil(f.clock.Now()).IsZero()}, qt.DeepEquals, []any{[]domain.Reminder(nil), true})

	until := f.clock.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	res, err := svc.SnoozeTask(bounded(t), actor, application.SnoozeTask{Workspace: info.Workspace, Key: f.key(), ID: id, Until: until})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	snoozed, ok := res.Entity.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert([]any{snoozed.Task.Revision(), len(snoozed.Reminders), snoozed.SnoozedUntil(f.clock.Now())}, qt.DeepEquals,
		[]any{domain.Revision(1), 1, until})
	c.Assert(remindersOf(c, upgraded, id, info.Owner), qt.HasLen, 1)
}

// TestTheFeedCarriesReminderChanges snoozes a task on a real store and
// reads the change feed back: the snooze's commit holds the reminder it
// added and the task's derived change, and the feed reads both.
func TestTheFeedCarriesReminderChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	created := createTasks(c, f, s, 1)
	owner := application.Actor{Principal: s.Info().Owner}
	page := pageOf(c, f, s, "", 0)
	task := page.Changes[0].ID
	id, err := domain.ParseTaskID(task)
	c.Assert(err, qt.IsNil)
	res, err := f.service(s).SnoozeTask(bounded(t), owner, application.SnoozeTask{
		Workspace: s.Info().Workspace, Key: f.key(), ID: id, Until: f.clock.Now().Add(time.Hour),
	})
	c.Assert(err, qt.IsNil)

	page = pageOf(c, f, s, page.Epoch, created)
	var got []any
	for _, r := range page.Changes {
		got = append(got, []any{r.Seq, r.Kind, r.Op})
	}
	c.Assert(got, qt.DeepEquals, []any{
		[]any{res.CommitSeq, application.KindReminder, application.ChangeChanged},
		[]any{res.CommitSeq, application.KindTask, application.ChangeDerived},
	})
	c.Assert(page.Changes[1].ID, qt.Equals, task)
}
