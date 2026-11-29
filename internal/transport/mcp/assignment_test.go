package mcp_test

import (
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestAssignTool drives tasks_assign_organization under each MCP revision:
// the assignment that reaches the core, an organization ID in lowercase,
// an absent organization for a personal task, the answer against the
// output schema, and the key in answers and errors.
func TestAssignTool(t *testing.T) {
	t.Parallel()
	eachRevision(t, testAssignTool)
}

func testAssignTool(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	id := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Assign me"}).Task.ID
	const key = "aaaaaaaa-0000-4000-8000-00000000000e"

	assigned := ok[mutation](c, b, mcp.ToolTasksAssignOrganization, map[string]any{
		"id": id, "expected_revision": 1, "idempotency_key": key, "organization_assignment": "explicit",
		"organization_id": "DDDDDDDD-0000-4000-8000-000000000001",
	})
	c.Assert(assigned.Command, qt.Equals, ipc.MethodTasksAssignOrganization)
	c.Assert(assigned.IdempotencyKey, qt.Equals, key)
	c.Assert([]any{assigned.Task.OrganizationAssignment, assigned.Task.OrganizationID, assigned.Task.Revision}, qt.DeepEquals,
		[]any{ipc.OrganizationAssignment("explicit"), orgID, int64(2)})
	personal := ok[mutation](c, b, mcp.ToolTasksAssignOrganization, map[string]any{
		"id": id, "expected_revision": 2, "organization_assignment": "explicit",
	})
	c.Assert(personal.Task.OrganizationID, qt.Equals, "", qt.Commentf("explicit without an organization is personal"))
	inherited := ok[mutation](c, b, mcp.ToolTasksAssignOrganization, map[string]any{
		"id": id, "expected_revision": 3, "organization_assignment": "inherited",
	})
	c.Assert(inherited.Task.OrganizationAssignment, qt.Equals, ipc.OrganizationAssignment("inherited"))

	e := failed(c, b, mcp.ToolTasksAssignOrganization, map[string]any{
		"id": id, "expected_revision": 1, "idempotency_key": key, "organization_assignment": "inherited",
	})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.Current.Revision, qt.Equals, int64(4))
	c.Assert(e.IdempotencyKey, qt.Equals, key)

	calls, _, _ := core.snapshot()
	c.Assert(calls[1:4], qt.DeepEquals, []call{
		{ipc.MethodTasksAssignOrganization, map[string]any{
			"workspace_id": wsID, "idempotency_key": key, "id": id, "expected_revision": float64(1),
			"organization_assignment": "explicit", "organization_id": orgID,
		}},
		{ipc.MethodTasksAssignOrganization, map[string]any{
			"workspace_id": wsID, "idempotency_key": personal.IdempotencyKey, "id": id, "expected_revision": float64(2),
			"organization_assignment": "explicit",
		}},
		{ipc.MethodTasksAssignOrganization, map[string]any{
			"workspace_id": wsID, "idempotency_key": inherited.IdempotencyKey, "id": id, "expected_revision": float64(3),
			"organization_assignment": "inherited",
		}},
	})
}

// TestAssignToolArguments refuses an assignment the input schema refuses
// too before any request reaches the core: no assignment, and an empty or
// null organization, which the core would read as personal. The tool is
// offered only to a client that may assign organizations.
func TestAssignToolArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	tests := []struct {
		args  map[string]any
		field string
	}{
		{map[string]any{"id": "x", "expected_revision": 1}, "organization_assignment"},
		{map[string]any{"id": "x", "organization_assignment": "explicit"}, "expected_revision"},
		{map[string]any{"id": "x", "expected_revision": 1, "organization_assignment": "explicit", "organization_id": ""}, "organization_id"},
		{map[string]any{"id": "x", "expected_revision": 1, "organization_assignment": "explicit", "organization_id": nil}, "organization_id"},
		{map[string]any{"id": "x", "expected_revision": 1, "organization_assignment": 7}, "organization_assignment"},
		{map[string]any{"id": "x", "expected_revision": 1, "organization_assignment": "explicit", "group_id": "y"}, "group_id"},
	}
	b.list(c)
	schema := b.tools[mcp.ToolTasksAssignOrganization].InputSchema
	for _, tc := range tests {
		e := failed(c, b, mcp.ToolTasksAssignOrganization, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", tc.args))
		c.Assert(e.Fields, qt.HasLen, 1)
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field)
		c.Assert(resolve(c, schema).Validate(tc.args), qt.IsNotNil, qt.Commentf("the input schema accepts %v", tc.args))
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
	conform(c, schema, map[string]any{"id": orgID, "expected_revision": 1, "organization_assignment": "inherited"})

	c.Assert(slices.Contains(start(c, newCore(c, readOnly)).list(c), mcp.ToolTasksAssignOrganization), qt.IsFalse)
	noAssign := slices.DeleteFunc(slices.Clone(readWrite), func(m string) bool { return m == ipc.MethodTasksAssignOrganization })
	c.Assert(slices.Contains(start(c, newCore(c, noAssign)).list(c), mcp.ToolTasksAssignOrganization), qt.IsFalse,
		qt.Commentf("a core without tasks.assign_organization offers no tasks_assign_organization"))
}
