package application_test

import (
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) snooze(id domain.TaskID, until time.Time) (application.MutationResult, error) {
	return e.svc.SnoozeTask(e.c.Context(), e.actor, application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: id, Until: until})
}

// mustSnooze snoozes the task and returns the reminders it then has.
func (e *env) mustSnooze(id domain.TaskID, until time.Time) []domain.Reminder {
	e.c.Helper()
	res, err := e.snooze(id, until)
	e.c.Assert(err, qt.IsNil)
	return entityOf(e.c, res).Reminders
}

// entityOf returns the task that a command result carries.
func entityOf(c *qt.C, res application.MutationResult) application.TaskEntity {
	c.Helper()
	e, ok := res.Entity.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return e
}

// reminders returns the caller's reminders of the task as GetTask shows
// them.
func (e *env) reminders(id domain.TaskID) []domain.Reminder {
	e.c.Helper()
	got, err := e.svc.GetTask(e.c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: id})
	e.c.Assert(err, qt.IsNil)
	return got.Reminders
}

// alertOf names the current occurrence of the reminder.
func alertOf(m domain.Reminder) application.Alert {
	o := m.Record().Current
	return application.Alert{Occurrence: o.ID, Generation: o.Generation}
}

func (e *env) now() time.Time { return domain.Instant(e.clock.Now()) }

func TestSnoozeTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Snooze me").Task()
	until := e.now().Add(time.Hour)
	changes := len(e.store.snapshot().changes)

	cmd := application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: until}
	res, err := e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	got := entityOf(c, res)
	c.Assert(got.Task, qt.Equals, task, qt.Commentf("a snooze never changes the task"))
	c.Assert(got.Reminders, qt.HasLen, 1)
	m := got.Reminders[0].Record()
	c.Assert([]any{m.BySnooze, m.At, m.Recipient == e.actor.Principal, m.Current.State, got.SnoozedUntil(e.now())}, qt.DeepEquals,
		[]any{true, until, true, domain.OccurrenceSnoozed, until})
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
		{Kind: application.KindTask, ID: task.ID().String(), Revision: 1},
		{Kind: application.KindReminder, ID: m.ID.String(), Revision: 1},
	})
	c.Assert(e.changesSince(changes), qt.CmpEquals(cmpDomain), []application.ChangeRecord{
		{
			Workspace: e.ws, Kind: application.KindReminder, ID: m.ID.String(), Revision: 1, Op: application.ChangeChanged,
			Seq: res.CommitSeq, CommittedAt: m.CreatedAt,
		},
		{
			Workspace: e.ws, Kind: application.KindTask, ID: task.ID().String(), Revision: 1, Op: application.ChangeDerived,
			Seq: res.CommitSeq, Ordinal: 1, CommittedAt: m.CreatedAt,
		},
	}, qt.Commentf("the task's derived snoozed_until changed"))
	audit := e.lastAudit()
	c.Assert([]any{audit.CommandType, audit.Outcome, audit.Reason}, qt.DeepEquals,
		[]any{application.CommandSnoozeTask, application.OutcomeApplied, application.AuditReason("")})

	again, err := e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{again.Replayed, again.Outcome}, qt.DeepEquals, []any{true, application.OutcomeApplied})

	same, err := e.snooze(task.ID(), until)
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged, qt.Commentf("an alert at the target already exists"))

	later := until.Add(time.Hour)
	rs := e.mustSnooze(task.ID(), later)
	c.Assert(rs, qt.HasLen, 1, qt.Commentf("the snooze moves the reminder it made"))
	c.Assert([]any{rs[0].Revision(), rs[0].Record().Current.SnoozedUntil}, qt.DeepEquals, []any{domain.Revision(2), later})

	sooner := e.mustSnooze(task.ID(), until)
	c.Assert(sooner, qt.HasLen, 2, qt.Commentf("nothing moves earlier, so a one-off reminder at the target is made"))
	c.Assert(application.TaskEntity{Task: task, Reminders: sooner}.SnoozedUntil(e.now()), qt.Equals, until)
	c.Assert(application.TaskEntity{Task: task, Reminders: sooner}.SnoozedUntil(until), qt.Equals, later,
		qt.Commentf("only a snooze that ends after now counts"))
	c.Assert(e.reminders(task.ID()), qt.CmpEquals(cmpDomain), sooner)
}

func TestSnoozeTaskRefuses(t *testing.T) {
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

	for _, tc := range []struct {
		name   string
		cmd    application.SnoozeTask
		field  string
		reason string
	}{
		{"no until", application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: open.ID()}, "until", domain.ReasonRequired},
		{
			"past",
			application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: open.ID(), Until: e.now().Add(-time.Minute)},
			"until", domain.ReasonInvalidValue,
		},
		{
			"completed",
			application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: done.ID(), Until: e.now().Add(time.Hour)},
			"id", domain.ReasonInvalidTransition,
		},
		{
			"deleted",
			application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: gone.ID(), Until: e.now().Add(time.Hour)},
			"id", domain.ReasonDeleted,
		},
		{"half an alert", application.SnoozeTask{
			Workspace: e.ws, Key: e.key(), ID: open.ID(), Until: e.now().Add(time.Hour), Alert: application.Alert{Generation: 1},
		}, "occurrence_id", domain.ReasonRequired},
		{
			"no key",
			application.SnoozeTask{Workspace: e.ws, ID: open.ID(), Until: e.now().Add(time.Hour)},
			"idempotency_key", domain.ReasonRequired,
		},
	} {
		_, err = e.svc.SnoozeTask(t.Context(), e.actor, tc.cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		assertFieldError(c, err, tc.field, tc.reason)
	}

	base := e.now().Add(24 * time.Hour)
	for i := range domain.MaxReminders {
		e.mustSnooze(open.ID(), base.Add(-time.Duration(i)*time.Hour))
	}
	_, err = e.snooze(open.ID(), e.now().Add(time.Minute))
	c.Assert(err, qt.ErrorMatches, "id: a task has at most 10 reminders, and this one has them all")
}

func TestEndSnooze(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Snoozed").Task()
	m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]

	res, err := e.svc.EndSnooze(t.Context(), e.actor, application.EndSnooze{Workspace: e.ws, Key: e.key(), ID: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	got := entityOf(c, res)
	c.Assert([]any{got.Reminders, got.SnoozedUntil(e.now()).IsZero(), got.Task.Revision()}, qt.DeepEquals,
		[]any{[]domain.Reminder(nil), true, domain.Revision(1)}, qt.Commentf("a task shows only its live reminders"))
	c.Assert(e.store.snapshot().reminders[m.ID()].Record().State, qt.Equals, domain.ReminderCanceled)

	res, err = e.svc.EndSnooze(t.Context(), e.actor, application.EndSnooze{Workspace: e.ws, Key: e.key(), ID: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.lastAudit().Reason, qt.Equals, application.ReasonUnchanged)
}

// TestRemindersFollowTheTask: leaving the alertable state cancels the
// open occurrence in the same commit, and coming back brings the snooze
// back in a new generation, while the reminder keeps its own revision.
func TestRemindersFollowTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		out, back domain.Transition
	}{
		{"complete and reopen", domain.Transition{Action: domain.ActionComplete}, domain.Transition{Action: domain.ActionReopen}},
		{"cancel and reopen", domain.Transition{Action: domain.ActionCancel}, domain.Transition{Action: domain.ActionReopen}},
		{"archive and unarchive", domain.Transition{Action: domain.ActionArchive}, domain.Transition{Action: domain.ActionUnarchive}},
		{"delete and restore", domain.Transition{Action: domain.ActionDelete}, domain.Transition{Action: domain.ActionRestore}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)
			task := e.create("Follow").Task()
			until := e.now().Add(time.Hour)
			m := e.mustSnooze(task.ID(), until)[0]

			res, err := e.transition(task.ID(), 1, tc.out)
			c.Assert(err, qt.IsNil)
			c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
				{Kind: application.KindTask, ID: task.ID().String(), Revision: 2},
				{Kind: application.KindReminder, ID: m.ID().String(), Revision: 2},
			})
			off := entityOf(c, res).Reminders[0]
			c.Assert([]any{off.Record().State, off.Record().Current.State, off.Open()}, qt.DeepEquals,
				[]any{domain.ReminderActive, domain.OccurrenceCanceled, false})

			res, err = e.transition(task.ID(), 2, tc.back)
			c.Assert(err, qt.IsNil)
			on := entityOf(c, res).Reminders[0].Record()
			c.Assert([]any{on.Generation, on.Revision, on.Current.State, on.Current.SnoozedUntil}, qt.DeepEquals,
				[]any{int64(2), domain.Revision(3), domain.OccurrenceSnoozed, until})
			c.Assert(on.Current.ID, qt.Not(qt.Equals), m.Record().Current.ID, qt.Commentf("a new generation has a new occurrence"))
			c.Assert(on.Current.ActivationSeq, qt.Equals, entityOf(c, res).Task.ActivationSeq())
		})
	}
}

// TestAStatusChangeKeepsTheReminders: a move between two active statuses
// keeps the task alertable, so its reminders stay as they are.
func TestAStatusChangeKeepsTheReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Busy").Task()
	m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]
	res, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusInProgress})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Affected, qt.HasLen, 1)
	c.Assert(entityOf(c, res).Reminders, qt.CmpEquals(cmpDomain), []domain.Reminder{m})
}

func TestAcknowledgeReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Seen").Task()
	until := e.now().Add(time.Hour)
	m := e.mustSnooze(task.ID(), until)[0]

	// Before the snooze ends there is no alert to see: an acknowledgement
	// from a banner of before the snooze is stale and leaves the snooze.
	early, err := e.svc.AcknowledgeReminder(t.Context(), e.actor,
		application.AcknowledgeReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(m)})
	c.Assert(err, qt.IsNil)
	c.Assert([]any{early.Outcome, early.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "snoozed"})
	c.Assert(e.reminders(task.ID()), qt.CmpEquals(cmpDomain), []domain.Reminder{m})
	e.clock.advance(time.Hour)

	ack := application.AcknowledgeReminder{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(m)}
	res, err := e.svc.AcknowledgeReminder(t.Context(), e.actor, ack)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(entityOf(c, res).Reminders, qt.HasLen, 0)
	r := e.store.snapshot().reminders[m.ID()].Record()
	c.Assert([]any{r.State, r.Current.State}, qt.DeepEquals, []any{domain.ReminderDone, domain.OccurrenceAcknowledged})

	ack.Key = e.key()
	res, err = e.svc.AcknowledgeReminder(t.Context(), e.actor, ack)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{res.Outcome, res.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "acknowledged"},
		qt.Commentf("the action on a done reminder, which the task no longer shows, is stale"))

	_, err = e.svc.AcknowledgeReminder(t.Context(), e.actor,
		application.AcknowledgeReminder{Workspace: e.ws, Key: e.key(), ID: task.ID()})
	assertFieldError(c, err, "occurrence_id", domain.ReasonRequired)
}

// TestStaleNotificationActions: an action from a banner of an occurrence
// that a later change closed returns stale_action with the state, changes
// nothing, is audited as such and replays the same way.
func TestStaleNotificationActions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Stale").Task()
	m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]
	_, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	before := e.store.snapshot()

	cmd := application.SnoozeTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: e.now().Add(2 * time.Hour), Alert: alertOf(m)}
	res, err := e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{res.Outcome, res.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "canceled"})
	after := e.store.snapshot()
	c.Assert(after.reminders, qt.CmpEquals(cmpDomain), before.reminders)
	c.Assert(after.changes, qt.HasLen, len(before.changes))
	audit := e.lastAudit()
	c.Assert([]any{audit.Outcome, audit.Reason}, qt.DeepEquals, []any{application.OutcomeUnchanged, application.ReasonStaleAction})
	c.Assert(application.CheckAuditRecord(audit), qt.IsNil)

	replay, err := e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{replay.Replayed, replay.Outcome, replay.Stale}, qt.DeepEquals, []any{true, application.OutcomeStaleAction, "canceled"})

	other := e.create("Other").Task()
	cmd.Key, cmd.ID = e.key(), other.ID()
	_, err = e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("an occurrence of another task"))

	cmd.ID, cmd.Alert.Generation = task.ID(), 2
	_, err = e.svc.SnoozeTask(t.Context(), e.actor, cmd)
	assertFieldError(c, err, "generation", domain.ReasonInvalidValue)
}

// TestCompleteFromANotification: Complete from a banner needs no revision;
// it is stale once the task was completed, or reopened after the banner's
// occurrence was made.
func TestCompleteFromANotification(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Banner").Task()
	m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]
	complete := func(alert application.Alert) application.MutationResult {
		c.Helper()
		res, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alert})
		c.Assert(err, qt.IsNil)
		return res
	}

	wrong := alertOf(m)
	wrong.Generation += 7
	_, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: wrong})
	assertFieldError(c, err, "generation", domain.ReasonInvalidValue)
	c.Assert(e.store.snapshot().tasks[task.ID()].Record().Status, qt.Equals, domain.StatusOpen,
		qt.Commentf("an alert of a generation the occurrence never had completes nothing"))

	res := complete(alertOf(m))
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.Task().Record().Status, qt.Equals, domain.StatusCompleted)
	c.Assert(res.Affected, qt.HasLen, 2, qt.Commentf("the reminder is suspended in the same commit"))

	res = complete(alertOf(m))
	c.Assert([]any{res.Outcome, res.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "completed"})

	_, err = e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil)
	res = complete(alertOf(m))
	c.Assert([]any{res.Outcome, res.Stale}, qt.DeepEquals, []any{application.OutcomeStaleAction, "open"},
		qt.Commentf("an old banner cannot undo a later reopen"))

	fresh := e.reminders(task.ID())[0]
	res = complete(alertOf(fresh))
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)

	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 4, Alert: alertOf(fresh),
	})
	assertFieldError(c, err, "expected_revision", domain.ReasonInvalidValue)
}

// TestReconcileReminders: a reminder whose time passed while its task was
// not alertable is made done at start, as the system, once; one whose
// time is still ahead is left for the task's return. The task, whose
// reminders changed, gets one derived change record.
// TestReconcileRemindersInBatches: a pass goes on after a full batch until
// it has read every passed reminder.
func TestReconcileRemindersInBatches(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	at := e.clock.Now().Add(time.Hour)
	const n = application.ReconcileBatch + 1
	for range n {
		id := e.create("Synthetic").Task().ID()
		e.mustSnooze(id, at)
		_, err := e.transition(id, 1, domain.Transition{Action: domain.ActionComplete})
		c.Assert(err, qt.IsNil)
	}
	e.clock.advance(2 * time.Hour)
	done, err := e.svc.ReconcileReminders(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(done, qt.Equals, n)
}

// TestTheAuditNamesTheRevisionsOfAReminder: a command that changes a
// reminder records the revision it read and the one it wrote.
func TestTheAuditNamesTheRevisionsOfAReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Synthetic").Task()
	first := e.mustSnooze(task.ID(), e.clock.Now().Add(time.Hour))[0]
	second := e.mustSnooze(task.ID(), e.clock.Now().Add(2*time.Hour))[0]
	c.Assert(second.ID(), qt.Equals, first.ID())
	entries := e.lastAudit().Affected
	entry := entries[len(entries)-1]
	c.Assert(entry.Kind, qt.Equals, application.KindReminder)
	c.Assert([]domain.Revision{entry.Before, entry.After}, qt.DeepEquals, []domain.Revision{first.Revision(), second.Revision()})
	c.Assert(second.Revision(), qt.Equals, first.Revision()+1)
}

func TestReconcileReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Later").Task()
	until := e.now().Add(time.Hour)
	e.mustSnooze(task.ID(), until)
	ms := e.mustSnooze(task.ID(), until.Add(-time.Minute))
	c.Assert(ms, qt.HasLen, 2)
	_, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)

	n, err := e.svc.ReconcileReminders(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)

	e.clock.advance(time.Hour)
	changes := len(e.store.snapshot().changes)
	n, err = e.svc.ReconcileReminders(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 2)
	for _, m := range ms {
		c.Assert(e.store.snapshot().reminders[m.ID()].Record().State, qt.Equals, domain.ReminderDone)
	}
	c.Assert(e.reminders(task.ID()), qt.HasLen, 0)
	var got []any
	for _, r := range e.changesSince(changes) {
		got = append(got, []any{r.Kind, r.Op})
	}
	c.Assert(got, qt.DeepEquals, []any{
		[]any{application.KindReminder, application.ChangeChanged},
		[]any{application.KindReminder, application.ChangeChanged},
		[]any{application.KindTask, application.ChangeDerived},
	}, qt.Commentf("the task no longer shows the reminders, and gets one record for both"))
	last := e.changesSince(changes)[2]
	c.Assert([]any{last.ID, last.Revision}, qt.DeepEquals, []any{task.ID().String(), domain.Revision(2)})
	audit := e.lastAudit()
	c.Assert([]any{audit.CommandType, audit.ClientKind, audit.Reason}, qt.DeepEquals,
		[]any{application.CommandReconcileReminders, application.ClientSystem, application.ReasonReminderPassed})
	c.Assert(application.CheckAuditRecord(audit), qt.IsNil)

	n, err = e.svc.ReconcileReminders(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 0)
}

// TestEndSnoozeOfASuspendedTask: End Snooze of an archived task ends the
// snooze that the archive held, so unarchiving does not bring it back. It
// answers applied, with a derived change record of the task, whose
// revision stays.
func TestEndSnoozeOfASuspendedTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Archived").Task()
	m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]
	_, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	changes := len(e.store.snapshot().changes)

	res, err := e.svc.EndSnooze(t.Context(), e.actor, application.EndSnooze{Workspace: e.ws, Key: e.key(), ID: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(e.store.snapshot().reminders[m.ID()].Record().State, qt.Equals, domain.ReminderCanceled)
	var got []any
	for _, r := range e.changesSince(changes) {
		got = append(got, []any{r.Kind, r.ID, r.Op})
	}
	c.Assert(got, qt.DeepEquals, []any{
		[]any{application.KindReminder, m.ID().String(), application.ChangeChanged},
		[]any{application.KindTask, task.ID().String(), application.ChangeDerived},
	})

	res, err = e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionUnarchive})
	c.Assert(err, qt.IsNil)
	back := entityOf(c, res)
	c.Assert([]any{back.Reminders, back.SnoozedUntil(e.now()).IsZero()}, qt.DeepEquals, []any{[]domain.Reminder(nil), true},
		qt.Commentf("the snooze does not come back"))
}

// TestReconcileRemindersInEveryWorkspace: the pass goes on to the next
// workspace after the last batch of one; a short batch ends only its own
// workspace.
func TestReconcileRemindersInEveryWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	until := e.now().Add(time.Hour)
	for _, ws := range []domain.WorkspaceID{e.ws, other} {
		res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: ws, Key: e.key(), ID: e.taskID(), Title: "Later"})
		c.Assert(err, qt.IsNil)
		id := res.Task().ID()
		_, err = e.svc.SnoozeTask(t.Context(), e.actor, application.SnoozeTask{Workspace: ws, Key: e.key(), ID: id, Until: until})
		c.Assert(err, qt.IsNil)
		_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: ws, Key: e.key(), ID: id, ExpectedRevision: 1})
		c.Assert(err, qt.IsNil)
	}

	e.clock.advance(time.Hour)
	n, err := e.svc.ReconcileReminders(t.Context(), e.actor.Principal)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 2, qt.Commentf("one passed reminder in each workspace"))
}

// TestListsLeaveRemindersOut: a list page carries no reminders, so its
// tasks have no snoozed_until.
func TestListsLeaveRemindersOut(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Listed").Task()
	e.mustSnooze(task.ID(), e.now().Add(time.Hour))
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Visibility: domain.VisibilityWorking})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].Reminders, qt.IsNil)
}

// TestReminderCommandsNeedTheWriteScope: a snooze, its end, an
// acknowledgement and a notification's Complete change state, so a client
// with the read scope only is refused each of them, and the task and its
// reminders stay as they were. No refusal begins a write transaction of
// its own: the only ones are the four that record the first denial of
// each command type.
func TestReminderCommandsNeedTheWriteScope(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		task := e.create("Read only").Task()
		m := e.mustSnooze(task.ID(), e.now().Add(time.Hour))[0]
		_, tok := e.register("reader", domain.ScopeRead)
		reader := e.login("reader", tok)
		ctx := t.Context()

		refused := map[string]func() error{
			"snooze": func() error {
				_, err := e.svc.SnoozeTask(ctx, reader, application.SnoozeTask{
					Workspace: e.ws, Key: e.key(), ID: task.ID(), Until: e.now().Add(2 * time.Hour),
				})
				return err
			},
			"end snooze": func() error {
				_, err := e.svc.EndSnooze(ctx, reader, application.EndSnooze{Workspace: e.ws, Key: e.key(), ID: task.ID()})
				return err
			},
			"acknowledge": func() error {
				_, err := e.svc.AcknowledgeReminder(ctx, reader, application.AcknowledgeReminder{
					Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(m),
				})
				return err
			},
			"complete from a notification": func() error {
				_, err := e.svc.CompleteTask(ctx, reader, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(m)})
				return err
			},
		}
		runs, _ := e.store.transactions()
		for name, call := range refused {
			err := call()
			c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("%s", name))
			c.Assert(err, qt.ErrorMatches, "the MCP client reader does not have the write scope", qt.Commentf("%s", name))
			synctest.Wait()
		}
		now, _ := e.store.transactions()
		c.Assert(now-runs, qt.Equals, len(refused), qt.Commentf("one write per denial record, none per refused command"))
		got, err := e.svc.GetTask(ctx, e.actor, application.GetTask{Workspace: e.ws, ID: task.ID()})
		c.Assert(err, qt.IsNil)
		c.Assert(got.Task, qt.Equals, task)
		c.Assert(got.Reminders, qt.HasLen, 1)
		c.Assert(got.Reminders[0] == m, qt.IsTrue, qt.Commentf("the reminder changed: %+v", got.Reminders[0].Record()))
	})
}
