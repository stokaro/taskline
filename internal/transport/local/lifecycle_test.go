package local_test

import (
	"context"
	"maps"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestLifecycleMethods sends each lifecycle method and checks the command
// it becomes and the result it answers with.
func TestLifecycleMethods(t *testing.T) {
	t.Parallel()
	change := ipc.ChangeTaskParams{WorkspaceID: wsID, IdempotencyKey: keyA, ID: taskA, ExpectedRevision: 4}
	tests := []struct {
		method string
		params any
		want   domain.Transition
	}{
		{ipc.MethodTasksCancel, change, domain.Transition{Action: domain.ActionCancel}},
		{ipc.MethodTasksReopen, ipc.ReopenTaskParams{ChangeTaskParams: change}, domain.Transition{Action: domain.ActionReopen}},
		{
			ipc.MethodTasksReopen,
			ipc.ReopenTaskParams{ChangeTaskParams: change, Status: "waiting"},
			domain.Transition{Action: domain.ActionReopen, Status: domain.StatusWaiting},
		},
		{
			ipc.MethodTasksSetStatus,
			ipc.SetTaskStatusParams{ChangeTaskParams: change, Status: "in_progress"},
			domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusInProgress},
		},
		{ipc.MethodTasksArchive, change, domain.Transition{Action: domain.ActionArchive}},
		{ipc.MethodTasksUnarchive, change, domain.Transition{Action: domain.ActionUnarchive}},
		{ipc.MethodTasksDelete, change, domain.Transition{Action: domain.ActionDelete}},
		{ipc.MethodTasksRestore, change, domain.Transition{Action: domain.ActionRestore}},
	}
	for _, tc := range tests {
		t.Run(tc.method+"/"+string(tc.want.Status), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			changed := task(c, 1, "")
			var got application.TransitionTask
			fake.change = func(_ context.Context, cmd application.TransitionTask) (application.MutationResult, error) {
				got = cmd
				return application.MutationResult{
					Outcome: application.OutcomeApplied, CommandType: tc.method, CommitSeq: 9, Entity: application.TaskEntity{Task: changed},
					Affected: []application.Affected{{Kind: application.KindTask, ID: changed.ID().String(), Revision: 1}},
				}, nil
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			res := result[ipc.MutationResult](c, p.call(1, tc.method, tc.params))
			c.Assert(got, qt.CmpEquals(cmpDomain), application.TransitionTask{
				Workspace:        mustParse(c, wsID, domain.ParseWorkspaceID),
				Key:              mustParse(c, keyA, domain.ParseIdempotencyKey),
				ID:               mustParse(c, taskA, domain.ParseTaskID),
				ExpectedRevision: 4,
				Transition:       tc.want,
			})
			want := ipc.TaskOf(application.TaskEntity{Task: changed}, time.Time{})
			c.Assert(res, qt.DeepEquals, ipc.MutationResult{
				Outcome: "applied", Command: tc.method, CommitSeq: 9, Task: &want,
				Affected: []ipc.Affected{{Kind: "task", ID: changed.ID().String(), Revision: 1}},
			})
		})
	}
}

// TestLifecycleMethodsCheckTheirParams sends malformed params: every bad
// identifier is reported at once, a status where none belongs or an
// unknown member does not decode, and the errors of the command layer
// keep their codes.
func TestLifecycleMethodsCheckTheirParams(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	fake.change = func(_ context.Context, cmd application.TransitionTask) (application.MutationResult, error) {
		if err := cmd.Transition.Validate(); err != nil {
			return application.MutationResult{}, err
		}
		_, _, err := task(c, 1, "").Apply(cmd.Transition, at, owner(c).Principal)
		return application.MutationResult{}, err
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	for i, method := range []string{
		ipc.MethodTasksCancel, ipc.MethodTasksReopen, ipc.MethodTasksSetStatus, ipc.MethodTasksArchive,
		ipc.MethodTasksUnarchive, ipc.MethodTasksDelete, ipc.MethodTasksRestore,
	} {
		r := p.call(i+1, method, map[string]any{"workspace_id": "", "idempotency_key": "x", "id": "y", "expected_revision": 1})
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", method))
		c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
			{Field: "workspace_id", Reason: "required", Message: "the workspace_id is required"},
			{Field: "idempotency_key", Reason: "invalid_id", Message: "the idempotency_key must be a lowercase canonical UUID"},
			{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"},
		}, qt.Commentf("%s", method))
	}

	valid := map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "id": taskA, "expected_revision": 1}
	with := func(k string, v any) map[string]any {
		out := map[string]any{k: v}
		maps.Copy(out, valid)
		return out
	}
	for i, method := range []string{ipc.MethodTasksCancel, ipc.MethodTasksArchive, ipc.MethodTasksDelete} {
		r := p.call(20+i, method, with("status", "open"))
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("%s takes no status", method))
	}
	r := p.call(30, ipc.MethodTasksReopen, with("surprise", true))
	c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*")

	r = p.call(31, ipc.MethodTasksSetStatus, valid)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "status", Reason: "required", Message: "set_status needs the status to set"},
	})
	r = p.call(32, ipc.MethodTasksReopen, with("status", "completed"))
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "status", Reason: "invalid_value", Message: "the status must be open, in_progress or waiting"},
	})
	r = p.call(33, ipc.MethodTasksReopen, with("status", "waiting"))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{{
		Field: "status", Reason: "invalid_transition",
		Message: "the task is open, not completed or canceled; set its status instead",
	}})
}

func TestListScopesAndStatuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	var got []application.ListTasks
	fake.list = func(_ context.Context, q application.ListTasks) (application.TaskPage, error) {
		got = append(got, q)
		return application.TaskPage{}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	page := result[ipc.ListTasksResult](c, p.call(1, ipc.MethodTasksList, ipc.ListTasksParams{
		WorkspaceID: wsID, Scope: "deleted", Statuses: []ipc.Status{"completed", "open"},
	}))
	c.Assert(page.Tasks, qt.HasLen, 0)
	result[ipc.ListTasksResult](c, p.call(2, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}))
	c.Assert(got, qt.HasLen, 2)
	c.Assert(got[0].Visibility, qt.Equals, domain.VisibilityDeleted)
	c.Assert(got[0].Statuses, qt.DeepEquals, []domain.Status{domain.StatusCompleted, domain.StatusOpen})
	c.Assert(got[1].Visibility, qt.Equals, domain.Visibility(""), qt.Commentf("the command layer applies the default"))
	c.Assert(got[1].Statuses, qt.IsNil)

	r := p.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID, "statuses": "open"})
	c.Assert(r.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("statuses is a list"))
}
