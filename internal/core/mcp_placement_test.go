package core_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestMCPFilesTasks has an agent file tasks on the real core with its
// write scope and no approval step: a task created in a group takes the
// group's organization, one placed first goes before it, a move to Inbox
// makes it personal, and a move back after the other task restores the
// organization and the order. A read, a list and the stored task of a
// revision conflict then carry the organization. The owner's manual list
// shows the order.
func TestMCPFilesTasks(t *testing.T) {
	t.Parallel()
	eachRevision(t, testMCPFilesTasks)
}

func testMCPFilesTasks(c *qt.C, rev string) {
	e := newClientEnv(c)
	e.register("codex-acme")
	a := e.agent("codex-acme", rev)

	var acme, work ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodOrganizationsCreate, ipc.CreateOrganizationParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-0000000000b1", Name: "Acme",
	}, &acme), qt.IsNil)
	org := acme.Organization.ID
	c.Assert(e.call(e.owner, ipc.MethodGroupsCreate, ipc.CreateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-0000000000b2", Name: "Work", OrganizationID: org,
	}, &work), qt.IsNil)
	group := work.Group.ID

	var report, mail ipc.MutationResult
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Draft the report", "group_id": group}, &report)
	c.Assert([]any{report.Task.GroupID, report.Task.OrganizationAssignment, report.Task.EffectiveOrganizationID},
		qt.DeepEquals, []any{group, ipc.OrganizationAssignment("inherited"), org})
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Read the mail", "group_id": group, "after_id": nil}, &mail)
	c.Assert([]string{report.Task.SortKey, mail.Task.SortKey}, qt.DeepEquals, []string{"", ""}, qt.Commentf("the bridge leaves out sort_key"))
	manual := func() []string {
		c.Helper()
		var page ipc.ListTasksResult
		c.Assert(e.call(e.owner, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: e.ws, GroupID: group, Order: "manual"}, &page),
			qt.IsNil)
		var titles []string
		for i := range page.Tasks {
			titles = append(titles, page.Tasks[i].Title)
		}
		return titles
	}
	c.Assert(manual(), qt.DeepEquals, []string{"Read the mail", "Draft the report"}, qt.Commentf("first"))

	var out, back ipc.MutationResult
	a.ok(c, mcp.ToolTasksMove, map[string]any{"id": report.Task.ID, "expected_revision": 1, "group_id": nil}, &out)
	c.Assert([]any{out.Task.GroupID, out.Task.EffectiveOrganizationID, out.Task.Revision}, qt.DeepEquals, []any{"", "", int64(2)},
		qt.Commentf("Inbox is personal"))
	a.ok(c, mcp.ToolTasksMove, map[string]any{
		"id": report.Task.ID, "expected_revision": 2, "group_id": group, "after_id": mail.Task.ID,
	}, &back)
	c.Assert([]any{back.Task.GroupID, back.Task.EffectiveOrganizationID}, qt.DeepEquals, []any{group, org})
	var got ipc.Task
	a.ok(c, mcp.ToolTasksGet, map[string]any{"id": report.Task.ID}, &got)
	c.Assert(got.EffectiveOrganizationID, qt.Equals, org, qt.Commentf("tasks_get"))
	var listed ipc.ListTasksResult
	a.ok(c, mcp.ToolTasksList, map[string]any{}, &listed)
	orgs := map[string]string{}
	for i := range listed.Tasks {
		orgs[listed.Tasks[i].ID] = listed.Tasks[i].EffectiveOrganizationID
	}
	c.Assert(orgs, qt.DeepEquals, map[string]string{report.Task.ID: org, mail.Task.ID: org}, qt.Commentf("tasks_list"))
	stale := a.fails(c, mcp.ToolTasksMove, map[string]any{"id": report.Task.ID, "expected_revision": 2, "group_id": group})
	c.Assert(stale.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert([]any{stale.Current.Revision, stale.Current.EffectiveOrganizationID}, qt.DeepEquals, []any{int64(3), org},
		qt.Commentf("the stored task of a conflict"))
	missing := a.fails(c, mcp.ToolTasksMove, map[string]any{"id": report.Task.ID, "expected_revision": 3})
	c.Assert(missing.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(missing.Fields[0].Field, qt.Equals, "group_id")
	elsewhere := a.fails(c, mcp.ToolTasksMove, map[string]any{
		"id": report.Task.ID, "expected_revision": 3, "group_id": nil, "after_id": mail.Task.ID,
	})
	c.Assert(elsewhere.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("the task to follow is in another list"))
	c.Assert(elsewhere.Fields[0].Field, qt.Equals, "after_id")
	c.Assert(manual(), qt.DeepEquals, []string{"Read the mail", "Draft the report"}, qt.Commentf("after the mail"))
}
