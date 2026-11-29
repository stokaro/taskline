package local_test

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// remindedTask returns task number 1 with one reminder of the owner at the
// instant, pending.
func remindedTask(c *qt.C, remindAt time.Time) application.TaskEntity {
	c.Helper()
	tk := task(c, 1, "")
	m, err := domain.PlannedReminder(mustParse(c, reminderA, domain.ParseReminderID), mustParse(c, occurrenceA, domain.ParseOccurrenceID),
		tk, owner(c).Principal, remindAt, at)
	c.Assert(err, qt.IsNil)
	return application.TaskEntity{Task: tk, Reminders: []domain.Reminder{m}}
}

// TestPlanReminders sends reminders.create, reminders.update and
// reminders.delete, and checks the command each becomes and that the
// result carries the task with its reminders.
func TestPlanReminders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	remindAt := time.Date(2126, 12, 3, 8, 0, 0, 0, time.UTC)
	left := remindedTask(c, remindAt)
	var got []any
	fake.remind = func(_ context.Context, cmd any) (application.MutationResult, error) {
		got = append(got, cmd)
		return applied(application.CommandCreateReminder, left), nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	ws, key, id := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey), mustParse(c, taskA,
		domain.ParseTaskID)
	reminder := mustParse(c, reminderA, domain.ParseReminderID)

	r := p.call(1, ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, RemindAt: "2126-12-03T09:00:00+01:00",
	})
	res := result[ipc.MutationResult](c, r)
	c.Assert(res.Task.Reminders, qt.HasLen, 1)
	var wire struct {
		Task struct {
			Reminders []struct {
				ID         string `json:"id"`
				RemindAt   string `json:"remind_at"`
				BySnooze   bool   `json:"by_snooze"`
				Occurrence struct {
					ID    string `json:"id"`
					State string `json:"state"`
				} `json:"occurrence"`
			} `json:"reminders"`
		} `json:"task"`
	}
	c.Assert(json.Unmarshal(r.Result, &wire), qt.IsNil)
	m := wire.Task.Reminders[0]
	c.Assert([]any{m.ID, m.RemindAt, m.BySnooze, m.Occurrence.ID, m.Occurrence.State}, qt.DeepEquals,
		[]any{reminderA, "2126-12-03T08:00:00Z", false, occurrenceA, "pending"})
	c.Assert(string(r.Result), qt.Not(qt.Contains), `"snoozed_until"`, qt.Commentf("a reminder is not a snooze"))

	p.call(2, ipc.MethodRemindersCreate, ipc.CreateReminderParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ReminderID: reminderA, RemindAt: "2126-12-03T08:00:00Z",
	})
	p.call(3, ipc.MethodRemindersUpdate, ipc.UpdateReminderParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ReminderID: reminderA, RemindAt: "2126-12-03T08:00:00Z",
	})
	p.call(4, ipc.MethodRemindersDelete, ipc.DeleteReminderParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ReminderID: reminderA})
	c.Assert(got, qt.CmpEquals(cmpDomain), []any{
		application.CreateReminder{Workspace: ws, Key: key, ID: id, At: remindAt},
		application.CreateReminder{Workspace: ws, Key: key, ID: id, Reminder: reminder, At: remindAt},
		application.UpdateReminder{Workspace: ws, Key: key, ID: id, Reminder: reminder, At: remindAt},
		application.DeleteReminder{Workspace: ws, Key: key, ID: id, Reminder: reminder},
	})
}

// TestListAlerts sends alerts.list and checks the query and the listing
// under its wire names: both sides are arrays also when empty, and a
// snooze's end is present only for a snoozed alert.
func TestListAlerts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	left := remindedTask(c, at.Add(time.Hour))
	o := left.Reminders[0].Record().Current
	alert := application.PendingAlert{
		StoredOccurrence: application.StoredOccurrence{Reminder: left.Reminders[0].ID(), Task: left.Task.ID(), OccurrenceRecord: o},
		Title:            left.Task.Record().Title,
	}
	snoozed := alert
	snoozed.State, snoozed.SnoozedUntil, snoozed.BySnooze = domain.OccurrenceSnoozed, at.Add(2*time.Hour), true
	var got []application.ListAlerts
	fake.alerts = func(_ context.Context, q application.ListAlerts) (application.AlertList, error) {
		got = append(got, q)
		if q.Limit == 0 {
			return application.AlertList{At: at}, nil
		}
		return application.AlertList{
			At: at.Add(90 * time.Minute), Due: []application.PendingAlert{alert}, DueMore: true,
			Upcoming: []application.PendingAlert{snoozed},
		}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	r := p.call(1, ipc.MethodAlertsList, ipc.ListAlertsParams{WorkspaceID: wsID})
	c.Assert(string(r.Result), qt.Matches, `\{"at":"[^"]+","due":\[\],"due_more":false,"upcoming":\[\],"upcoming_more":false\}`)

	res := result[ipc.ListAlertsResult](c, p.call(2, ipc.MethodAlertsList, ipc.ListAlertsParams{WorkspaceID: wsID, Limit: 5}))
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.ListAlerts{
		{Workspace: mustParse(c, wsID, domain.ParseWorkspaceID)}, {Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Limit: 5},
	})
	want := ipc.Alert{
		TaskID: left.Task.ID().String(), Title: left.Task.Record().Title, ReminderID: reminderA, OccurrenceID: occurrenceA,
		Generation: 1, ActivationSeq: 1, AlertAt: at.Add(time.Hour), DueAt: at.Add(time.Hour), State: "pending",
	}
	later := want
	later.AlertAt, later.SnoozedUntil, later.State, later.BySnooze = at.Add(2*time.Hour), at.Add(2*time.Hour), "snoozed", true
	c.Assert(res, qt.DeepEquals, ipc.ListAlertsResult{
		At: at.Add(90 * time.Minute), Due: []ipc.Alert{want}, DueMore: true, Upcoming: []ipc.Alert{later},
	})
}

// TestPlanningMethodsCheckTheirParams sends malformed params. None of
// them reaches the command layer: the fake fails the test if one does.
func TestPlanningMethodsCheckTheirParams(t *testing.T) {
	t.Parallel()
	base := map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "id": taskA}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	needsTime := ipc.FieldError{
		Field: "remind_at", Reason: "required",
		Message: "the remind_at is required: the RFC 3339 instant the reminder alerts, such as 2026-12-04T09:00:00+01:00",
	}
	needsReminder := ipc.FieldError{Field: "reminder_id", Reason: "required", Message: "the reminder_id is required"}
	tests := []struct {
		name   string
		method string
		params map[string]any
		want   []ipc.FieldError
	}{
		{"create without a time", ipc.MethodRemindersCreate, base, []ipc.FieldError{needsTime}},
		{"create at no instant", ipc.MethodRemindersCreate, with(map[string]any{"remind_at": "tomorrow"}), []ipc.FieldError{{
			Field: "remind_at", Reason: "invalid_value",
			Message: "the instant must be RFC 3339 with an offset, such as 2026-12-04T14:30:00+01:00",
		}}},
		{
			"create with a bad reminder ID", ipc.MethodRemindersCreate,
			with(map[string]any{"remind_at": "2026-12-04T09:00:00Z", "reminder_id": "R-1"}),
			[]ipc.FieldError{{Field: "reminder_id", Reason: "invalid_id", Message: "the reminder_id must be a lowercase canonical UUID"}},
		},
		{"update without a reminder or a time", ipc.MethodRemindersUpdate, base, []ipc.FieldError{needsReminder, needsTime}},
		{"delete without a reminder", ipc.MethodRemindersDelete, base, []ipc.FieldError{needsReminder}},
		{"alerts without a workspace", ipc.MethodAlertsList, map[string]any{}, []ipc.FieldError{
			{Field: "workspace_id", Reason: "required", Message: "the workspace_id is required"},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			p := connect(c, newServer(c, newFake(c)))
			p.hello()
			r := p.call(1, tc.method, tc.params)
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Data.Fields, qt.DeepEquals, tc.want)
		})
	}

	t.Run("unknown member", func(t *testing.T) {
		t.Parallel()
		c := qt.New(t)
		p := connect(c, newServer(c, newFake(c)))
		p.hello()
		for i, method := range []string{ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete} {
			r := p.call(i+1, method, with(map[string]any{"expected_revision": 1}))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("%s takes no revision", method))
		}
	})
}
