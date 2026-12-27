package mcp_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestLifecycleTools drives tasks_cancel and tasks_reopen under each MCP
// revision: what reaches the core, the answers against the output schema,
// the key in answers and errors, and lowercase UUIDs.
func TestLifecycleTools(t *testing.T) {
	t.Parallel()
	eachRevision(t, testLifecycleTools)
}

func testLifecycleTools(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	id := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Cancel me"}).Task.ID
	const key = "aaaaaaaa-0000-4000-8000-00000000000c"

	canceled := ok[mutation](c, b, mcp.ToolTasksCancel, map[string]any{
		"id": strings.ToUpper(id), "expected_revision": 1, "idempotency_key": strings.ToUpper(key),
	})
	c.Assert(canceled.Task.Status, qt.Equals, ipc.Status("canceled"))
	c.Assert(canceled.Command, qt.Equals, ipc.MethodTasksCancel)
	c.Assert(canceled.IdempotencyKey, qt.Equals, key)

	reopened := ok[mutation](c, b, mcp.ToolTasksReopen, map[string]any{"id": id, "expected_revision": 2, "status": "in_progress"})
	c.Assert(reopened.Task.Status, qt.Equals, ipc.Status("in_progress"))
	c.Assert(reopened.Task.ActivationSeq, qt.Equals, int64(2))
	c.Assert(reopened.IdempotencyKey, qt.Matches, `[0-9a-f-]{36}`, qt.Commentf("the bridge made a key and returns it"))
	again := ok[mutation](c, b, mcp.ToolTasksReopen, map[string]any{"id": id, "expected_revision": 3})
	c.Assert(again.Task.Status, qt.Equals, ipc.Status("open"), qt.Commentf("without a status the task reopens as open"))

	e := failed(c, b, mcp.ToolTasksCancel, map[string]any{"id": id, "expected_revision": 1, "idempotency_key": key})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.Current.Revision, qt.Equals, int64(4))
	c.Assert(e.IdempotencyKey, qt.Equals, key, qt.Commentf("an error carries the key"))
	e = failed(c, b, mcp.ToolTasksReopen, map[string]any{"id": id, "expected_revision": 4, "status": "completed"})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.IdempotencyKey, qt.Not(qt.Equals), "")

	calls, _, _ := core.snapshot()
	c.Assert(calls[1:4], qt.DeepEquals, []call{
		{ipc.MethodTasksCancel, map[string]any{
			"workspace_id": wsID, "idempotency_key": key, "id": id, "expected_revision": float64(1),
		}},
		{ipc.MethodTasksReopen, map[string]any{
			"workspace_id": wsID, "idempotency_key": reopened.IdempotencyKey, "id": id, "expected_revision": float64(2),
			"status": "in_progress",
		}},
		{ipc.MethodTasksReopen, map[string]any{
			"workspace_id": wsID, "idempotency_key": again.IdempotencyKey, "id": id, "expected_revision": float64(3),
		}},
	})
}

// TestLifecycleToolArguments refuses what the input schemas refuse before
// any request reaches the core.
func TestLifecycleToolArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	tests := []struct {
		tool  string
		args  map[string]any
		field string
	}{
		{mcp.ToolTasksCancel, map[string]any{"id": "x", "expected_revision": 1.5}, "expected_revision"},
		{mcp.ToolTasksCancel, map[string]any{"id": "x", "expected_revision": 1, "status": "open"}, "status"},
		{mcp.ToolTasksReopen, map[string]any{"id": "x", "expected_revision": 1, "status": 7}, "status"},
		{mcp.ToolTasksReopen, map[string]any{"id": "x", "expected_revision": 1, "to": "open"}, "to"},
	}
	for _, tc := range tests {
		e := failed(c, b, tc.tool, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s %v", tc.tool, tc.args))
		c.Assert(e.Fields, qt.HasLen, 1)
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field)
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
}

// TestToolAnnotations checks the hints of every tool against what it
// does: reads, groups_list and context_get among them, are read-only; a
// change of an existing task, a park among them, is destructive, and a
// lifecycle change is idempotent, since a repeat with the same key or at
// the new revision changes nothing more. A resume only points the current
// context elsewhere.
func TestToolAnnotations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))
	c.Assert(b.list(c), qt.DeepEquals, readWriteTools)
	for name, tool := range b.tools {
		a := tool.Annotations
		c.Assert(a, qt.IsNotNil, qt.Commentf("%s", name))
		c.Assert(a.OpenWorldHint, qt.IsNotNil)
		c.Assert(*a.OpenWorldHint, qt.Equals, name == mcp.ToolSourcesRefresh, qt.Commentf("%s", name))
		switch name {
		case mcp.ToolTasksList, mcp.ToolTasksGet, mcp.ToolTasksSearch, mcp.ToolGroupsList, mcp.ToolContextGet,
			mcp.ToolSourcesList, mcp.ToolSourcesRuns, mcp.ToolProposalsList, mcp.ToolContextItemsGet, mcp.ToolContextItemsList,
			mcp.ToolReviewsList, mcp.ToolContextChanges:
			c.Assert(a.ReadOnlyHint, qt.IsTrue, qt.Commentf("%s", name))
		case mcp.ToolTasksCreate:
			c.Assert([]any{a.ReadOnlyHint, *a.DestructiveHint, a.IdempotentHint}, qt.DeepEquals, []any{false, false, false})
		case mcp.ToolContextResume, mcp.ToolContextItemsRecord, mcp.ToolReviewsSet, mcp.ToolContextFeedback, mcp.ToolContextMarkSeen:
			c.Assert([]any{a.ReadOnlyHint, *a.DestructiveHint, a.IdempotentHint}, qt.DeepEquals, []any{false, false, true})
		case mcp.ToolTasksSnooze:
			// A snooze loses no planned alert, and with for or the default
			// a repeat names a later end.
			c.Assert([]any{a.ReadOnlyHint, *a.DestructiveHint, a.IdempotentHint}, qt.DeepEquals, []any{false, false, false})
		default:
			c.Assert(a.ReadOnlyHint, qt.IsFalse, qt.Commentf("%s", name))
			c.Assert(a.DestructiveHint, qt.IsNotNil)
			c.Assert(*a.DestructiveHint, qt.IsTrue, qt.Commentf("%s", name))
			c.Assert(a.IdempotentHint, qt.IsTrue, qt.Commentf("%s", name))
		}
	}

	// A read-only client is offered neither lifecycle tool.
	ro := start(c, newCore(c, readOnly))
	c.Assert(ro.list(c), qt.DeepEquals, readOnlyTools)
}
