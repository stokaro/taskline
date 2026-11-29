package core_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestMCPDeadlinesOnTheCore sets deadlines through the bridge against the
// real core, with its zone database: a date in a zone ahead of UTC, a
// local time a clock change repeats, which the core refuses with both
// instants, and one of them sent back as the instant.
func TestMCPDeadlinesOnTheCore(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		e := newClientEnv(c)
		e.register("codex-personal")
		a := e.agent("codex-personal", rev)

		var created ipc.MutationResult
		a.ok(c, mcp.ToolTasksCreate, map[string]any{
			"title": "Renew the lease", "deadline": map[string]any{"kind": "date", "date": "2026-12-04", "time_zone": "Pacific/Kiritimati"},
		}, &created)
		c.Assert(created.Task.Deadline, qt.Equals, ipc.Deadline{Kind: "date", Date: "2026-12-04", TimeZone: "Pacific/Kiritimati"})
		c.Assert(created.Task.OverdueAt, qt.Equals, time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), qt.Commentf("midnight at +14:00"))
		var got ipc.Task
		a.ok(c, mcp.ToolTasksGet, map[string]any{"id": created.Task.ID}, &got)
		c.Assert(got.Deadline, qt.Equals, created.Task.Deadline)

		repeated := map[string]any{"kind": "datetime", "local": "2026-10-25T02:30", "time_zone": "Europe/Prague"}
		e2 := a.fails(c, mcp.ToolTasksUpdate, map[string]any{"id": got.ID, "expected_revision": 1, "deadline": repeated})
		c.Assert(e2.Code, qt.Equals, ipc.CodeValidationFailed)
		c.Assert(e2.Fields, qt.HasLen, 1)
		c.Assert([]string{e2.Fields[0].Field, e2.Fields[0].Reason}, qt.DeepEquals, []string{"deadline.local", "ambiguous_time"})
		c.Assert(e2.Fields[0].Candidates, qt.HasLen, 2)
		later := e2.Fields[0].Candidates[1]
		c.Assert(later.Format(time.RFC3339), qt.Equals, "2026-10-25T02:30:00+01:00")

		var moved ipc.MutationResult
		a.ok(c, mcp.ToolTasksUpdate, map[string]any{
			"id": got.ID, "expected_revision": 1,
			"deadline": map[string]any{"kind": "datetime", "at": later.Format(time.RFC3339), "time_zone": "Europe/Prague"},
		}, &moved)
		c.Assert(moved.Task.Deadline.At, qt.Equals, time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC))
		c.Assert(moved.Task.OverdueAt, qt.Equals, moved.Task.Deadline.At)

		var cleared ipc.MutationResult
		a.ok(c, mcp.ToolTasksUpdate, map[string]any{"id": got.ID, "expected_revision": 2, "deadline": nil}, &cleared)
		c.Assert(cleared.Task.Deadline, qt.Equals, ipc.Deadline{Kind: "none"})
		c.Assert(cleared.Task.OverdueAt.IsZero(), qt.IsTrue)
	})
}

// TestMCPUpdateReportsEveryInvalidMember sends an edit whose task ID does
// not parse through the bridge: the core reports the ID with every other
// invalid member, so an agent fixes all of them in one round.
func TestMCPUpdateReportsEveryInvalidMember(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		e := newClientEnv(c)
		e.register("codex-personal")
		a := e.agent("codex-personal", rev)

		got := a.fails(c, mcp.ToolTasksUpdate, map[string]any{
			"id": "bogus", "expected_revision": 1, "title": nil, "urgency": "soon",
			"deadline": map[string]any{"kind": "date", "date": "2026-12-04", "time_zone": "Mars/Base"},
		})
		c.Assert(got.Code, qt.Equals, ipc.CodeValidationFailed)
		var fields [][2]string
		for _, fe := range got.Fields {
			fields = append(fields, [2]string{fe.Field, fe.Reason})
		}
		c.Assert(fields, qt.DeepEquals, [][2]string{
			{"id", "invalid_id"}, {"title", "required"}, {"urgency", "invalid_value"}, {"deadline.time_zone", "invalid_value"},
		})
	})
}
