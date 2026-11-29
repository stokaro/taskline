package mcp_test

import (
	"encoding/json/v2"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestDeadlineArguments drives the deadline argument of tasks_create and
// tasks_update: it reaches the core as the agent wrote it, null included,
// and the answer, with the deadline the core read back, fits the output
// schema. A member the deadline does not have is named the way the core
// names fields.
func TestDeadlineArguments(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		core := newCore(c, readWrite)
		b := startAt(c, core, rev)
		date := map[string]any{"kind": "date", "date": "2026-12-04", "time_zone": "Europe/Prague"}
		created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Due", "deadline": date})
		c.Assert(created.Task.Deadline, qt.Equals, ipc.Deadline{Kind: "date", Date: "2026-12-04", TimeZone: "Europe/Prague"})
		at := map[string]any{"kind": "datetime", "at": "2026-12-04T14:30:00+01:00", "time_zone": "Europe/Prague"}
		moved := ok[mutation](c, b, mcp.ToolTasksUpdate, map[string]any{"id": created.Task.ID, "expected_revision": 1, "deadline": at})
		c.Assert(moved.Task.Deadline.Kind, qt.Equals, ipc.DeadlineKind("datetime"))
		cleared := ok[mutation](c, b, mcp.ToolTasksUpdate, map[string]any{"id": created.Task.ID, "expected_revision": 2, "deadline": nil})
		c.Assert(cleared.Task.Deadline, qt.Equals, ipc.Deadline{Kind: "none"})

		calls, _, _ := core.snapshot()
		c.Assert(calls, qt.HasLen, 3)
		c.Assert(calls[0].Params["deadline"], qt.DeepEquals, date)
		c.Assert(calls[1].Params["deadline"], qt.DeepEquals, at)
		v, sent := calls[2].Params["deadline"]
		c.Assert([]any{v, sent}, qt.DeepEquals, []any{nil, true}, qt.Commentf("null removes the deadline"))

		for _, tc := range []struct {
			deadline any
			field    string
		}{
			{map[string]any{"kind": "date", "date": "2026-12-04", "zone": "UTC"}, "deadline.zone"},
			{map[string]any{"kind": "date", "date": 20261204}, "deadline.date"},
			{"2026-12-04", "deadline"},
		} {
			e := failed(c, b, mcp.ToolTasksUpdate, map[string]any{"id": created.Task.ID, "expected_revision": 3, "deadline": tc.deadline})
			c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", tc.deadline))
			c.Assert(e.Fields, qt.HasLen, 1)
			c.Assert(e.Fields[0].Field, qt.Equals, tc.field)
		}
		calls, _, _ = core.snapshot()
		c.Assert(calls, qt.HasLen, 3, qt.Commentf("nothing undecodable reaches the core"))
	})
}

// TestDeadlineSchemas: the argument offers each shape of a deadline, with
// the zone required for every one but none, and null only where a
// deadline can be removed.
func TestDeadlineSchemas(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))
	b.list(c)
	// shapes lists the type and the required members of each variant.
	shapes := func(tool string) [][]string {
		raw, err := json.Marshal(b.tools[tool].InputSchema)
		c.Assert(err, qt.IsNil)
		var input struct {
			Properties struct {
				Deadline struct {
					OneOf []struct {
						Type     string   `json:"type"`
						Required []string `json:"required"`
					} `json:"oneOf"`
				} `json:"deadline"`
			} `json:"properties"`
		}
		c.Assert(json.Unmarshal(raw, &input), qt.IsNil)
		var out [][]string
		for _, v := range input.Properties.Deadline.OneOf {
			out = append(out, append([]string{v.Type}, v.Required...))
		}
		return out
	}
	create := [][]string{
		{"object", "kind"},
		{"object", "kind", "date", "time_zone"},
		{"object", "kind", "at", "time_zone"},
		{"object", "kind", "local", "time_zone"},
	}
	c.Assert(shapes(mcp.ToolTasksCreate), qt.DeepEquals, create)
	c.Assert(shapes(mcp.ToolTasksUpdate), qt.DeepEquals, append(create, []string{"null"}))
}
