package application_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) reminderID() domain.ReminderID {
	e.c.Helper()
	id, err := domain.ReminderIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

// remind adds a reminder of the task at the instant and returns it.
func (e *env) remind(id domain.TaskID, at time.Time) domain.Reminder {
	e.c.Helper()
	res, err := e.svc.CreateReminder(e.c.Context(), e.actor, application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: id, At: at})
	e.c.Assert(err, qt.IsNil)
	rs := entityOf(e.c, res).Reminders
	return rs[len(rs)-1]
}

func (e *env) reschedule(id domain.TaskID, reminder domain.ReminderID, at time.Time) (application.MutationResult, error) {
	return e.svc.UpdateReminder(e.c.Context(), e.actor, application.UpdateReminder{
		Workspace: e.ws, Key: e.key(), ID: id, Reminder: reminder, At: at,
	})
}

func (e *env) unremind(id domain.TaskID, reminder domain.ReminderID) (application.MutationResult, error) {
	return e.svc.DeleteReminder(e.c.Context(), e.actor, application.DeleteReminder{Workspace: e.ws, Key: e.key(), ID: id, Reminder: reminder})
}

// storedOccurrence returns the occurrence as the store holds it.
func (e *env) storedOccurrence(id domain.OccurrenceID) application.StoredOccurrence {
	e.c.Helper()
	o, ok := e.store.snapshot().occurrences[id]
	e.c.Assert(ok, qt.IsTrue)
	return o
}

func TestCreateReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Call the dentist").Task()
	at := e.now().Add(26 * time.Hour)
	changes := len(e.store.snapshot().changes)
	chosen := e.reminderID()

	cmd := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: chosen, At: at}
	res, err := e.svc.CreateReminder(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	got := entityOf(c, res)
	c.Assert(got.Task, qt.Equals, task, qt.Commentf("a reminder never changes the task"))
	c.Assert(got.Reminders, qt.HasLen, 1)
	m := got.Reminders[0].Record()
	c.Assert([]any{m.ID == chosen, m.BySnooze, m.At, m.Recipient == e.actor.Principal, m.Current.State, m.Current.DueAt}, qt.DeepEquals,
		[]any{true, false, at, true, domain.OccurrencePending, at})
	c.Assert(got.SnoozedUntil(e.now()).IsZero(), qt.IsTrue, qt.Commentf("a reminder is not a snooze"))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
		{Kind: application.KindTask, ID: task.ID().String(), Revision: 1},
		{Kind: application.KindReminder, ID: chosen.String(), Revision: 1},
	})
	c.Assert(e.changesSince(changes), qt.CmpEquals(cmpDomain), []application.ChangeRecord{
		{
			Workspace: e.ws, Kind: application.KindReminder, ID: chosen.String(), Revision: 1, Op: application.ChangeChanged,
			Seq: res.CommitSeq, CommittedAt: m.CreatedAt,
		},
		{
			Workspace: e.ws, Kind: application.KindTask, ID: task.ID().String(), Revision: 1, Op: application.ChangeDerived,
			Seq: res.CommitSeq, Ordinal: 1, CommittedAt: m.CreatedAt,
		},
	}, qt.Commentf("the reminders the task shows changed"))
	audit := e.lastAudit()
	c.Assert([]any{audit.CommandType, audit.Outcome}, qt.DeepEquals, []any{application.CommandCreateReminder, application.OutcomeApplied})

	again, err := e.svc.CreateReminder(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{again.Replayed, again.Outcome, len(entityOf(c, again).Reminders)}, qt.DeepEquals,
		[]any{true, application.OutcomeApplied, 1})
	moved := cmd
	moved.At = at.Add(time.Hour)
	_, err = e.svc.CreateReminder(t.Context(), e.actor, moved)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("the key names another instant"))
	taken := application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: chosen, At: at.Add(time.Hour)}
	_, err = e.svc.CreateReminder(t.Context(), e.actor, taken)
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)

	// The same instant twice is two reminders: the person asked twice.
	c.Assert(e.remind(task.ID(), at).ID(), qt.Not(qt.Equals), chosen)
	c.Assert(e.reminders(task.ID()), qt.HasLen, 2)
}

func TestCreateReminderRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	open := e.create("Open").Task()
	done := e.create("Done").Task()
	_, err := e.transition(done.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	gone := e.create("Gone").Task()
	_, err = e.transition(gone.ID(), 1, domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	ahead := e.now().Add(time.Hour)

	for _, tc := range []struct {
		name   string
		cmd    application.CreateReminder
		field  string
		reason string
	}{
		{"no time", application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: open.ID()}, "remind_at", domain.ReasonRequired},
		{
			"past",
			application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: open.ID(), At: e.now().Add(-time.Minute)},
			"remind_at", domain.ReasonInvalidValue,
		},
		{
			"completed",
			application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: done.ID(), At: ahead},
			"id", domain.ReasonInvalidTransition,
		},
		{"deleted", application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: gone.ID(), At: ahead}, "id", domain.ReasonDeleted},
		{"no key", application.CreateReminder{Workspace: e.ws, ID: open.ID(), At: ahead}, "idempotency_key", domain.ReasonRequired},
		{"no task", application.CreateReminder{Workspace: e.ws, Key: e.key(), At: ahead}, "id", domain.ReasonRequired},
	} {
		_, err = e.svc.CreateReminder(t.Context(), e.actor, tc.cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		assertFieldError(c, err, tc.field, tc.reason)
	}
	c.Assert(e.store.snapshot().reminders, qt.HasLen, 0, qt.Commentf("a refused command stores nothing"))

	// The cap counts live reminders, a snooze's included, and done ones
	// make room again.
	first := e.remind(open.ID(), ahead)
	for i := range domain.MaxReminders - 2 {
		e.remind(open.ID(), ahead.Add(time.Duration(i+1)*time.Hour))
	}
	e.mustSnooze(open.ID(), e.now().Add(time.Minute))
	_, err = e.svc.CreateReminder(t.Context(), e.actor, application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: open.ID(), At: ahead})
	c.Assert(err, qt.ErrorMatches, "id: a task has at most 10 reminders, and this one has them all")
	_, err = e.unremind(open.ID(), first.ID())
	c.Assert(err, qt.IsNil)
	e.remind(open.ID(), ahead)
}

// TestUpdateReminder moves a reminder: a new generation with a new
// occurrence replaces the old one, whose notification is then stale for
// Snooze and for an acknowledgement, while its Complete still completes
// the task, since the person means the same active task
// (docs/data-model.md §7).
func TestUpdateReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Move me").Task()
	at := e.now().Add(time.Hour)
	m := e.remind(task.ID(), at)
	old := alertOf(m)
	later := at.Add(24 * time.Hour)

	res, err := e.reschedule(task.ID(), m.ID(), later)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	got := entityOf(c, res)
	c.Assert(got.Task, qt.Equals, task)
	c.Assert(got.Reminders, qt.HasLen, 1)
	r := got.Reminders[0].Record()
	c.Assert([]any{r.At, r.Generation, r.Revision, r.Current.Generation, r.Current.DueAt, r.Current.State}, qt.DeepEquals,
		[]any{later, int64(2), domain.Revision(2), int64(2), later, domain.OccurrencePending})
	c.Assert(r.Current.ID, qt.Not(qt.Equals), old.Occurrence)
	c.Assert(e.storedOccurrence(old.Occurrence).State, qt.Equals, domain.OccurrenceSuperseded)
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
		{Kind: application.KindTask, ID: task.ID().String(), Revision: 1},
		{Kind: application.KindReminder, ID: m.ID().String(), Revision: 2},
	})

	same, err := e.reschedule(task.ID(), m.ID(), later)
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.reminders(task.ID())[0].Record().Generation, qt.Equals, int64(2), qt.Commentf("a no-op starts no generation"))

	// The old banner: its Snooze and its acknowledgement are stale and
	// leave the new alert alone; a wrong generation is refused first.
	snooze := application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: later.Add(time.Hour), Alert: old}
	stale, err := e.svc.SnoozeTask(t.Context(), e.actor, snooze)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{stale.Outcome, stale.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "superseded"})
	ack := application.AcknowledgeReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: old}
	stale, err = e.svc.AcknowledgeReminder(t.Context(), e.actor, ack)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{stale.Outcome, stale.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "superseded"})
	c.Assert(e.reminders(task.ID())[0].Record().Current.State, qt.Equals, domain.OccurrencePending)
	wrong := application.Alert{Occurrence: old.Occurrence, Generation: 2}
	_, err = e.svc.SnoozeTask(t.Context(), e.actor, application.SnoozeTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: later.Add(time.Hour), Alert: wrong,
	})
	assertFieldError(c, err, "generation", domain.ReasonInvalidValue)

	done, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: old})
	c.Assert(err, qt.IsNil)
	c.Assert([]any{done.Outcome, done.Task().Status()}, qt.DeepEquals, []any{application.OutcomeApplied, domain.StatusCompleted})

	// A completed task keeps the reminder; a new time waits for a reopen
	// and then alerts once, in a generation of its own.
	res, err = e.reschedule(task.ID(), m.ID(), later.Add(time.Hour))
	c.Assert(err, qt.IsNil)
	waiting := entityOf(c, res).Reminders[0]
	c.Assert([]any{waiting.Open(), waiting.Record().Generation, waiting.Record().At}, qt.DeepEquals,
		[]any{false, int64(3), later.Add(time.Hour)})
	res, err = e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil)
	back := entityOf(c, res).Reminders[0].Record()
	c.Assert([]any{back.Generation, back.Current.State, back.Current.DueAt, back.Current.ActivationSeq}, qt.DeepEquals,
		[]any{int64(4), domain.OccurrencePending, later.Add(time.Hour), int64(2)})
}

// TestUpdateReminderEndsItsSnooze: a new time replaces a snooze, and an
// acknowledged reminder alerts again at it.
func TestUpdateReminderEndsItsSnooze(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Snoozed, then moved").Task()
	at := e.now().Add(time.Hour)
	m := e.remind(task.ID(), at)
	snoozed := e.mustSnooze(task.ID(), at.Add(2*time.Hour))
	c.Assert(snoozed[0].Record().Current.State, qt.Equals, domain.OccurrenceSnoozed)

	res, err := e.reschedule(task.ID(), m.ID(), at.Add(time.Hour))
	c.Assert(err, qt.IsNil)
	got := entityOf(c, res)
	c.Assert(got.SnoozedUntil(e.now()).IsZero(), qt.IsTrue)
	c.Assert(got.Reminders[0].Record().Current.DueAt, qt.Equals, at.Add(time.Hour))

	e.clock.advance(2 * time.Hour)
	_, err = e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(got.Reminders[0]),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.reminders(task.ID()), qt.HasLen, 0, qt.Commentf("a done reminder is not shown"))
	res, err = e.reschedule(task.ID(), m.ID(), at.Add(3*time.Hour))
	c.Assert(err, qt.IsNil)
	revived := entityOf(c, res).Reminders
	c.Assert(revived, qt.HasLen, 1)
	c.Assert([]any{revived[0].ID() == m.ID(), revived[0].Record().State, revived[0].Open()}, qt.DeepEquals,
		[]any{true, domain.ReminderActive, true})
}

func TestUpdateAndDeleteReminderRefuse(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Mine").Task()
	other := e.create("Other").Task()
	at := e.now().Add(time.Hour)
	m := e.remind(task.ID(), at)

	_, err := e.reschedule(other.ID(), m.ID(), at.Add(time.Hour))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("the reminder is another task's"))
	_, err = e.unremind(other.ID(), m.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.reschedule(task.ID(), e.reminderID(), at.Add(time.Hour))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.reschedule(task.ID(), m.ID(), e.now().Add(-time.Second))
	assertFieldError(c, err, "remind_at", domain.ReasonInvalidValue)
	_, err = e.reschedule(task.ID(), domain.ReminderID{}, at)
	assertFieldError(c, err, "reminder_id", domain.ReasonRequired)
	noTime := application.UpdateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: m.ID()}
	_, err = e.svc.UpdateReminder(t.Context(), e.actor, noTime)
	assertFieldError(c, err, "remind_at", domain.ReasonRequired)
	_, err = e.unremind(task.ID(), domain.ReminderID{})
	assertFieldError(c, err, "reminder_id", domain.ReasonRequired)
	c.Assert(e.reminders(task.ID()), qt.CmpEquals(cmpDomain), []domain.Reminder{m}, qt.Commentf("nothing changed"))

	_, err = e.unremind(task.ID(), m.ID())
	c.Assert(err, qt.IsNil)
	_, err = e.reschedule(task.ID(), m.ID(), at.Add(time.Hour))
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
}

// TestDeleteReminder removes a reminder: no task shows it, its
// notification's actions are stale, and the task's later return brings
// nothing back.
func TestDeleteReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Forget it").Task()
	m := e.remind(task.ID(), e.now().Add(time.Hour))
	keep := e.remind(task.ID(), e.now().Add(2*time.Hour))

	res, err := e.unremind(task.ID(), m.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(entityOf(c, res).Reminders, qt.CmpEquals(cmpDomain), []domain.Reminder{keep})
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
		{Kind: application.KindTask, ID: task.ID().String(), Revision: 1},
		{Kind: application.KindReminder, ID: m.ID().String(), Revision: 2},
	})
	stored := e.store.snapshot().reminders[m.ID()].Record()
	c.Assert([]any{stored.State, stored.Current.State}, qt.DeepEquals, []any{domain.ReminderCanceled, domain.OccurrenceCanceled})

	again, err := e.unremind(task.ID(), m.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeUnchanged)

	stale, err := e.svc.SnoozeTask(t.Context(), e.actor, application.SnoozeTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: e.now().Add(3 * time.Hour), Alert: alertOf(m),
	})
	c.Assert(err, qt.IsNil)
	c.Assert([]any{stale.Outcome, stale.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "canceled"})

	_, err = e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	res, err = e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil)
	back := entityOf(c, res).Reminders
	c.Assert(back, qt.HasLen, 1)
	c.Assert(back[0].ID(), qt.Equals, keep.ID(), qt.Commentf("only the kept reminder returns"))
	c.Assert(e.store.snapshot().reminders[m.ID()].Record().State, qt.Equals, domain.ReminderCanceled)

	// Removing works on a task in any state: here a completed one.
	_, err = e.transition(task.ID(), 3, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	res, err = e.unremind(task.ID(), keep.ID())
	c.Assert(err, qt.IsNil)
	c.Assert([]any{res.Outcome, len(entityOf(c, res).Reminders)}, qt.DeepEquals, []any{application.OutcomeApplied, 0})
}

// TestPlanningNeedsTheWriteScope: an MCP client needs the write scope to
// plan a reminder, as for a snooze.
func TestPlanningNeedsTheWriteScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	task := e.create("Scoped").Task()
	m := e.remind(task.ID(), e.now().Add(time.Hour))
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	at := e.now().Add(2 * time.Hour)

	_, err := e.svc.CreateReminder(t.Context(), reader, application.CreateReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), At: at})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.UpdateReminder(t.Context(), reader, application.UpdateReminder{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: m.ID(), At: at,
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	remove := application.DeleteReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Reminder: m.ID()}
	_, err = e.svc.DeleteReminder(t.Context(), reader, remove)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(e.reminders(task.ID()), qt.CmpEquals(cmpDomain), []domain.Reminder{m})
}
