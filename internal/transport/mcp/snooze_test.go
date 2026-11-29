package mcp_test

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// snoozed is the answer of tasks_snooze.
type snoozed struct {
	ipc.MutationResult

	IdempotencyKey string `json:"idempotency_key"`
	Until          string `json:"until"`
}

// atClock starts a bridge whose clock reads the time of these tests until
// the test moves it.
func atClock(c *qt.C, core *fakeCore, rev string) (*bridge, *manualClock) {
	c.Helper()
	clk := newManualClock()
	return startWith(c, core, rev, func(cfg *mcp.Config) { cfg.Clock = clk }), clk
}

// resolved is the until that the shared rule of the Go clients gives for
// the arguments at the time at in the zone of these tests.
func resolved(c *qt.C, until, forDur *string) string {
	c.Helper()
	got, err := ipc.SnoozeUntil(until, forDur, at, func() (*time.Location, error) { return tz.Database{}.Load(zone) })
	c.Assert(err, qt.IsNil)
	return got
}

// TestSnoozeTool is the parity of tasks_snooze with the command line under
// each MCP revision: until, for and the default reach the core as the
// shared rule resolves them ([ipc.SnoozeUntil]), the answer returns that
// end and the task's snoozed_until, and leaves the reminders out.
func TestSnoozeTool(t *testing.T) {
	t.Parallel()
	eachRevision(t, testSnoozeTool)
}

func testSnoozeTool(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b, _ := atClock(c, core, rev)
	id := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Later"}).Task.ID
	given := func(s string) *string { return &s }
	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"until", map[string]any{"until": "2026-12-04T09:00:00+01:00"}, resolved(c, given("2026-12-04T09:00:00+01:00"), nil)},
		{"for", map[string]any{"for": "2h"}, resolved(c, nil, given("2h"))},
		{"default", map[string]any{}, resolved(c, nil, nil)},
	}
	c.Assert(tests[1].want, qt.Equals, "2026-11-26T11:30:00Z")
	c.Assert(tests[2].want, qt.Equals, "2026-11-27T08:00:00Z", qt.Commentf("09:00 tomorrow in Prague"))
	for _, tc := range tests {
		tc.args["id"] = strings.ToUpper(id)
		got := ok[snoozed](c, b, mcp.ToolTasksSnooze, tc.args)
		c.Assert(got.Until, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
		c.Assert(got.Command, qt.Equals, ipc.MethodTasksSnooze)
		want, err := time.Parse(time.RFC3339, tc.want)
		c.Assert(err, qt.IsNil)
		c.Assert(got.Task.SnoozedUntil.Equal(want), qt.IsTrue, qt.Commentf("%s: %v", tc.name, got.Task.SnoozedUntil))
		c.Assert(got.Task.Reminders, qt.IsNil, qt.Commentf("an agent gets no reminders"))
		c.Assert(got.Task.Revision, qt.Equals, int64(1), qt.Commentf("a snooze leaves the task's revision"))
	}

	calls, _, _ := core.snapshot()
	c.Assert(calls[1:], qt.HasLen, 3)
	for i, cl := range calls[1:] {
		c.Assert(cl.Method, qt.Equals, ipc.MethodTasksSnooze)
		c.Assert(cl.Params["until"], qt.Equals, tests[i].want)
		c.Assert(cl.Params["id"], qt.Equals, id, qt.Commentf("the ID reaches the core in lowercase"))
		c.Assert(cl.Params["workspace_id"], qt.Equals, wsID)
		c.Assert(cl.Params, qt.Not(qt.Contains), "for")
	}

	got := ok[ipc.Task](c, b, mcp.ToolTasksGet, map[string]any{"id": id})
	c.Assert(got.Reminders, qt.IsNil)
	c.Assert(got.SnoozedUntil.IsZero(), qt.IsFalse)
	c.Assert(b.tools[mcp.ToolTasksSnooze].InputSchema, qt.Not(qt.IsNil))
	pattern, err := json.Marshal(ipc.SnoozeForPattern)
	c.Assert(err, qt.IsNil)
	c.Assert(string(mustJSON(c, b.tools[mcp.ToolTasksSnooze].InputSchema)), qt.Contains, `"pattern": `+string(pattern),
		qt.Commentf("the schema takes the durations the bridge takes"))
}

// TestSnoozeRetries is the idempotency contract of tasks_snooze: for names
// a later end at each call, so a retry under the same key with for again
// is another request; the until that the answer and an error return
// repeats the snooze without effect.
func TestSnoozeRetries(t *testing.T) {
	t.Parallel()
	eachRevision(t, testSnoozeRetries)
}

func testSnoozeRetries(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b, clk := atClock(c, core, rev)
	id := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Later"}).Task.ID
	const key = "aaaaaaaa-0000-4000-8000-0000000000aa"

	first := ok[snoozed](c, b, mcp.ToolTasksSnooze, map[string]any{"id": id, "for": "30m", "idempotency_key": key})
	c.Assert([]any{first.Replayed, first.Until, first.IdempotencyKey}, qt.DeepEquals, []any{false, "2026-11-26T10:00:00Z", key})

	clk.advance(time.Minute)
	e := failed(c, b, mcp.ToolTasksSnooze, map[string]any{"id": id, "for": "30m", "idempotency_key": key})
	c.Assert(e.Code, qt.Equals, ipc.CodeIdempotencyConflict)
	c.Assert([]string{e.IdempotencyKey, e.Until}, qt.DeepEquals, []string{key, "2026-11-26T10:01:00Z"},
		qt.Commentf("an error carries the key and the end it sent"))

	again := ok[snoozed](c, b, mcp.ToolTasksSnooze, map[string]any{"id": id, "until": first.Until, "idempotency_key": key})
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Until, qt.Equals, first.Until)
	c.Assert(again.Task.SnoozedUntil, qt.Equals, first.Task.SnoozedUntil)

	made := ok[snoozed](c, b, mcp.ToolTasksSnooze, map[string]any{"id": id})
	clk.advance(time.Hour)
	replayed := ok[snoozed](c, b, mcp.ToolTasksSnooze, map[string]any{"id": id, "until": made.Until, "idempotency_key": made.IdempotencyKey})
	c.Assert(replayed.Replayed, qt.IsTrue, qt.Commentf("the key the bridge made and the end it sent repeat the default"))

	e = failed(c, b, mcp.ToolTasksSnooze, map[string]any{"id": "bbbbbbbb-0000-4000-8000-000000000009", "for": "1h"})
	c.Assert(e.Code, qt.Equals, ipc.CodeNotFound)
	c.Assert(e.Until, qt.Equals, "2026-11-26T11:31:00Z")
	c.Assert(e.IdempotencyKey, qt.Not(qt.Equals), "")
}

// TestSnoozeToolArguments refuses what the input schema refuses before any
// request reaches the core, and a default end without a known zone.
func TestSnoozeToolArguments(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	b.list(c)
	const id = "bbbbbbbb-0000-4000-8000-000000000001"
	durations := "the duration must be a whole number from 1 to 9999 and m, h or d, such as 30m, 2h or 3d"
	tests := []struct {
		name  string
		args  map[string]any
		field string
		msg   string
	}{
		{"both", map[string]any{"id": id, "for": "1h", "until": "2026-12-04T09:00:00Z"}, "for", "a snooze takes until or for, not both"},
		{"two units", map[string]any{"id": id, "for": "1h30m"}, "for", durations},
		{"seconds", map[string]any{"id": id, "for": "90s"}, "for", durations},
		{"too long", map[string]any{"id": id, "for": "10000d"}, "for", durations},
		{"empty for", map[string]any{"id": id, "for": ""}, "for", durations},
		{
			"empty until",
			map[string]any{"id": id, "until": ""},
			"until",
			"the until must be an RFC 3339 instant with an offset, such as 2026-12-04T09:00:00+01:00",
		},
		{"number", map[string]any{"id": id, "for": 2}, "for", "the argument for has the wrong type"},
		{"null until", map[string]any{"id": id, "until": nil}, "until", "the argument until has the wrong type"},
		{"null for", map[string]any{"id": id, "for": nil}, "for", "the argument for has the wrong type"},
		{
			"revision",
			map[string]any{"id": id, "expected_revision": 1},
			"expected_revision",
			"the tool does not take the argument expected_revision",
		},
	}
	for _, tc := range tests {
		e := failed(c, b, mcp.ToolTasksSnooze, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", tc.name))
		c.Assert(e.Fields, qt.DeepEquals, []ipc.FieldError{{Field: tc.field, Reason: "invalid_value", Message: tc.msg}},
			qt.Commentf("%s", tc.name))
		c.Assert(resolve(c, b.tools[mcp.ToolTasksSnooze].InputSchema).Validate(tc.args), qt.IsNotNil,
			qt.Commentf("the input schema refuses %s too", tc.name))
	}

	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0, qt.Commentf("refused arguments never reach the core"))

	core = newCore(c, readWrite)
	noZone := startWith(c, core, "", func(cfg *mcp.Config) {
		cfg.Zone = func() (string, error) { return "", errors.New("no /etc/localtime") }
	})
	e := failed(c, noZone, mcp.ToolTasksSnooze, map[string]any{"id": id})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.Fields, qt.HasLen, 1)
	c.Assert(e.Fields[0].Field, qt.Equals, "until")
	c.Assert(e.Message, qt.Equals,
		"the local time zone is unknown, so the snooze has no default end of 09:00 tomorrow (no /etc/localtime); give until or for")
	calls, _, _ = core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
}
