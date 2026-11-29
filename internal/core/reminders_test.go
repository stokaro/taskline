package core_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// newKey returns a fresh idempotency key.
func newKey(c *qt.C) string {
	c.Helper()
	u, err := ids.Random().NewUUID()
	c.Assert(err, qt.IsNil)
	return u.String()
}

// TestRemindersOverTheSocket plans a reminder as the native app does,
// lists the alert it schedules, restarts the core between the schedule and
// the alert, and then acts from the notification: the alert keeps its
// occurrence and generation across the restart, a new time makes the old
// notification stale, and Complete from the notification closes every
// alert of the task (docs/notifications.md).
func TestRemindersOverTheSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	r := serve(c, p)
	cl := dial(c, r.socket)
	ws := cl.Hello().Workspaces[0].ID
	c.Assert(cl.Hello().Methods, qt.Contains, ipc.MethodAlertsList)
	call := func(cl *local.Client, method string, params, result any) {
		c.Helper()
		c.Assert(cl.Call(c.Context(), method, params, result), qt.IsNil, qt.Commentf("%s", method))
	}
	alerts := func(cl *local.Client) ipc.ListAlertsResult {
		c.Helper()
		var l ipc.ListAlertsResult
		call(cl, ipc.MethodAlertsList, ipc.ListAlertsParams{WorkspaceID: ws}, &l)
		return l
	}

	var created ipc.MutationResult
	call(cl, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: ws, IdempotencyKey: newKey(c), Title: "Call the dentist"}, &created)
	task := created.Task.ID
	at := clock.Real{}.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	var planned ipc.MutationResult
	call(cl, ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, RemindAt: at.Format(time.RFC3339),
	}, &planned)
	c.Assert([]any{planned.Outcome, planned.Task.Revision, len(planned.Task.Reminders)}, qt.DeepEquals,
		[]any{ipc.Outcome("applied"), int64(1), 1})
	reminder := planned.Task.Reminders[0]
	c.Assert([]any{reminder.RemindAt.Equal(at), reminder.BySnooze, reminder.Occurrence.State}, qt.DeepEquals,
		[]any{true, false, ipc.OccurrenceState("pending")})

	before := alerts(cl)
	c.Assert(before.Due, qt.HasLen, 0)
	c.Assert(before.Upcoming, qt.HasLen, 1)
	first := before.Upcoming[0]
	c.Assert([]any{first.TaskID, first.Title, first.ReminderID, first.OccurrenceID, first.Generation, first.AlertAt.Equal(at)}, qt.DeepEquals,
		[]any{task, "Call the dentist", reminder.ID, reminder.Occurrence.ID, int64(1), true})

	// The core restarts between the schedule and the alert.
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)
	r = serve(c, p)
	cl = dial(c, r.socket)
	after := alerts(cl)
	c.Assert(after.Upcoming, qt.HasLen, 1)
	c.Assert([]any{after.Upcoming[0].OccurrenceID, after.Upcoming[0].Generation}, qt.DeepEquals, []any{first.OccurrenceID, first.Generation},
		qt.Commentf("the notification the app scheduled still names the alert"))

	// A new time starts a generation with an occurrence of its own; the
	// old notification's Snooze is then stale and moves nothing.
	later := at.Add(24 * time.Hour)
	var moved ipc.MutationResult
	call(cl, ipc.MethodRemindersUpdate, ipc.UpdateReminderParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, ReminderID: reminder.ID, RemindAt: later.Format(time.RFC3339),
	}, &moved)
	c.Assert(moved.Task.Reminders[0].Generation, qt.Equals, int64(2))
	var stale ipc.MutationResult
	call(cl, ipc.MethodTasksSnooze, ipc.SnoozeTaskParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, Until: later.Add(time.Hour).Format(time.RFC3339),
		OccurrenceID: first.OccurrenceID, Generation: first.Generation,
	}, &stale)
	c.Assert([]any{stale.Outcome, stale.StaleState}, qt.DeepEquals, []any{ipc.Outcome("stale_action"), ipc.StaleState("superseded")})
	now := alerts(cl)
	c.Assert(now.Upcoming, qt.HasLen, 1)
	current := now.Upcoming[0]
	c.Assert([]any{current.Generation, current.AlertAt.Equal(later), current.OccurrenceID != first.OccurrenceID}, qt.DeepEquals,
		[]any{int64(2), true, true})

	// A second reminder, removed again, and Complete from the notification
	// of the first: nothing of the task alerts any more.
	var second ipc.MutationResult
	call(cl, ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, RemindAt: later.Add(time.Hour).Format(time.RFC3339),
	}, &second)
	c.Assert(second.Task.Reminders, qt.HasLen, 2)
	var removed ipc.MutationResult
	call(cl, ipc.MethodRemindersDelete, ipc.DeleteReminderParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, ReminderID: second.Task.Reminders[1].ID,
	}, &removed)
	c.Assert(removed.Task.Reminders, qt.HasLen, 1)
	var done ipc.MutationResult
	call(cl, ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, OccurrenceID: current.OccurrenceID, Generation: current.Generation,
	}, &done)
	c.Assert([]any{done.Outcome, done.Task.Status}, qt.DeepEquals, []any{ipc.Outcome("applied"), ipc.Status("completed")})
	last := alerts(cl)
	c.Assert([]any{len(last.Due), len(last.Upcoming)}, qt.DeepEquals, []any{0, 0})
}

// TestServingCoreClosesPassedRemindersEveryHour: a reminder whose time
// passes while its task is completed is done at the next hourly pass of a
// serving core, so a core that runs for weeks does not keep showing it.
func TestServingCoreClosesPassedRemindersEveryHour(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	k := &purgeClock{armed: make(chan chan time.Time, 8)}
	socket := serveOpts(c, p, core.Options{Clock: k})
	fire := awaitArmed(c, k)
	cl := dial(c, socket)
	ws := cl.Hello().Workspaces[0].ID

	var created, planned, done ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), Title: "Done before its reminder",
	}, &created), qt.IsNil)
	task := created.Task.ID
	c.Assert(cl.Call(c.Context(), ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, RemindAt: k.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
	}, &planned), qt.IsNil)
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: ws, IdempotencyKey: newKey(c), ID: task, ExpectedRevision: new(int64(1)),
	}, &done), qt.IsNil)
	c.Assert(done.Task.Reminders, qt.HasLen, 1, qt.Commentf("the reminder waits for a reopen"))

	// The pass before the reminder's time leaves it; the one after it
	// makes it done, and the task shows no reminder any more.
	fire <- k.Now()
	fire = awaitArmed(c, k)
	var read ipc.TaskDetail
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: task}, &read), qt.IsNil)
	c.Assert(read.Reminders, qt.HasLen, 1)
	k.offset.Store(int64(30 * time.Minute))
	fire <- k.Now()
	awaitArmed(c, k)
	read = ipc.TaskDetail{}
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: task}, &read), qt.IsNil)
	c.Assert(read.Reminders, qt.HasLen, 0)
}
