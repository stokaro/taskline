package mcp_test

import (
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const (
	groupID = "cccccccc-0000-4000-8000-000000000001"
	afterID = "bbbbbbbb-0000-4000-8000-000000000009"
)

// TestMoveTool drives tasks_move under each MCP revision: the group and
// the place that reach the core, null for Inbox and for first kept apart
// from an absent place, IDs in lowercase, the answer against the output
// schema, and the key in answers and errors.
func TestMoveTool(t *testing.T) {
	t.Parallel()
	eachRevision(t, testMoveTool)
}

func testMoveTool(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "File me"})
	id := created.Task.ID
	const key = "aaaaaaaa-0000-4000-8000-00000000000f"

	moved := ok[mutation](c, b, mcp.ToolTasksMove, map[string]any{
		"id": id, "expected_revision": 1, "idempotency_key": key, "group_id": "CCCCCCCC-0000-4000-8000-000000000001",
		"after_id": nil,
	})
	c.Assert(moved.Command, qt.Equals, ipc.MethodTasksMove)
	c.Assert(moved.IdempotencyKey, qt.Equals, key)
	c.Assert([]any{moved.Task.GroupID, moved.Task.Revision}, qt.DeepEquals, []any{groupID, int64(2)})
	back := ok[mutation](c, b, mcp.ToolTasksMove, map[string]any{"id": id, "expected_revision": 2, "group_id": nil, "after_id": afterID})
	c.Assert(back.Task.GroupID, qt.Equals, "", qt.Commentf("null is Inbox"))

	e := failed(c, b, mcp.ToolTasksMove, map[string]any{"id": id, "expected_revision": 1, "idempotency_key": key, "group_id": nil})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.Current.Revision, qt.Equals, int64(3))
	c.Assert(e.IdempotencyKey, qt.Equals, key)

	calls, _, _ := core.snapshot()
	c.Assert(calls[1:3], qt.DeepEquals, []call{
		{ipc.MethodTasksMove, map[string]any{
			"workspace_id": wsID, "idempotency_key": key, "id": id, "expected_revision": float64(1),
			"group_id": groupID, "after_id": nil,
		}},
		{ipc.MethodTasksMove, map[string]any{
			"workspace_id": wsID, "idempotency_key": back.IdempotencyKey, "id": id, "expected_revision": float64(2),
			"group_id": nil, "after_id": afterID,
		}},
	})
	_, sent := calls[3].Params["after_id"]
	c.Assert(sent, qt.IsFalse, qt.Commentf("an absent place stays absent: last"))
}

// TestAnswersLeaveOutSortKeys reads a task whose core answers carry a
// sort_key through every tool that answers with a task, and through a
// revision conflict, which carries the stored task: no answer carries the
// key.
func TestAnswersLeaveOutSortKeys(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))
	id := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "File me"}).Task.ID
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
	}{
		{"create", mcp.ToolTasksCreate, map[string]any{"title": "And me"}},
		{"list", mcp.ToolTasksList, map[string]any{}},
		{"get", mcp.ToolTasksGet, map[string]any{"id": id}},
		{"move", mcp.ToolTasksMove, map[string]any{"id": id, "expected_revision": 1, "group_id": nil}},
		{"a revision conflict", mcp.ToolTasksMove, map[string]any{"id": id, "expected_revision": 1, "group_id": nil}},
	} {
		got := text(c, b.callTool(c, tc.tool, tc.args))
		c.Assert(got, qt.Contains, `"organization_assignment"`, qt.Commentf("%s answers with a task", tc.name))
		c.Assert(got, qt.Not(qt.Contains), "sort_key", qt.Commentf("%s", tc.name))
	}
}

// TestMoveToolArguments refuses a move without its group, which the input
// schema requires too, before any request reaches the core, and offers
// tasks_move only to a client that may move tasks.
func TestMoveToolArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	tests := []struct {
		args  map[string]any
		field string
	}{
		{map[string]any{"id": "x", "expected_revision": 1}, "group_id"},
		{map[string]any{"id": "x", "group_id": nil}, "expected_revision"},
		{map[string]any{"id": "x", "expected_revision": 1, "group_id": 7}, "group_id"},
		{map[string]any{"id": "x", "expected_revision": 1, "group_id": nil, "after_id": true}, "after_id"},
		{map[string]any{"id": "x", "expected_revision": 1, "group_id": nil, "before_id": "y"}, "before_id"},
	}
	for _, tc := range tests {
		e := failed(c, b, mcp.ToolTasksMove, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", tc.args))
		c.Assert(e.Fields, qt.HasLen, 1)
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field)
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
	b.list(c)
	c.Assert(b.tools[mcp.ToolTasksMove].InputSchema, qt.Not(qt.IsNil))
	conform(c, b.tools[mcp.ToolTasksMove].InputSchema, map[string]any{"id": groupID, "expected_revision": 1, "group_id": nil})

	ro := start(c, newCore(c, readOnly))
	c.Assert(slices.Contains(ro.list(c), mcp.ToolTasksMove), qt.IsFalse)
	noMove := slices.DeleteFunc(slices.Clone(readWrite), func(m string) bool { return m == ipc.MethodTasksMove })
	c.Assert(slices.Contains(start(c, newCore(c, noMove)).list(c), mcp.ToolTasksMove), qt.IsFalse,
		qt.Commentf("a core without tasks.move offers no tasks_move"))
}

// TestCreateToolPlacesTheTask creates a task in a group at a place: the
// arguments reach the core with their IDs in lowercase, null for after_id
// stays null, a create without them or with a null group sends neither,
// and an empty group_id is refused before it could read as Inbox.
func TestCreateToolPlacesTheTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	placed := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{
		"title": "Placed", "group_id": "CCCCCCCC-0000-4000-8000-000000000001", "after_id": "BBBBBBBB-0000-4000-8000-000000000009",
	})
	c.Assert(placed.Task.GroupID, qt.Equals, groupID)
	c.Assert(placed.Task.OrganizationAssignment, qt.Equals, ipc.OrganizationAssignment("inherited"))
	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "First in Inbox", "after_id": nil})
	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Last in Inbox"})
	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Null is Inbox", "group_id": nil})
	e := failed(c, b, mcp.ToolTasksCreate, map[string]any{"title": "No group found", "group_id": ""})
	c.Assert([]any{e.Code, len(e.Fields)}, qt.DeepEquals, []any{ipc.CodeValidationFailed, 1})
	c.Assert(e.Fields[0].Field, qt.Equals, "group_id")
	b.list(c)
	conform(c, b.tools[mcp.ToolTasksCreate].InputSchema, map[string]any{"title": "Null is Inbox", "group_id": nil})

	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 4, qt.Commentf("the empty group reaches no core"))
	c.Assert([]any{calls[0].Params["group_id"], calls[0].Params["after_id"]}, qt.DeepEquals, []any{groupID, afterID})
	first, sent := calls[1].Params["after_id"]
	c.Assert([]any{first, sent}, qt.DeepEquals, []any{nil, true}, qt.Commentf("null puts the task first"))
	for _, member := range []string{"group_id", "after_id"} {
		_, sent := calls[2].Params[member]
		c.Assert(sent, qt.IsFalse, qt.Commentf("%s is left out", member))
	}
	_, nullSent := calls[3].Params["group_id"]
	c.Assert(nullSent, qt.IsFalse, qt.Commentf("a null group is Inbox"))
}
