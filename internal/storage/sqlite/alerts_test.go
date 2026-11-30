package sqlite_test

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// device is the owner's native app as the command layer sees it.
func device(s *sqlite.Store) application.Actor {
	return application.Actor{Principal: s.Info().Owner, LocalClient: "Taskline for Mac"}
}

// alertName is what a device names a notification by: the occurrence and
// its generation.
func alertName(occurrence domain.OccurrenceID, generation int64) string {
	return occurrence.String() + "." + strconv.FormatInt(generation, 10)
}

func namesOf(as []application.PendingAlert) []string {
	out := make([]string, 0, len(as))
	for i := range as {
		out = append(out, alertName(as[i].ID, as[i].Generation))
	}
	return out
}

func listAlerts(c *qt.C, svc *application.Service, s *sqlite.Store) application.AlertList {
	c.Helper()
	l, err := svc.ListAlerts(bounded(c), device(s), application.ListAlerts{Workspace: s.Info().Workspace})
	c.Assert(err, qt.IsNil)
	return l
}

func pendingAlerts(
	c *qt.C, s *sqlite.Store, recipient domain.PrincipalID, at time.Time, side application.AlertSide, limit int,
) []application.PendingAlert {
	c.Helper()
	return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.PendingAlert, error) {
		return tx.PendingAlerts(ctx, s.Info().Workspace, recipient, at, side, limit)
	})
}

func TestSnoozedListIncludesTasksOutsideTheAlertWindow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	store := f.open()
	svc := f.service(store)
	ws, actor := store.Info().Workspace, device(store)
	now := f.clock.Now()
	soon, later, ordinary := f.newTask(store, "Soon"), f.newTask(store, "Later"), f.newTask(store, "Ordinary")
	f.insert(store, soon)
	f.insert(store, later)
	f.insert(store, ordinary)
	distant := now.Add(30 * 24 * time.Hour)
	for _, tc := range []struct {
		id    domain.TaskID
		until time.Time
	}{{soon.ID(), now.Add(time.Hour)}, {later.ID(), distant}} {
		_, err := svc.SnoozeTask(bounded(c), actor, application.SnoozeTask{
			Workspace: ws, ID: tc.id, Key: f.key(), Until: tc.until,
		})
		c.Assert(err, qt.IsNil)
	}
	q := application.ListTasks{Workspace: ws, SnoozedOnly: true, Limit: 1}
	first, err := svc.ListTasks(bounded(c), actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(first.More, qt.IsTrue)
	c.Assert(first.Tasks, qt.HasLen, 1)
	q.After = q.CursorAfter(first.Tasks[0].Task)
	last, err := svc.ListTasks(bounded(c), actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(last.More, qt.IsFalse)
	c.Assert(last.Tasks, qt.HasLen, 1)
	c.Assert(last.Tasks[0].Task.ID(), qt.Not(qt.Equals), first.Tasks[0].Task.ID())

	q.SnoozedOnly = false
	_, err = svc.ListTasks(bounded(c), actor, q)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)

	f.clock.advance(2 * time.Hour)
	remaining, err := svc.ListTasks(bounded(c), actor, application.ListTasks{Workspace: ws, SnoozedOnly: true})
	c.Assert(err, qt.IsNil)
	c.Assert(remaining.Tasks, qt.HasLen, 1)
	c.Assert(remaining.Tasks[0].Task.ID(), qt.Equals, later.ID())
	c.Assert(remaining.Tasks[0].SnoozedUntil(remaining.SnoozedAt), qt.Equals, distant)
}

// TestPendingAlerts reads the open occurrences on each side of an
// instant, in the order of the time they alert at and then by ID, with
// the task's title; closed occurrences and another recipient's are left
// out.
func TestPendingAlerts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	owner := s.Info().Owner
	task, other := f.newTask(s, "Renew the lease"), f.newTask(s, "Call the plumber")
	f.insert(s, task)
	f.insert(s, other)
	base := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

	early := f.reminder(s, task, base, nil)
	// Snoozed past the others: it alerts at the end of its snooze.
	moved := f.reminder(s, task, base.Add(-time.Hour), func(r *domain.ReminderRecord) {
		r.BySnooze = true
		r.Current.State, r.Current.SnoozedUntil = domain.OccurrenceSnoozed, base.Add(3*time.Hour)
	})
	// Two alerts at one instant go by occurrence ID.
	tieA := f.reminder(s, other, base.Add(time.Hour), nil)
	tieB := f.reminder(s, other, base.Add(time.Hour), nil)
	closed := f.reminder(s, other, base, func(r *domain.ReminderRecord) {
		r.State, r.Current.State, r.Current.AcknowledgedAt = domain.ReminderDone, domain.OccurrenceAcknowledged, base
	})
	f.insertReminders(s, early, moved, tieA, tieB, closed)
	ties := []string{tieA.Record().Current.ID.String(), tieB.Record().Current.ID.String()}
	if ties[0] > ties[1] {
		ties[0], ties[1] = ties[1], ties[0]
	}

	ids := func(as []application.PendingAlert) []string {
		out := make([]string, 0, len(as))
		for i := range as {
			out = append(out, as[i].ID.String())
		}
		return out
	}
	ahead := pendingAlerts(c, s, owner, base, application.AlertsUpcoming, 10)
	c.Assert(ids(ahead), qt.DeepEquals, []string{ties[0], ties[1], moved.Record().Current.ID.String()})
	last := ahead[2]
	c.Assert([]any{last.Title, last.BySnooze, last.State, last.Effective(), last.DueAt, last.Task == task.ID(), last.Reminder == moved.ID()},
		qt.DeepEquals, []any{"Renew the lease", true, domain.OccurrenceSnoozed, base.Add(3 * time.Hour), base.Add(-time.Hour), true, true})
	c.Assert(ids(pendingAlerts(c, s, owner, base, application.AlertsDue, 10)), qt.DeepEquals, []string{early.Record().Current.ID.String()},
		qt.Commentf("an alert is due at its instant; a closed one is not listed"))

	late := base.Add(4 * time.Hour)
	c.Assert(ids(pendingAlerts(c, s, owner, late, application.AlertsDue, 10)), qt.DeepEquals,
		[]string{moved.Record().Current.ID.String(), ties[1], ties[0], early.Record().Current.ID.String()},
		qt.Commentf("the latest first, ties by ID in the same direction"))
	c.Assert(ids(pendingAlerts(c, s, owner, late, application.AlertsDue, 2)), qt.DeepEquals,
		[]string{moved.Record().Current.ID.String(), ties[1]})
	c.Assert(pendingAlerts(c, s, owner, late, application.AlertsUpcoming, 10), qt.HasLen, 0)
	stranger := fixtureID(f, domain.PrincipalIDFrom)
	c.Assert(pendingAlerts(c, s, stranger, late, application.AlertsDue, 10), qt.HasLen, 0, qt.Commentf("alerts are the recipient's own"))
}

// TestPendingAlertsReadTheOpenOccurrences: the listing walks the partial
// index of open occurrences and looks each reminder and task up by key,
// so a store with years of closed occurrences lists as fast as a new one.
func TestPendingAlertsReadTheOpenOccurrences(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.open()
	plan := queryPlan(c, f.raw(), `EXPLAIN QUERY PLAN SELECT o.id, t.title, r.by_snooze
		  FROM reminder_occurrences o INDEXED BY reminder_occurrences_open
		 CROSS JOIN reminders r ON r.workspace_id = o.workspace_id AND r.id = o.reminder_id
		 CROSS JOIN tasks t ON t.workspace_id = r.workspace_id AND t.id = r.task_id
		 WHERE o.workspace_id = ?1 AND o.state IN ('pending', 'snoozed') AND r.recipient_id = ?2
		   AND CASE WHEN o.state = 'snoozed' THEN o.snoozed_until ELSE o.due_at END > ?3
		 ORDER BY CASE WHEN o.state = 'snoozed' THEN o.snoozed_until ELSE o.due_at END ASC, o.id ASC LIMIT ?4`,
		"ws", "owner", "at", 10)
	c.Assert(plan, qt.HasLen, 4, qt.Commentf("%q", plan))
	c.Assert(plan[0], qt.Matches, `SEARCH o USING INDEX reminder_occurrences_open \(workspace_id=\?\)`)
	c.Assert(plan[1], qt.Matches, `SEARCH r USING PRIMARY KEY \(workspace_id=\? AND id=\?\)`)
	c.Assert(plan[2], qt.Matches, `SEARCH t USING INDEX \S+ \(workspace_id=\? AND id=\?\)`)
}

// TestARescheduleSupersedesTheOpenOccurrence: a new time gives the
// reminder a new occurrence, and the store closes the one it replaces as
// superseded, so a reminder never has two open occurrences and the old
// notification's action finds the state that made it stale.
func TestARescheduleSupersedesTheOpenOccurrence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	task := f.newTask(s, "Moved")
	f.insert(s, task)
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	m := f.reminder(s, task, at, nil)
	f.insertReminders(s, m)

	next, changed, err := m.Reschedule(at.Add(time.Hour), fixtureID(f, domain.OccurrenceIDFrom), task, f.clock.Now())
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsTrue)
	c.Assert(f.updateReminder(s, next, m.Revision()), qt.IsNil)

	old := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.StoredOccurrence, error) {
		return tx.Occurrence(ctx, s.Info().Workspace, m.Record().Current.ID)
	})
	c.Assert([]any{old.State, old.Generation}, qt.DeepEquals, []any{domain.OccurrenceSuperseded, int64(1)})
	sameReminders(c, remindersOf(c, s, task.ID(), s.Info().Owner), []domain.Reminder{next})
	open := column[string](c, f.raw(), `SELECT id FROM reminder_occurrences WHERE state IN ('pending', 'snoozed')`)
	c.Assert(open, qt.DeepEquals, []string{next.Record().Current.ID.String()})
}

// TestCompleteRacesDelivery completes tasks from another client while the
// device answers their due alerts: a Snooze of the notification, an
// acknowledgement of a click and a listing for the next schedule. Whatever
// the order, the task is completed once, none of its occurrences stays
// open, an action that came second answers stale_action and not an error,
// and no listing shows an alert of a completed task afterwards
// (docs/quality-and-testing.md §6.2).
func TestCompleteRacesDelivery(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	ws := s.Info().Workspace
	due := f.clock.Now().Add(time.Minute)
	until := due.Add(24 * time.Hour)

	const n = 12
	tasks, alerts := make([]domain.Task, n), make([]application.Alert, n)
	for i := range n {
		tasks[i] = f.newTask(s, "Raced")
		f.insert(s, tasks[i])
		m := f.reminder(s, tasks[i], due, nil)
		f.insertReminders(s, m)
		alerts[i] = application.Alert{Occurrence: m.Record().Current.ID, Generation: 1}
	}
	f.clock.advance(2 * time.Minute)

	type answer struct {
		res application.MutationResult
		err error
	}
	start := make(chan struct{})
	completes, actions := make([]answer, n), make([]answer, n)
	var wg sync.WaitGroup
	for i := range n {
		complete := application.CompleteTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), ExpectedRevision: 1}
		snooze := application.SnoozeTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Until: until, Alert: alerts[i]}
		ack := application.AcknowledgeReminder{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Alert: alerts[i]}
		wg.Go(func() {
			<-start
			completes[i].res, completes[i].err = svc.CompleteTask(bounded(t), device(s), complete)
		})
		wg.Go(func() {
			<-start
			if i%2 == 0 {
				actions[i].res, actions[i].err = svc.SnoozeTask(bounded(t), device(s), snooze)
			} else {
				actions[i].res, actions[i].err = svc.AcknowledgeReminder(bounded(t), device(s), ack)
			}
		})
		wg.Go(func() {
			<-start
			_, err := svc.ListAlerts(bounded(t), device(s), application.ListAlerts{Workspace: ws})
			c.Check(err, qt.IsNil)
		})
	}
	close(start)
	wg.Wait()

	for i, task := range tasks {
		comment := qt.Commentf("task %d", i)
		c.Assert(completes[i].err, qt.IsNil, comment)
		c.Assert(completes[i].res.Outcome, qt.Equals, application.OutcomeApplied, comment)
		a := actions[i]
		switch {
		case a.err != nil:
			// A snooze that came second finds a completed task.
			c.Assert(i%2, qt.Equals, 0, comment)
			c.Assert(a.err, qt.ErrorIs, domain.ErrInvalidTransition, comment)
		case a.res.Outcome == application.OutcomeStaleAction:
			c.Assert(a.res.Stale, qt.Equals, "canceled", comment)
		default:
			c.Assert(a.res.Outcome, qt.Equals, application.OutcomeApplied, comment)
		}
		open := column[string](c, f.raw(),
			`SELECT o.id FROM reminder_occurrences o JOIN reminders r ON r.id = o.reminder_id
			  WHERE r.task_id = ? AND o.state IN ('pending', 'snoozed')`, task.ID().String())
		c.Assert(open, qt.HasLen, 0, comment)
	}
	l := listAlerts(c, svc, s)
	c.Assert([]any{len(l.Due), len(l.Upcoming)}, qt.DeepEquals, []any{0, 0})
}

// TestSnoozeRacesDelivery: the person snoozes a task in the app while its
// notification is answered: half the banners are snoozed from the
// notification, half are clicked. Every command succeeds or is stale and
// no alert is left in the past. A click never ends the app's snooze: in
// either order exactly one alert is ahead, at the app's time. Two snoozes
// never move an alert earlier: the notification's later time holds for
// its occurrence, and when it came first the app's earlier time gets a
// one-off reminder of its own (docs/data-model.md §7).
func TestSnoozeRacesDelivery(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	ws := s.Info().Workspace
	due := f.clock.Now().Add(time.Minute)
	fromApp, fromBanner := due.Add(2*time.Hour), due.Add(3*time.Hour)

	const n = 12
	tasks, alerts := make([]domain.Task, n), make([]application.Alert, n)
	for i := range n {
		tasks[i] = f.newTask(s, "Raced")
		f.insert(s, tasks[i])
		m := f.reminder(s, tasks[i], due, nil)
		f.insertReminders(s, m)
		alerts[i] = application.Alert{Occurrence: m.Record().Current.ID, Generation: 1}
	}
	f.clock.advance(2 * time.Minute)

	start := make(chan struct{})
	errs := make([]error, 2*n)
	results := make([]application.MutationResult, 2*n)
	var wg sync.WaitGroup
	for i := range n {
		app := application.SnoozeTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Until: fromApp}
		banner := application.SnoozeTask{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Until: fromBanner, Alert: alerts[i]}
		click := application.AcknowledgeReminder{Workspace: ws, Key: f.key(), ID: tasks[i].ID(), Alert: alerts[i]}
		wg.Go(func() {
			<-start
			results[2*i], errs[2*i] = svc.SnoozeTask(bounded(t), device(s), app)
		})
		wg.Go(func() {
			<-start
			if i%2 == 0 {
				results[2*i+1], errs[2*i+1] = svc.SnoozeTask(bounded(t), device(s), banner)
			} else {
				results[2*i+1], errs[2*i+1] = svc.AcknowledgeReminder(bounded(t), device(s), click)
			}
		})
	}
	close(start)
	wg.Wait()

	for i := range errs {
		c.Assert(errs[i], qt.IsNil, qt.Commentf("command %d", i))
	}
	l := listAlerts(c, svc, s)
	c.Assert(l.Due, qt.HasLen, 0, qt.Commentf("a snoozed task has no alert in the past"))
	perTask := map[domain.TaskID][]application.PendingAlert{}
	for i := range l.Upcoming {
		perTask[l.Upcoming[i].Task] = append(perTask[l.Upcoming[i].Task], l.Upcoming[i])
	}
	for i, task := range tasks {
		comment := qt.Commentf("task %d: app %s, banner %s (%s)", i, results[2*i].Outcome, results[2*i+1].Outcome, results[2*i+1].Stale)
		var times []time.Time
		for _, a := range perTask[task.ID()] {
			times = append(times, a.Effective())
		}
		if i%2 == 1 {
			// The click acknowledged the alert before the snooze, or was
			// stale after it; either way the app's snooze alerts next.
			c.Assert(times, qt.DeepEquals, []time.Time{fromApp}, comment)
			continue
		}
		original := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.StoredOccurrence, error) {
			return tx.Occurrence(ctx, ws, alerts[i].Occurrence)
		})
		c.Assert([]any{original.State, original.Effective()}, qt.DeepEquals, []any{domain.OccurrenceSnoozed, fromBanner}, comment)
		if len(times) == 2 {
			c.Assert(times, qt.DeepEquals, []time.Time{fromApp, fromBanner}, comment)
		} else {
			c.Assert(times, qt.DeepEquals, []time.Time{fromBanner}, comment)
		}
	}
}

// TestAHelperRestartKeepsTheAlerts: the device scheduled its
// notifications, and the core restarts before they fire. The same
// occurrences are listed under the same names, so the device replaces
// its requests instead of adding any; the action it sends after the
// restart applies once, and its retry replays.
func TestAHelperRestartKeepsTheAlerts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	ws := s.Info().Workspace
	task := f.newTask(s, "Survives a restart")
	f.insert(s, task)
	at := f.clock.Now().Add(time.Hour)
	_, err := svc.CreateReminder(bounded(c), device(s), application.CreateReminder{Workspace: ws, Key: f.key(), ID: task.ID(), At: at})
	c.Assert(err, qt.IsNil)
	snooze := application.SnoozeTask{Workspace: ws, Key: f.key(), ID: task.ID(), Until: at.Add(time.Hour)}
	_, err = svc.SnoozeTask(bounded(c), device(s), snooze)
	c.Assert(err, qt.IsNil)
	before := listAlerts(c, svc, s)
	c.Assert(before.Upcoming, qt.HasLen, 1)
	svc.Close()
	c.Assert(s.Close(), qt.IsNil)

	// The restart runs the start-up pass, which leaves an open alert alone,
	// and the alert comes due while the core is down.
	f.clock.advance(3 * time.Hour)
	again := f.reopen()
	c.Cleanup(func() { c.Check(again.Close(), qt.IsNil) })
	svc = f.service(again)
	done, err := svc.ReconcileReminders(bounded(c), again.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(done, qt.Equals, 0)
	after := listAlerts(c, svc, again)
	c.Assert(namesOf(after.Due), qt.DeepEquals, namesOf(before.Upcoming), qt.Commentf("the alert keeps its name and is due now"))
	c.Assert(after.Upcoming, qt.HasLen, 0)

	alert := application.Alert{Occurrence: after.Due[0].ID, Generation: after.Due[0].Generation}
	complete := application.CompleteTask{Workspace: ws, Key: f.key(), ID: task.ID(), Alert: alert}
	first, err := svc.CompleteTask(bounded(c), device(again), complete)
	c.Assert(err, qt.IsNil)
	retry, err := svc.CompleteTask(bounded(c), device(again), complete)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{first.Outcome, first.Replayed, retry.Outcome, retry.Replayed}, qt.DeepEquals,
		[]any{application.OutcomeApplied, false, application.OutcomeApplied, true})
	c.Assert(listAlerts(c, svc, again).Due, qt.HasLen, 0)
}

// TestRestoreReconcilesReminders restores a backup over a store whose
// reminders moved on since: one alert was answered, one task was
// completed and reopened, and a reminder was added. After the restore and
// the start-up pass the listing holds exactly the alerts the backup had
// open, under the names they had, so a device replaces what it scheduled
// and shows nothing twice; a reminder whose time passed while its task
// was completed alerts no one; and an action that names an occurrence
// from after the backup is not found (docs/release-operations.md §6).
func TestRestoreReconcilesReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	ws := s.Info().Workspace
	now := f.clock.Now()
	add := func(title string, at time.Time) (domain.Task, domain.Reminder) {
		c.Helper()
		task := f.newTask(s, title)
		f.insert(s, task)
		res, err := svc.CreateReminder(bounded(c), device(s), application.CreateReminder{Workspace: ws, Key: f.key(), ID: task.ID(), At: at})
		c.Assert(err, qt.IsNil)
		e, ok := res.Entity.(application.TaskEntity)
		c.Assert(ok, qt.IsTrue)
		return task, e.Reminders[0]
	}
	answered, answeredAlert := add("Answered after the backup", now.Add(time.Hour))
	cycled, _ := add("Completed and reopened after the backup", now.Add(2*time.Hour))
	finished, _ := add("Completed before the backup", now.Add(30*time.Minute))
	complete := application.CompleteTask{Workspace: ws, Key: f.key(), ID: finished.ID(), ExpectedRevision: 1}
	_, err := svc.CompleteTask(bounded(c), device(s), complete)
	c.Assert(err, qt.IsNil)
	want := namesOf(listAlerts(c, svc, s).Upcoming)
	c.Assert(want, qt.HasLen, 2)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)

	// Life goes on after the backup.
	f.clock.advance(90 * time.Minute)
	alert := application.Alert{Occurrence: answeredAlert.Record().Current.ID, Generation: 1}
	_, err = svc.AcknowledgeReminder(bounded(c), device(s), application.AcknowledgeReminder{
		Workspace: ws, Key: f.key(), ID: answered.ID(), Alert: alert,
	})
	c.Assert(err, qt.IsNil)
	complete = application.CompleteTask{Workspace: ws, Key: f.key(), ID: cycled.ID(), ExpectedRevision: 1}
	_, err = svc.CompleteTask(bounded(c), device(s), complete)
	c.Assert(err, qt.IsNil)
	_, err = svc.TransitionTask(bounded(c), device(s), application.TransitionTask{
		Workspace: ws, Key: f.key(), ID: cycled.ID(), ExpectedRevision: 2, Transition: domain.Transition{Action: domain.ActionReopen},
	})
	c.Assert(err, qt.IsNil)
	later := listAlerts(c, svc, s)
	c.Assert(later.Upcoming, qt.HasLen, 1)
	newer := application.Alert{Occurrence: later.Upcoming[0].ID, Generation: later.Upcoming[0].Generation}
	c.Assert(newer.Generation, qt.Equals, int64(2))
	svc.Close()
	c.Assert(s.Close(), qt.IsNil)

	_, err = sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	restored := f.reopen()
	c.Cleanup(func() { c.Check(restored.Close(), qt.IsNil) })
	svc = f.service(restored)
	done, err := svc.ReconcileReminders(bounded(c), restored.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(done, qt.Equals, 1, qt.Commentf("the reminder of the completed task passed; it is done and alerts no one"))

	l := listAlerts(c, svc, restored)
	got := append(namesOf(l.Upcoming), namesOf(l.Due)...)
	c.Assert(got, qt.ContentEquals, want, qt.Commentf("the backup's open alerts, each once, under the names they had"))
	c.Assert(namesOf(l.Due), qt.DeepEquals, []string{alertName(answeredAlert.Record().Current.ID, 1)},
		qt.Commentf("the alert answered after the backup is open again and due; the device knows it showed it"))

	// The banner of the generation that the restore took back.
	_, err = svc.SnoozeTask(bounded(c), device(restored), application.SnoozeTask{
		Workspace: ws, Key: f.key(), ID: cycled.ID(), Until: f.clock.Now().Add(time.Hour), Alert: newer,
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	// Answering the restored alert again closes it for good.
	_, err = svc.AcknowledgeReminder(bounded(c), device(restored), application.AcknowledgeReminder{
		Workspace: ws, Key: f.key(), ID: answered.ID(), Alert: alert,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(listAlerts(c, svc, restored).Due, qt.HasLen, 0)
}
