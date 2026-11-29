package application_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
)

// alerts lists the owner's open alerts with the default limit.
func (e *env) alerts() application.AlertList {
	e.c.Helper()
	l, err := e.svc.ListAlerts(e.c.Context(), e.actor, application.ListAlerts{Workspace: e.ws})
	e.c.Assert(err, qt.IsNil)
	return l
}

// goTo moves the clock to the instant, which must be ahead.
func (e *env) goTo(at time.Time) {
	e.c.Helper()
	d := at.Sub(e.now())
	e.c.Assert(d > 0, qt.IsTrue, qt.Commentf("the clock is already past %s", at))
	e.clock.hold(true)
	e.clock.advance(at.Sub(e.clock.Now()))
}

// occurrencesOf names the occurrences of the alerts, in order.
func occurrencesOf(as []application.PendingAlert) []string {
	out := make([]string, 0, len(as))
	for i := range as {
		out = append(out, as[i].ID.String())
	}
	return out
}

// current names the current occurrences of the reminders, in order.
func current(ms ...domain.Reminder) []string {
	out := make([]string, 0, len(ms))
	for i := range ms {
		out = append(out, ms[i].Record().Current.ID.String())
	}
	return out
}

// TestListAlerts lists the open occurrences split at the core's clock:
// due ones latest first, upcoming ones earliest first, each with its
// task's title and the time it alerts at, a snooze's end included.
func TestListAlerts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	c.Assert(e.alerts().Due, qt.HasLen, 0)
	c.Assert(e.alerts().Upcoming, qt.HasLen, 0)

	first := e.create("First").Task()
	second := e.create("Second").Task()
	base := e.now()
	soon := e.remind(first.ID(), base.Add(time.Hour))
	late := e.remind(first.ID(), base.Add(3*time.Hour))
	mid := e.remind(second.ID(), base.Add(2*time.Hour))

	l := e.alerts()
	c.Assert(l.Due, qt.HasLen, 0)
	c.Assert(occurrencesOf(l.Upcoming), qt.DeepEquals,
		current(soon, mid, late))
	c.Assert([]any{l.DueMore, l.UpcomingMore}, qt.DeepEquals, []any{false, false})
	a := l.Upcoming[1]
	c.Assert([]any{a.Title, a.Task == second.ID(), a.Reminder == mid.ID(), a.Generation, a.ActivationSeq, a.State, a.BySnooze}, qt.DeepEquals,
		[]any{"Second", true, true, int64(1), int64(1), domain.OccurrencePending, false})
	c.Assert(a.Effective(), qt.Equals, base.Add(2*time.Hour))

	// The clock decides what is due: at the instant itself an alert is due.
	e.goTo(base.Add(2 * time.Hour))
	l = e.alerts()
	c.Assert(l.At, qt.Equals, base.Add(2*time.Hour))
	c.Assert(occurrencesOf(l.Due), qt.DeepEquals, current(mid, soon),
		qt.Commentf("the latest due alert comes first"))
	c.Assert(occurrencesOf(l.Upcoming), qt.DeepEquals, current(late))

	// A snooze moves the due alerts of its task ahead; they alert at its
	// end, and the listing says so.
	until := base.Add(150 * time.Minute)
	e.mustSnooze(first.ID(), until)
	l = e.alerts()
	c.Assert(occurrencesOf(l.Due), qt.DeepEquals, current(mid))
	c.Assert(occurrencesOf(l.Upcoming), qt.DeepEquals, current(soon, late))
	c.Assert([]any{l.Upcoming[0].State, l.Upcoming[0].Effective(), l.Upcoming[0].DueAt}, qt.DeepEquals,
		[]any{domain.OccurrenceSnoozed, until, base.Add(time.Hour)})

	// An answered alert and one of a task that left the alertable state
	// are closed, so they are not listed.
	_, err := e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, Key: e.key(), ID: second.ID(), Alert: alertOf(mid),
	})
	c.Assert(err, qt.IsNil)
	_, err = e.transition(first.ID(), 1, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	l = e.alerts()
	c.Assert([]any{len(l.Due), len(l.Upcoming)}, qt.DeepEquals, []any{0, 0})
}

func TestListAlertsIsBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	base := e.now()
	var due, ahead []string
	for i := range 3 {
		task := e.create("Task").Task()
		due = append(due, current(e.remind(task.ID(), base.Add(time.Duration(i+1)*time.Minute)))...)
		ahead = append(ahead, current(e.remind(task.ID(), base.Add(time.Duration(i+1)*time.Hour)))...)
	}
	e.goTo(base.Add(30 * time.Minute))

	l, err := e.svc.ListAlerts(t.Context(), e.actor, application.ListAlerts{Workspace: e.ws, Limit: 2})
	c.Assert(err, qt.IsNil)
	c.Assert(occurrencesOf(l.Due), qt.DeepEquals, []string{due[2], due[1]})
	c.Assert(occurrencesOf(l.Upcoming), qt.DeepEquals, []string{ahead[0], ahead[1]})
	c.Assert([]any{l.DueMore, l.UpcomingMore}, qt.DeepEquals, []any{true, true})
	l, err = e.svc.ListAlerts(t.Context(), e.actor, application.ListAlerts{Workspace: e.ws, Limit: 3})
	c.Assert(err, qt.IsNil)
	c.Assert([]any{len(l.Due), len(l.Upcoming), l.DueMore, l.UpcomingMore}, qt.DeepEquals, []any{3, 3, false, false})

	for _, limit := range []int{-1, application.MaxAlertLimit + 1} {
		_, err = e.svc.ListAlerts(t.Context(), e.actor, application.ListAlerts{Workspace: e.ws, Limit: limit})
		assertFieldError(c, err, "limit", domain.ReasonInvalidValue)
	}
	_, err = e.svc.ListAlerts(t.Context(), e.actor, application.ListAlerts{})
	assertFieldError(c, err, "workspace_id", domain.ReasonRequired)
	_, err = e.svc.ListAlerts(t.Context(), application.Actor{Principal: e.principal()}, application.ListAlerts{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a stranger does not learn that the workspace exists"))
}

// TestAlertsAcrossAClockChange: a client resolves "tomorrow at 09:00" on
// the eve of the change to summer time in Prague. The core holds the
// instant, 07:00 UTC and not 08:00, and the alert is due exactly then; a
// snooze for 24 hours ends 24 hours later, at 21:00 on the new clock.
func TestAlertsAcrossAClockChange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	loc, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	eve := time.Date(2027, 3, 27, 20, 0, 0, 0, loc)
	e.goTo(eve)
	c.Assert(eve.UTC().Hour(), qt.Equals, 19, qt.Commentf("winter time, UTC+1"))

	morning := time.Date(2027, 3, 28, 9, 0, 0, 0, loc)
	c.Assert(morning.UTC(), qt.Equals, time.Date(2027, 3, 28, 7, 0, 0, 0, time.UTC), qt.Commentf("summer time, UTC+2"))
	task := e.create("Water the plants").Task()
	m := e.remind(task.ID(), morning)
	day := e.create("A day later").Task()
	e.mustSnooze(day.ID(), eve.Add(24*time.Hour))

	e.goTo(morning.Add(-time.Second))
	l := e.alerts()
	c.Assert([]any{len(l.Due), len(l.Upcoming)}, qt.DeepEquals, []any{0, 2})
	e.goTo(morning)
	l = e.alerts()
	c.Assert(occurrencesOf(l.Due), qt.DeepEquals, current(m))
	c.Assert(l.Upcoming, qt.HasLen, 1)
	end := l.Upcoming[0].Effective().In(loc)
	c.Assert([]any{end.Day(), end.Hour()}, qt.DeepEquals, []any{28, 21},
		qt.Commentf("24 hours after 20:00 is 21:00 on the day the clock went forward"))
}

// TestADateDeadlineNeverAlertsByItself: a date-only deadline is a day, not
// an instant. Its passing creates no alert, and a reminder at 09:00 on
// that day is an instant of its own, which a change of the deadline does
// not move (docs/data-model.md §4, §7).
func TestADateDeadlineNeverAlertsByItself(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	loc, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	in := prague
	res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Send the form", Deadline: &in,
	})
	c.Assert(err, qt.IsNil)
	task := res.Task()
	overdue := task.Deadline().OverdueAt()
	c.Assert(overdue, qt.Equals, time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC))

	// The reminder: 09:00 on the day, on the clock of the deadline's zone.
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, loc)
	m := e.remind(task.ID(), at)
	c.Assert(occurrencesOf(e.alerts().Upcoming), qt.DeepEquals, current(m))

	// The day moves to the next week; the reminder keeps its instant and
	// its generation, since it is not relative to the deadline.
	res, err = e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 1,
		Patch: domain.TaskPatch{
			Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-11", TimeZone: "Asia/Kolkata"}),
		},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(entityOf(c, res).Reminders, qt.CmpEquals(cmpDomain), []domain.Reminder{m})

	e.goTo(at)
	l := e.alerts()
	c.Assert(occurrencesOf(l.Due), qt.DeepEquals, current(m))
	_, err = e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alertOf(m),
	})
	c.Assert(err, qt.IsNil)

	// Midnight of the first day, the end of the new day and a week after:
	// no alert appears, and the acknowledged one never fires twice.
	for _, when := range []time.Time{overdue, res.Task().Deadline().OverdueAt(), res.Task().Deadline().OverdueAt().Add(7 * 24 * time.Hour)} {
		e.goTo(when)
		l = e.alerts()
		c.Assert([]any{len(l.Due), len(l.Upcoming)}, qt.DeepEquals, []any{0, 0}, qt.Commentf("at %s", when))
	}
}

// TestAlertsFollowGenerations: each generation of a reminder has an
// occurrence of its own, so a device that names its notification by the
// occurrence and the generation never shows one twice: leaving the
// alertable state closes the occurrence, and coming back, like a new
// time, makes a new one.
func TestAlertsFollowGenerations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Generations").Task()
	at := e.now().Add(time.Hour)
	m := e.remind(task.ID(), at)
	type name struct {
		occurrence domain.OccurrenceID
		generation int64
	}
	seen := map[name]bool{}
	only := func() name {
		c.Helper()
		l := e.alerts()
		c.Assert(l.Due, qt.HasLen, 0)
		c.Assert(l.Upcoming, qt.HasLen, 1)
		n := name{l.Upcoming[0].ID, l.Upcoming[0].Generation}
		c.Assert(seen[n], qt.IsFalse, qt.Commentf("generation %d names an alert again", n.generation))
		seen[n] = true
		return n
	}
	c.Assert(only().generation, qt.Equals, int64(1))

	_, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	c.Assert(e.alerts().Upcoming, qt.HasLen, 0, qt.Commentf("a completed task alerts no one"))
	_, err = e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil)
	second := only()
	c.Assert(second.generation, qt.Equals, int64(2))

	_, err = e.reschedule(task.ID(), m.ID(), at.Add(time.Hour))
	c.Assert(err, qt.IsNil)
	c.Assert(only().generation, qt.Equals, int64(3))
	c.Assert(e.storedOccurrence(second.occurrence).State, qt.Equals, domain.OccurrenceSuperseded)

	_, err = e.transition(task.ID(), 3, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	_, err = e.transition(task.ID(), 4, domain.Transition{Action: domain.ActionUnarchive})
	c.Assert(err, qt.IsNil)
	c.Assert(only().generation, qt.Equals, int64(4))
	c.Assert(seen, qt.HasLen, 4)
}

// TestAlertsOfAReader: the read scope lists the alerts, as it reads the
// tasks they belong to.
func TestAlertsOfAReader(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	task := e.create("Readable").Task()
	m := e.remind(task.ID(), e.now().Add(time.Hour))
	_, tok := e.register("reader", domain.ScopeRead)
	l, err := e.svc.ListAlerts(t.Context(), e.login("reader", tok), application.ListAlerts{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(occurrencesOf(l.Upcoming), qt.DeepEquals, current(m))
}
