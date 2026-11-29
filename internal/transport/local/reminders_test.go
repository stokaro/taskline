package local_test

import (
	"context"
	"encoding/json/v2"
	"maps"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic identifiers of a reminder and its occurrence.
const (
	reminderA   = "dddddddd-0000-4000-8000-000000000001"
	occurrenceA = "eeeeeeee-0000-4000-8000-000000000001"
)

// snoozedTask returns task number 1 with one reminder of the owner that a
// snooze created, snoozed until until.
func snoozedTask(c *qt.C, until time.Time) application.TaskEntity {
	c.Helper()
	tk := task(c, 1, "")
	m, err := domain.SnoozeReminder(mustParse(c, reminderA, domain.ParseReminderID), mustParse(c, occurrenceA, domain.ParseOccurrenceID),
		tk, owner(c).Principal, until, at)
	c.Assert(err, qt.IsNil)
	return application.TaskEntity{Task: tk, Reminders: []domain.Reminder{m}}
}

// applied is the result of a command that left e.
func applied(command string, e application.TaskEntity) application.MutationResult {
	return application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: command, CommitSeq: 7, Entity: e,
		Affected: []application.Affected{{Kind: application.KindTask, ID: e.Task.ID().String(), Revision: e.Task.Revision()}},
	}
}

// TestSnoozeTask sends tasks.snooze for the task and from a notification,
// and checks the command it becomes and the reminders the result carries
// under their wire names.
func TestSnoozeTask(t *testing.T) {
	t.Parallel()
	// The server runs on the real clock and reports only a snooze that
	// ends after it, so the snooze ends far ahead, after the time at that
	// the expected task is rendered at too.
	until := time.Date(2126, 11, 27, 8, 0, 0, 0, time.UTC)
	base := ipc.SnoozeTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, Until: "2126-11-27T09:00:00+01:00"}
	alerted := base
	alerted.OccurrenceID, alerted.Generation = occurrenceA, 2
	tests := []struct {
		name   string
		params ipc.SnoozeTaskParams
		alert  bool
	}{
		{"task", base, false},
		{"notification", alerted, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			left := snoozedTask(c, until)
			var got application.SnoozeTask
			fake.snooze = func(_ context.Context, cmd application.SnoozeTask) (application.MutationResult, error) {
				got = cmd
				return applied(application.CommandSnoozeTask, left), nil
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			r := p.call(1, ipc.MethodTasksSnooze, tc.params)
			want := application.SnoozeTask{
				Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Key: mustParse(c, keyA, domain.ParseIdempotencyKey),
				ID: mustParse(c, taskA, domain.ParseTaskID), Until: until,
			}
			if tc.alert {
				want.Alert = application.Alert{Occurrence: mustParse(c, occurrenceA, domain.ParseOccurrenceID), Generation: 2}
			}
			c.Assert(got, qt.CmpEquals(cmpDomain), want)
			res := result[ipc.MutationResult](c, r)
			task := ipc.TaskOf(left, at)
			c.Assert(res, qt.DeepEquals, ipc.MutationResult{
				Outcome: "applied", Command: ipc.MethodTasksSnooze, CommitSeq: 7, Task: &task,
				Affected: []ipc.Affected{{Kind: "task", ID: left.Task.ID().String(), Revision: 1}},
			})
			c.Assert(res.Task.SnoozedUntil, qt.Equals, until)

			var wire struct {
				Task struct {
					SnoozedUntil string `json:"snoozed_until"`
					Reminders    []struct {
						ID         string `json:"id"`
						RemindAt   string `json:"remind_at"`
						State      string `json:"state"`
						Generation int64  `json:"generation"`
						BySnooze   bool   `json:"by_snooze"`
						Occurrence struct {
							ID           string `json:"id"`
							State        string `json:"state"`
							DueAt        string `json:"due_at"`
							SnoozedUntil string `json:"snoozed_until"`
						} `json:"occurrence"`
					} `json:"reminders"`
				} `json:"task"`
			}
			c.Assert(json.Unmarshal(r.Result, &wire), qt.IsNil)
			c.Assert(wire.Task.SnoozedUntil, qt.Equals, "2126-11-27T08:00:00Z")
			c.Assert(wire.Task.Reminders, qt.HasLen, 1)
			m := wire.Task.Reminders[0]
			c.Assert([]any{m.ID, m.RemindAt, m.State, m.Generation, m.BySnooze}, qt.DeepEquals,
				[]any{reminderA, "2126-11-27T08:00:00Z", "active", int64(1), true})
			c.Assert([]string{m.Occurrence.ID, m.Occurrence.State, m.Occurrence.DueAt, m.Occurrence.SnoozedUntil}, qt.DeepEquals,
				[]string{occurrenceA, "snoozed", "2126-11-27T08:00:00Z", "2126-11-27T08:00:00Z"})
		})
	}
}

// TestEndSnoozeAndAcknowledge sends tasks.end_snooze and
// reminders.acknowledge, and checks the commands they become. A reminder
// that alerts no more is left out of the task.
func TestEndSnoozeAndAcknowledge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	snoozed := snoozedTask(c, at.Add(time.Hour))
	ended, changed := snoozed.Reminders[0].EndSnooze(at)
	c.Assert(changed, qt.IsTrue)
	c.Assert(ended.Record().State, qt.Equals, domain.ReminderCanceled)
	var (
		gotEnd application.EndSnooze
		gotAck application.AcknowledgeReminder
	)
	fake.unsnooze = func(_ context.Context, cmd application.EndSnooze) (application.MutationResult, error) {
		gotEnd = cmd
		return applied(application.CommandEndSnooze, application.TaskEntity{Task: snoozed.Task, Reminders: []domain.Reminder{ended}}), nil
	}
	fake.ack = func(_ context.Context, cmd application.AcknowledgeReminder) (application.MutationResult, error) {
		gotAck = cmd
		return applied(application.CommandAcknowledgeReminder, snoozed), nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	ws, key, id := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey), mustParse(c, taskA,
		domain.ParseTaskID)

	r := p.call(1, ipc.MethodTasksEndSnooze, ipc.EndSnoozeParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA})
	c.Assert(gotEnd, qt.CmpEquals(cmpDomain), application.EndSnooze{Workspace: ws, Key: key, ID: id})
	res := result[ipc.MutationResult](c, r)
	c.Assert(res.Command, qt.Equals, ipc.MethodTasksEndSnooze)
	c.Assert(res.Task.SnoozedUntil.IsZero(), qt.IsTrue)
	c.Assert(res.Task.Reminders, qt.IsNil, qt.Commentf("a canceled reminder is left out"))
	c.Assert(string(r.Result), qt.Not(qt.Contains), `"reminders"`)

	r = p.call(2, ipc.MethodRemindersAcknowledge, ipc.AcknowledgeReminderParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, OccurrenceID: occurrenceA, Generation: 1,
	})
	c.Assert(gotAck, qt.CmpEquals(cmpDomain), application.AcknowledgeReminder{
		Workspace: ws, Key: key, ID: id, Alert: application.Alert{Occurrence: mustParse(c, occurrenceA, domain.ParseOccurrenceID), Generation: 1},
	})
	c.Assert(result[ipc.MutationResult](c, r).Command, qt.Equals, ipc.MethodRemindersAcknowledge)
}

// TestCompleteFromANotification sends tasks.complete with the occurrence
// of a notification and no revision. A stale action answers stale_action
// with the state that made it stale, and so does its replay.
func TestCompleteFromANotification(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	done := task(c, 1, "")
	var got []application.CompleteTask
	fake.complete = func(_ context.Context, cmd application.CompleteTask) (application.MutationResult, error) {
		got = append(got, cmd)
		res := applied(application.CommandCompleteTask, application.TaskEntity{Task: done})
		res.Outcome, res.Stale, res.Replayed = application.OutcomeStaleAction, string(domain.StatusCompleted), len(got) > 1
		return res, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	params := ipc.CompleteTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, OccurrenceID: occurrenceA, Generation: 3}

	r := p.call(1, ipc.MethodTasksComplete, params)
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.CompleteTask{{
		Workspace: mustParse(c, wsID, domain.ParseWorkspaceID), Key: mustParse(c, keyA, domain.ParseIdempotencyKey),
		ID:    mustParse(c, taskA, domain.ParseTaskID),
		Alert: application.Alert{Occurrence: mustParse(c, occurrenceA, domain.ParseOccurrenceID), Generation: 3},
	}})
	res := result[ipc.MutationResult](c, r)
	c.Assert([]any{res.Outcome, res.StaleState, res.Replayed}, qt.DeepEquals,
		[]any{ipc.Outcome("stale_action"), ipc.StaleState("completed"), false})
	c.Assert(string(r.Result), qt.Contains, `"stale_state":"completed"`)

	res = result[ipc.MutationResult](c, p.call(2, ipc.MethodTasksComplete, params))
	c.Assert([]any{res.Outcome, res.StaleState, res.Replayed}, qt.DeepEquals,
		[]any{ipc.Outcome("stale_action"), ipc.StaleState("completed"), true})

	fake.complete = func(context.Context, application.CompleteTask) (application.MutationResult, error) {
		return applied(application.CommandCompleteTask, application.TaskEntity{Task: done}), nil
	}
	r = p.call(3, ipc.MethodTasksComplete, ipc.CompleteTaskParams{
		WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ExpectedRevision: new(int64(1)),
	})
	c.Assert(string(r.Result), qt.Not(qt.Contains), `"stale_state"`, qt.Commentf("only a stale action has a stale state"))
}

// TestReminderMethodsCheckTheirParams sends malformed params. None of them
// reaches the command layer: the fake fails the test if one does.
func TestReminderMethodsCheckTheirParams(t *testing.T) {
	t.Parallel()
	ids := func(extra map[string]any) map[string]any {
		out := map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "id": taskA}
		maps.Copy(out, extra)
		return out
	}
	tests := []struct {
		name   string
		method string
		params map[string]any
		want   []ipc.FieldError
	}{
		{"snooze without until", ipc.MethodTasksSnooze, ids(nil), []ipc.FieldError{{
			Field: "until", Reason: "required",
			Message: "the until is required: the RFC 3339 instant the snooze ends, such as 2026-12-04T09:00:00+01:00",
		}}},
		{"snooze until no instant", ipc.MethodTasksSnooze, ids(map[string]any{"until": "2026-12-04 09:00"}), []ipc.FieldError{{
			Field: "until", Reason: "invalid_value", Message: "the instant must be RFC 3339 with an offset, such as 2026-12-04T14:30:00+01:00",
		}}},
		{
			"snooze with a bad occurrence",
			ipc.MethodTasksSnooze,
			ids(map[string]any{"until": "2026-12-04T09:00:00Z", "occurrence_id": "E-1", "generation": 1}),
			[]ipc.FieldError{{Field: "occurrence_id", Reason: "invalid_id", Message: "the occurrence_id must be a lowercase canonical UUID"}},
		},
		{"snooze with bad identifiers", ipc.MethodTasksSnooze, map[string]any{"workspace_id": "x", "until": "soon"}, []ipc.FieldError{
			{Field: "workspace_id", Reason: "invalid_id", Message: "the workspace_id must be a lowercase canonical UUID"},
			{Field: "idempotency_key", Reason: "required", Message: "the idempotency_key is required"},
			{Field: "id", Reason: "required", Message: "the id is required"},
			{Field: "until", Reason: "invalid_value", Message: "the instant must be RFC 3339 with an offset, such as 2026-12-04T14:30:00+01:00"},
		}},
		{
			"end snooze with a bad id", ipc.MethodTasksEndSnooze,
			map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "id": "T"},
			[]ipc.FieldError{{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"}},
		},
		{"acknowledge without an occurrence", ipc.MethodRemindersAcknowledge, ids(nil), []ipc.FieldError{
			{Field: "occurrence_id", Reason: "required", Message: "the occurrence_id is required"},
			{
				Field: "generation", Reason: "required",
				Message: "the generation is required: the one the notification carries with its occurrence, 1 or more",
			},
		}},
		{
			"complete with a revision and an occurrence",
			ipc.MethodTasksComplete,
			ids(map[string]any{"expected_revision": 2, "occurrence_id": occurrenceA, "generation": 1}),
			[]ipc.FieldError{{
				Field: "expected_revision", Reason: "invalid_value",
				Message: "a Complete action from a notification names its occurrence instead of a revision",
			}},
		},
		{
			"complete with a revision of 0 and an occurrence",
			ipc.MethodTasksComplete,
			ids(map[string]any{"expected_revision": 0, "occurrence_id": occurrenceA, "generation": 1}),
			[]ipc.FieldError{{
				Field: "expected_revision", Reason: "invalid_value",
				Message: "a Complete action from a notification names its occurrence instead of a revision",
			}},
		},
		{"complete without a revision", ipc.MethodTasksComplete, ids(nil), []ipc.FieldError{{
			Field: "expected_revision", Reason: "required",
			Message: "the expected_revision is required, unless occurrence_id and generation name the notification the action comes from",
		}}},
		{
			"complete with a bad occurrence",
			ipc.MethodTasksComplete,
			ids(map[string]any{"occurrence_id": "not-a-uuid", "generation": 1}),
			[]ipc.FieldError{{Field: "occurrence_id", Reason: "invalid_id", Message: "the occurrence_id must be a lowercase canonical UUID"}},
		},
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
		for i, method := range []string{ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge} {
			r := p.call(i+1, method, ids(map[string]any{"expected_revision": 1}))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("%s takes no revision", method))
		}
	})
}

// TestReminderMethodsAsAReadOnlyClient: an MCP client with the read scope
// is not offered the reminder methods, and each call it sends reaches the
// command layer as the client, whose refusal answers forbidden.
func TestReminderMethodsAsAReadOnlyClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	actor := asClient(c, fake, domain.ScopeRead)
	refuse := errx.ClassifyNew("the MCP client codex-personal does not have the write scope", application.ErrForbidden)
	fake.snooze = func(context.Context, application.SnoozeTask) (application.MutationResult, error) {
		return application.MutationResult{}, refuse
	}
	fake.unsnooze = func(context.Context, application.EndSnooze) (application.MutationResult, error) {
		return application.MutationResult{}, refuse
	}
	fake.ack = func(context.Context, application.AcknowledgeReminder) (application.MutationResult, error) {
		return application.MutationResult{}, refuse
	}
	p := connect(c, newServer(c, fake))

	hello := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))
	for _, m := range []string{ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge} {
		c.Assert(hello.Methods, qt.Not(qt.Contains), m)
	}
	calls := []struct {
		method string
		params any
	}{
		{ipc.MethodTasksSnooze, ipc.SnoozeTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, Until: "2026-12-04T09:00:00Z"}},
		{ipc.MethodTasksEndSnooze, ipc.EndSnoozeParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA}},
		{ipc.MethodRemindersAcknowledge, ipc.AcknowledgeReminderParams{
			WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, OccurrenceID: occurrenceA, Generation: 1,
		}},
	}
	for i, call := range calls {
		r := p.call(i+2, call.method, call.params)
		c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden, qt.Commentf("%s", call.method))
		c.Assert(r.Error.Message, qt.Equals, "the MCP client codex-personal does not have the write scope")
	}
	c.Assert(fake.actors, qt.CmpEquals(cmpDomain), []application.Actor{actor, actor, actor, actor},
		qt.Commentf("hello and every call run as the client, so the command layer applies its scopes"))
}
