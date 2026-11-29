package local_test

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// taskB is a second task ID for the after_id member.
const taskB = "bbbbbbbb-0000-4000-8000-000000000002"

// TestMoveMethod sends tasks.move with each target and placement and
// checks the command it becomes and the result: the task with its place
// and its effective organization.
func TestMoveMethod(t *testing.T) {
	t.Parallel()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":4`
	tests := []struct {
		name   string
		params string
		group  string
		after  domain.Patch[domain.TaskID]
	}{
		{"to Inbox, last", `{` + change + `,"group_id":null}`, "", domain.Patch[domain.TaskID]{}},
		{"to a group, first", `{` + change + `,"group_id":"` + groupA + `","after_id":null}`, groupA, domain.Clear[domain.TaskID]()},
		{
			"to a group, after a task", `{` + change + `,"group_id":"` + groupA + `","after_id":"` + taskB + `"}`, groupA,
			domain.Set(domain.TaskID{}),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			org := mustParse(c, orgA, domain.ParseOrganizationID)
			moved := task(c, 1, "")
			var got application.MoveTask
			fake.move = func(_ context.Context, cmd application.MoveTask) (application.MutationResult, error) {
				got = cmd
				return application.MutationResult{
					Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksMove, CommitSeq: 9,
					Entity: application.TaskEntity{Task: moved, Organization: org},
				}, nil
			}
			p := connect(c, newServer(c, fake))
			p.hello()

			res := result[ipc.MutationResult](c, p.call(1, ipc.MethodTasksMove, jsontext.Value(tc.params)))
			want := application.MoveTask{
				Workspace:        mustParse(c, wsID, domain.ParseWorkspaceID),
				Key:              mustParse(c, keyA, domain.ParseIdempotencyKey),
				ID:               mustParse(c, taskA, domain.ParseTaskID),
				ExpectedRevision: 4,
				After:            tc.after,
			}
			if tc.group != "" {
				want.Group = mustParse(c, tc.group, domain.ParseGroupID)
			}
			if _, ok := tc.after.Value(); ok {
				want.After = domain.Set(mustParse(c, taskB, domain.ParseTaskID))
			}
			c.Assert(got, qt.CmpEquals(cmpDomain), want)
			c.Assert(res.Task, qt.IsNotNil)
			c.Assert(res.Task.EffectiveOrganizationID, qt.Equals, orgA)
			c.Assert(res.Task.SortKey, qt.Equals, string(moved.SortKey()))
			c.Assert(res.Task.OrganizationAssignment, qt.Equals, ipc.OrganizationAssignment("inherited"))
		})
	}
}

// TestMoveMethodChecksItsParams sends tasks.move params that are wrong: the
// target is required, every bad identifier is reported at once, and an
// unknown member does not decode. None reaches the command layer.
func TestMoveMethodChecksItsParams(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := connect(c, newServer(c, newFake(c)))
	p.hello()
	fields := func(r ipc.Response) [][2]string {
		c.Helper()
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		var got [][2]string
		for _, fe := range r.Error.Data.Fields {
			got = append(got, [2]string{fe.Field, fe.Reason})
		}
		return got
	}
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":4`
	r := p.call(1, ipc.MethodTasksMove, jsontext.Value(`{`+change+`}`))
	c.Assert(fields(r), qt.DeepEquals, [][2]string{{"group_id", "required"}})
	r = p.call(2, ipc.MethodTasksMove, jsontext.Value(`{"workspace_id":"bogus","idempotency_key":"bogus","id":"bogus",`+
		`"expected_revision":4,"group_id":"bogus","after_id":"bogus"}`))
	c.Assert(fields(r), qt.DeepEquals, [][2]string{
		{"workspace_id", "invalid_id"},
		{"idempotency_key", "invalid_id"},
		{"id", "invalid_id"},
		{"group_id", "invalid_id"},
		{"after_id", "invalid_id"},
	})
	r = p.call(3, ipc.MethodTasksMove, jsontext.Value(`{`+change+`,"group_id":null,"surprise":true}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Message, qt.Matches, `the params do not match the method: .*surprise.*`)
}

// TestCreateTakesThePlace sends tasks.create with a group and a placement:
// the command carries them, an absent group is Inbox and an absent
// after_id places the task last. Bad identifiers are reported with the
// other invalid members.
func TestCreateTakesThePlace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	var got []application.CreateTask
	fake.create = func(_ context.Context, cmd application.CreateTask) (application.MutationResult, error) {
		got = append(got, cmd)
		return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksCreate}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","title":"Placed"`
	for i, params := range []string{
		`{` + base + `}`,
		`{` + base + `,"group_id":"` + groupA + `","after_id":null}`,
		`{` + base + `,"after_id":"` + taskB + `"}`,
	} {
		result[ipc.MutationResult](c, p.call(i+1, ipc.MethodTasksCreate, jsontext.Value(params)))
	}
	c.Assert(got, qt.HasLen, 3)
	c.Check(got[0].Group.IsZero(), qt.IsTrue)
	c.Check(got[0].After.IsZero(), qt.IsTrue)
	c.Check(got[1].Group, qt.Equals, mustParse(c, groupA, domain.ParseGroupID))
	c.Check(got[1].After.Cleared(), qt.IsTrue)
	after, ok := got[2].After.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(after, qt.Equals, mustParse(c, taskB, domain.ParseTaskID))

	r := p.call(9, ipc.MethodTasksCreate, jsontext.Value(`{`+base+`,"group_id":"bogus","after_id":"bogus","urgency":"soon"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	var fields [][2]string
	for _, fe := range r.Error.Data.Fields {
		fields = append(fields, [2]string{fe.Field, fe.Reason})
	}
	c.Assert(fields, qt.DeepEquals, [][2]string{{"group_id", "invalid_id"}, {"after_id", "invalid_id"}, {"urgency", "invalid_value"}})
	c.Assert(got, qt.HasLen, 3, qt.Commentf("the command layer saw the request"))
}

// TestListTakesTheList sends tasks.list for Inbox, for a group with its
// subgroups and in manual order, and checks the query each one becomes.
func TestListTakesTheList(t *testing.T) {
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
	result[ipc.ListTasksResult](c, p.call(1, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID, Inbox: true, Order: "manual"}))
	result[ipc.ListTasksResult](c, p.call(2, ipc.MethodTasksList, ipc.ListTasksParams{
		WorkspaceID: wsID, GroupID: groupA, IncludeSubgroups: true,
	}))
	c.Assert(got, qt.HasLen, 2)
	c.Check([...]any{got[0].Inbox, got[0].Group.IsZero(), got[0].Subgroups, got[0].Order}, qt.Equals,
		[...]any{true, true, false, application.OrderManual})
	c.Check([...]any{got[1].Inbox, got[1].Group, got[1].Subgroups, got[1].Order}, qt.Equals,
		[...]any{false, mustParse(c, groupA, domain.ParseGroupID), true, application.ListOrder("")})

	r := p.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID, "group_id": "bogus"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.HasLen, 1)
	c.Assert([2]string{r.Error.Data.Fields[0].Field, r.Error.Data.Fields[0].Reason}, qt.Equals, [2]string{"group_id", "invalid_id"})
	c.Assert(got, qt.HasLen, 2, qt.Commentf("the command layer saw the request"))
	// The command layer checks the order, as it checks the scope.
	result[ipc.ListTasksResult](c, p.call(4, ipc.MethodTasksList, map[string]any{"workspace_id": wsID, "order": "priority"}))
	c.Assert(got, qt.HasLen, 3)
	c.Assert(got[2].Order, qt.Equals, application.ListOrder("priority"))
}
