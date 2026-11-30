package mcp_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestUpdateTool drives tasks_update under each MCP revision: the
// arguments that reach the core, where an absent argument stays absent,
// null stays null and false stays false; the answer against the output
// schema; and the key in answers and errors.
func TestUpdateTool(t *testing.T) {
	t.Parallel()
	eachRevision(t, testUpdateTool)
}

func testUpdateTool(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Edit me", "details": "Long.", "pinned": true})
	c.Assert(created.Task.Pinned, qt.IsTrue)
	id := created.Task.ID
	const key = "aaaaaaaa-0000-4000-8000-00000000000e"

	edited := ok[mutation](c, b, mcp.ToolTasksUpdate, map[string]any{
		"id": id, "expected_revision": 1, "idempotency_key": key, "title": "Edited", "details": nil, "pinned": false,
	})
	c.Assert(edited.Command, qt.Equals, ipc.MethodTasksUpdate)
	c.Assert(edited.IdempotencyKey, qt.Equals, key)
	c.Assert([]any{edited.Task.Title, edited.Task.Details, edited.Task.Pinned, edited.Task.Revision}, qt.DeepEquals,
		[]any{"Edited", "", false, int64(2)})
	urgent := ok[mutation](c, b, mcp.ToolTasksUpdate, map[string]any{"id": id, "expected_revision": 2, "urgency": "urgent"})
	c.Assert(urgent.Task.Urgency, qt.Equals, ipc.Urgency("urgent"))
	c.Assert(urgent.IdempotencyKey, qt.Matches, `[0-9a-f-]{36}`, qt.Commentf("the bridge made a key and returns it"))

	e := failed(c, b, mcp.ToolTasksUpdate, map[string]any{"id": id, "expected_revision": 1, "idempotency_key": key, "title": "Late"})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.Current.Revision, qt.Equals, int64(3))
	c.Assert(e.IdempotencyKey, qt.Equals, key)
	e = failed(c, b, mcp.ToolTasksUpdate, map[string]any{"id": id, "expected_revision": 3, "title": nil})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("the core refuses to clear the title"))

	calls, _, _ := core.snapshot()
	c.Assert(calls[0], qt.DeepEquals, call{ipc.MethodTasksCreate, map[string]any{
		"workspace_id": wsID, "idempotency_key": created.IdempotencyKey, "title": "Edit me", "details": "Long.", "pinned": true,
	}})
	c.Assert(calls[1:3], qt.DeepEquals, []call{
		{ipc.MethodTasksUpdate, map[string]any{
			"workspace_id": wsID, "idempotency_key": key, "id": id, "expected_revision": float64(1),
			"title": "Edited", "details": nil, "pinned": false,
		}},
		{ipc.MethodTasksUpdate, map[string]any{
			"workspace_id": wsID, "idempotency_key": urgent.IdempotencyKey, "id": id, "expected_revision": float64(2),
			"urgency": "urgent",
		}},
	})
	c.Assert(calls[4].Params["title"], qt.IsNil)
	_, sent := calls[4].Params["title"]
	c.Assert(sent, qt.IsTrue, qt.Commentf("a null title goes to the core, which refuses it"))

	proof := map[string]any{"evidence_id": "aaaaaaaa-0000-4000-8000-00000000000f", "revision": float64(4)}
	deadline := map[string]any{"kind": "date", "date": "2026-12-12", "time_zone": "UTC"}
	ok[mutation](c, b, mcp.ToolTasksUpdate, map[string]any{
		"id": id, "expected_revision": 3, "deadline": deadline, "deadline_evidence": proof,
	})
	calls, _, _ = core.snapshot()
	c.Assert(calls[5].Params["deadline_evidence"], qt.DeepEquals, proof)
	c.Assert(calls[5].Params["deadline"], qt.DeepEquals, deadline)
}

// TestUpdateToolArguments refuses what the input schema refuses before any
// request reaches the core, and leaves the pin out of a create that does
// not ask for it.
func TestUpdateToolArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	tests := []struct {
		args  map[string]any
		field string
	}{
		{map[string]any{"id": "x"}, "expected_revision"},
		{map[string]any{"id": "x", "expected_revision": 1, "pinned": "yes"}, "pinned"},
		{map[string]any{"id": "x", "expected_revision": 1, "details": 7}, "details"},
		{map[string]any{"id": "x", "expected_revision": 1, "status": "open"}, "status"},
	}
	for _, tc := range tests {
		e := failed(c, b, mcp.ToolTasksUpdate, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", tc.args))
		c.Assert(e.Fields, qt.HasLen, 1)
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field)
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)

	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Not pinned", "pinned": false})
	calls, _, _ = core.snapshot()
	_, sent := calls[0].Params["pinned"]
	c.Assert(sent, qt.IsFalse, qt.Commentf("false is the default and is left out"))
	c.Assert(b.tools[mcp.ToolTasksUpdate].Description, qt.Contains, "keeps the ones you leave out")
}
