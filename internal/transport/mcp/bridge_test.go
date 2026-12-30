package mcp_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

var update = flag.Bool("update", false, "rewrite testdata/tools.json from the tool definitions")

func TestConnect(t *testing.T) {
	t.Parallel()
	eachRevision(t, func(c *qt.C, rev string) {
		b := startAt(c, newCore(c, readWrite), rev)

		res := b.cs.InitializeResult()
		c.Assert(res.ServerInfo.Name, qt.Equals, "taskline")
		c.Assert(res.ServerInfo.Version, qt.Equals, "test")
		c.Assert(res.Instructions, qt.Contains, "idempotency_key")
		// Tools only: none of the capabilities 2026-07-28 deprecates.
		caps, err := json.Marshal(res.Capabilities)
		c.Assert(err, qt.IsNil)
		c.Assert(string(caps), qt.Equals, `{"tools":{"listChanged":true}}`)
	})
}

func TestNewestRevisionIsPreferred(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))
	c.Assert(b.cs.InitializeResult().ProtocolVersion, qt.Equals, "2026-07-28")
	c.Assert(mcp.ProtocolVersions()[0], qt.Equals, "2026-07-28")
}

// TestInitializeNegotiates drives the initialize handshake by hand: the
// bridge answers each handshake revision it speaks with that revision,
// and any other with the newest handshake revision.
func TestInitializeNegotiates(t *testing.T) {
	t.Parallel()
	for requested, want := range map[string]string{
		"2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2025-03-26": "2025-11-25", "2024-11-05": "2025-11-25",
		"2026-07-28": "2025-11-25",
	} {
		t.Run(requested, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			var resp struct {
				Result struct {
					ProtocolVersion string `json:"protocolVersion"`
				} `json:"result"`
			}
			raw(c, newCore(c, readWrite), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+requested+
				`","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`, &resp)
			c.Assert(resp.Result.ProtocolVersion, qt.Equals, want)
		})
	}
}

// TestDiscover drives server/discover, the stateless probe of 2026-07-28,
// by hand.
func TestDiscover(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	discover := func(version string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{` +
			`"io.modelcontextprotocol/protocolVersion":"` + version + `",` +
			`"io.modelcontextprotocol/clientInfo":{"name":"raw","version":"1"},` +
			`"io.modelcontextprotocol/clientCapabilities":{}}}}`
	}
	var found struct {
		Result struct {
			SupportedVersions []string `json:"supportedVersions"`
			Meta              struct {
				Server struct {
					Name string `json:"name"`
				} `json:"io.modelcontextprotocol/serverInfo"`
			} `json:"_meta"`
		} `json:"result"`
	}
	raw(c, newCore(c, readWrite), discover("2026-07-28"), &found)
	c.Assert(found.Result.SupportedVersions, qt.DeepEquals, mcp.ProtocolVersions())
	c.Assert(found.Result.Meta.Server.Name, qt.Equals, "taskline")

	var refused struct {
		Error struct {
			Code int `json:"code"`
			Data struct {
				Supported []string `json:"supported"`
			} `json:"data"`
		} `json:"error"`
	}
	raw(c, newCore(c, readWrite), discover("2099-01-01"), &refused)
	c.Assert(refused.Error.Code, qt.Equals, mcpsdk.CodeUnsupportedProtocolVersion)
	c.Assert(refused.Error.Data.Supported, qt.Contains, "2026-07-28")
}

// raw sends one JSON-RPC request to a bridge on a pipe and decodes the
// answer into v.
func raw(c *qt.C, core *fakeCore, request string, v any) {
	c.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- mcp.Serve(c.Context(), mcp.Config{Dial: core.dial}, &mcpsdk.IOTransport{Reader: inR, Writer: outW})
		// A bridge that stopped reads no more; the request write then
		// fails instead of blocking.
		c.Check(inR.Close(), qt.IsNil)
		c.Check(outW.Close(), qt.IsNil)
	}()
	_, err := io.WriteString(inW, request+"\n")
	c.Assert(err, qt.IsNil)
	c.Assert(json.UnmarshalDecode(jsontext.NewDecoder(outR), v), qt.IsNil)
	c.Assert(inW.Close(), qt.IsNil)
	c.Assert(<-served, qt.IsNil)
}

func TestToolsListSnapshot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))

	res, err := b.cs.ListTools(bounded(c), nil)
	c.Assert(err, qt.IsNil)
	got := append(mustJSON(t, res.Tools), '\n')
	const golden = "testdata/tools.json"
	if *update {
		c.Assert(os.WriteFile(golden, got, 0o600), qt.IsNil)
		return
	}
	want, err := os.ReadFile(golden)
	c.Assert(err, qt.IsNil, qt.Commentf("run go test ./internal/transport/mcp -run TestToolsListSnapshot -update"))
	c.Assert(string(got), qt.Equals, string(want), qt.Commentf("the tools changed; rerun the test with -update and review the diff"))
	// Each input schema accepts a complete call and resolves.
	full := map[string]map[string]any{
		mcp.ToolContextChanges:  {"workspace_id": wsID, "task_id": wsID, "after": 2, "limit": 1},
		mcp.ToolContextFeedback: {"workspace_id": wsID, "task_id": wsID, "change_ids": []any{3}, "idempotency_key": wsID, "action": "suppress"},
		mcp.ToolContextMarkSeen: {"workspace_id": wsID, "task_id": wsID, "change_ids": []any{3}, "idempotency_key": wsID},
		mcp.ToolReviewsList:     {"workspace_id": wsID, "task_id": wsID, "limit": 5, "after_id": wsID},
		mcp.ToolReviewsResolve:  {"workspace_id": wsID, "task_id": wsID, "expected_revision": 3, "state": "satisfied"},
		mcp.ToolReviewsSet: {
			"workspace_id": wsID, "task_id": wsID, "expected_revision": 1, "review_at": "2026-12-08T09:00:00Z",
			"time_zone": "Europe/Prague", "alert": true, "idempotency_key": wsID,
			"predicate": map[string]any{"kind": "reply", "connection_id": wsID, "resource": "label-id:INBOX", "thread": "example"},
		},
		mcp.ToolContextItemsGet:  {"workspace_id": wsID, "id": wsID, "revision": 3},
		mcp.ToolContextItemsList: {"workspace_id": wsID, "task_id": wsID, "after_id": wsID, "limit": 3},
		mcp.ToolContextItemsRecord: {
			"workspace_id": wsID, "id": wsID, "expected_revision": 3, "group_id": wsID, "idempotency_key": wsID,
			"statement": map[string]any{"kind": "fact", "state": "disputed", "text": "Review date changed", "reason": "New evidence"},
		},
		mcp.ToolProposalsAssociate: {
			"workspace_id": wsID, "id": wsID, "expected_revision": 3, "anchor_id": userID, "anchor_revision": 1,
		},
		mcp.ToolProposalsSeparate: {"workspace_id": wsID, "id": wsID, "expected_revision": 3},
		mcp.ToolSourcesList:       {"workspace_id": wsID},
		mcp.ToolSourcesRuns:       {"workspace_id": wsID, "connection_id": wsID, "resource": "repo:example/project", "limit": 3},
		mcp.ToolSourcesRefresh: {
			"workspace_id": wsID, "connection_id": wsID, "resource": "repo:example/project", "idempotency_key": wsID,
		},
		mcp.ToolProposalsList:   {"workspace_id": wsID, "states": []any{"pending"}, "after_id": wsID, "limit": 5},
		mcp.ToolProposalsAccept: {"workspace_id": wsID, "id": wsID, "expected_revision": 3, "group_id": wsID, "idempotency_key": wsID},
		mcp.ToolProposalsAttach: {
			"workspace_id": wsID, "id": wsID, "expected_revision": 3, "task_id": wsID,
			"expected_task_revision": 7, "idempotency_key": wsID,
		},
		mcp.ToolProposalsDismiss: {"workspace_id": wsID, "id": wsID, "expected_revision": 3, "idempotency_key": wsID},
		mcp.ToolTasksList:        {"workspace_id": wsID, "statuses": []any{"open", "canceled"}, "cursor": "c", "limit": 50},
		mcp.ToolTasksGet:         {"workspace_id": wsID, "id": wsID},
		mcp.ToolTasksSearch: {
			"workspace_id": wsID, "query": "passport", "statuses": []any{"open"}, "group_id": wsID, "include_subgroups": true,
			"organization_id": wsID, "include_archived": true, "limit": 50,
		},
		mcp.ToolTasksCreate: {
			"workspace_id": wsID, "idempotency_key": wsID, "title": "t", "excerpt": "e", "details": "d", "urgency": "urgent",
			"pinned": true, "group_id": wsID, "after_id": nil,
		},
		mcp.ToolTasksMerge: {
			"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 1,
			"member_id": wsID, "member_revision": 1, "member_plan": "plan", "keep_canonical": true,
		},
		mcp.ToolTasksSplit: {
			"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 2,
			"member_id": wsID, "member_revision": 2,
		},
		mcp.ToolTasksMove: {
			"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3, "group_id": nil, "after_id": wsID,
		},
		mcp.ToolTasksAssignOrganization: {
			"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3, "organization_assignment": "explicit",
			"organization_id": wsID,
		},
		mcp.ToolTasksUpdate: {
			"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3, "title": "t", "excerpt": nil,
			"details": "d", "urgency": "low", "pinned": false,
		},
		mcp.ToolTasksComplete: {"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3},
		mcp.ToolTasksCancel:   {"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3},
		mcp.ToolTasksReopen:   {"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "expected_revision": 3, "status": "waiting"},
		mcp.ToolTasksSnooze:   {"workspace_id": wsID, "idempotency_key": wsID, "id": wsID, "for": "9999d"},
		mcp.ToolGroupsList:    {"workspace_id": wsID},
		mcp.ToolContextGet:    {"workspace_id": wsID, "task_id": wsID, "group_id": wsID},
		mcp.ToolContextPark: {
			"workspace_id": wsID, "idempotency_key": wsID, "task_id": wsID, "group_id": wsID, "expected_revision": 3,
			"resume_note": "Stopped at the totals.\nNext: March.",
		},
		mcp.ToolContextResume: {"workspace_id": wsID, "idempotency_key": wsID, "task_id": wsID, "group_id": wsID},
	}
	c.Assert(res.Tools, qt.HasLen, len(full))
	for _, tool := range res.Tools {
		conform(c, tool.InputSchema, full[tool.Name])
	}
}

// TestToolsFollowTheScopes changes the client's scopes while the agent
// never asks for the tool list: the bridge learns of the change when the
// core ends its sessions, and announces the new list on its own.
func TestToolsFollowTheScopes(t *testing.T) {
	t.Parallel()
	eachRevision(t, testToolsFollowTheScopes)
}

func testToolsFollowTheScopes(c *qt.C, rev string) {
	core := newCore(c, readOnly)
	b := startAt(c, core, rev)
	// The helpers that list the tools to check an answer are not used here.
	create := func(title string) error {
		res, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksCreate, Arguments: map[string]any{"title": title}})
		if err == nil && res.IsError {
			return errors.New(text(c, res))
		}
		return err
	}
	c.Assert(b.callTool(c, mcp.ToolTasksList, nil).IsError, qt.IsFalse)
	c.Assert(create("x"), qt.ErrorMatches, `.*unknown tool.*`)
	logged := b.logs.count("advertise tools")
	c.Assert(logged, qt.Equals, 1)

	// The owner widens the scopes.
	b.settle(c)
	core.change(func(f *fakeCore) { f.methods = readWrite })
	b.waitChanged(c)
	waitLogged(c, b.logs, "advertise tools", logged+1)
	c.Assert(create("x"), qt.IsNil)

	// A change that keeps the scopes, such as a rotation, announces
	// nothing.
	b.settle(c)
	core.change(func(f *fakeCore) { f.gen++ })
	waitLogged(c, b.logs, "the core ended the session; open a new one", 2)
	c.Assert(create("y"), qt.IsNil)
	c.Assert(b.settle(c), qt.Equals, 0)
	c.Assert(b.logs.count("advertise tools"), qt.Equals, logged+1, qt.Commentf("an unchanged list is not logged again"))

	// The owner narrows them.
	core.change(func(f *fakeCore) { f.methods = readOnly })
	b.waitChanged(c)
	waitLogged(c, b.logs, "advertise tools", logged+2)
	c.Assert(create("z"), qt.ErrorMatches, `.*unknown tool.*`)
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 3, qt.Commentf("one list and two creates reached the core"))
}

// waitLogged waits until msg was logged n times.
func waitLogged(c *qt.C, logs *syncBuffer, msg string, n int) {
	c.Helper()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	for logs.count(msg) < n {
		select {
		case <-timer.C():
			c.Fatalf("%q was logged %d times, not %d", msg, logs.count(msg), n)
		default:
			c.Assert(clock.Sleep(c.Context(), clock.Real{}, 10*time.Millisecond), qt.IsNil)
		}
	}
}

func TestACoreWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	core.noWorkspace = true
	b := start(c, core)

	// Without a default the call goes to the core as it is, and the core
	// decides.
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	calls, _, _ := core.snapshot()
	c.Assert(calls[len(calls)-1].Params["workspace_id"], qt.Equals, "")
}

func TestNoScopeNoTools(t *testing.T) {
	t.Parallel()
	eachRevision(t, testNoScopeNoTools)
}

func testNoScopeNoTools(c *qt.C, rev string) {
	b := startAt(c, newCore(c, []string{ipc.MethodHello}), rev)
	c.Assert(b.list(c), qt.HasLen, 0)
	_, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
	c.Assert(err, qt.ErrorMatches, `.*unknown tool.*`)
}

func TestEachTool(t *testing.T) {
	t.Parallel()
	eachRevision(t, testEachTool)
}

func testEachTool(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)

	key := ids.NewSequence("bridge")
	k1, err := key.NewUUID()
	c.Assert(err, qt.IsNil)
	k2, err := key.NewUUID()
	c.Assert(err, qt.IsNil)
	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{
		"title": "Water the plants", "details": "All of them", "urgency": "high",
	})
	c.Assert(created.Outcome, qt.Equals, ipc.Outcome("applied"))
	c.Assert(created.IdempotencyKey, qt.Equals, k1.String(), qt.Commentf("the answer returns the key the bridge made"))
	id := created.Task.ID

	page := ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	got := ok[ipc.TaskDetail](c, b, mcp.ToolTasksGet, map[string]any{"id": id})
	c.Assert(got.Details, qt.Equals, "All of them")
	c.Assert(got.OriginSummary, qt.DeepEquals, ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "personal"}}})
	done := ok[mutation](c, b, mcp.ToolTasksComplete, map[string]any{"id": id, "expected_revision": 1})
	c.Assert(done.Task.Status, qt.Equals, ipc.Status("completed"))
	c.Assert(done.IdempotencyKey, qt.Equals, k2.String())
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, map[string]any{
		"limit": 50, "cursor": "c1", "workspace_id": wsID, "statuses": []any{"waiting", "open"},
	})

	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.DeepEquals, []call{
		{ipc.MethodTasksCreate, map[string]any{
			"workspace_id": wsID, "idempotency_key": k1.String(), "title": "Water the plants", "details": "All of them", "urgency": "high",
		}},
		{ipc.MethodTasksList, map[string]any{"workspace_id": wsID, "limit": float64(20)}},
		{ipc.MethodTasksGet, map[string]any{"workspace_id": wsID, "id": id}},
		{ipc.MethodTasksComplete, map[string]any{
			"workspace_id": wsID, "idempotency_key": k2.String(), "id": id, "expected_revision": float64(1),
		}},
		{ipc.MethodTasksList, map[string]any{
			"workspace_id": wsID, "statuses": []any{"waiting", "open"}, "cursor": "c1", "limit": float64(50),
		}},
	})
}

// TestUUIDsAreLowercased sends the UUID arguments in uppercase, as uuidgen
// on macOS prints them: the core receives the lowercase form it takes.
func TestUUIDsAreLowercased(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	const key = "aaaaaaaa-0000-4000-8000-00000000000a"

	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{
		"title": "t", "idempotency_key": strings.ToUpper(key), "workspace_id": strings.ToUpper(wsID),
	})
	c.Assert(created.IdempotencyKey, qt.Equals, key)
	id := created.Task.ID
	ok[ipc.Task](c, b, mcp.ToolTasksGet, map[string]any{"id": strings.ToUpper(id)})
	ok[mutation](c, b, mcp.ToolTasksComplete, map[string]any{
		"id": strings.ToUpper(id), "expected_revision": 1, "idempotency_key": strings.ToUpper(key[:35] + "b"),
	})
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 3)
	c.Assert(calls[0].Params["idempotency_key"], qt.Equals, key)
	c.Assert(calls[0].Params["workspace_id"], qt.Equals, wsID)
	c.Assert(calls[1].Params["id"], qt.Equals, id)
	c.Assert(calls[2].Params["id"], qt.Equals, id)
	c.Assert(calls[2].Params["idempotency_key"], qt.Equals, key[:35]+"b")
}

// TestRetries is the idempotency contract: a retry with the same key
// changes nothing again, and so does a retry with the key the bridge made
// and returned; a retry without a key is a new change, which the tool
// description warns about.
func TestRetries(t *testing.T) {
	t.Parallel()
	eachRevision(t, testRetries)
}

func testRetries(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	key := "aaaaaaaa-0000-4000-8000-000000000001"

	first := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Once", "idempotency_key": key})
	again := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Once", "idempotency_key": key})
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task.ID, qt.Equals, first.Task.ID)
	c.Assert(ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil).Tasks, qt.HasLen, 1)

	made := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "With the returned key"})
	replayed := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{
		"title": "With the returned key", "idempotency_key": made.IdempotencyKey,
	})
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(replayed.Task.ID, qt.Equals, made.Task.ID)

	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Twice"})
	ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "Twice"})
	c.Assert(ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil).Tasks, qt.HasLen, 4)
	c.Assert(b.tools[mcp.ToolTasksCreate].Description, qt.Contains, "send it again when you retry")
	c.Assert(b.tools[mcp.ToolTasksCreate].InputSchema, qt.Not(qt.IsNil))
}

const revisionRequired = "the expected revision is required: pass the revision you last read, 1 or more"

func TestArgumentErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)

	for _, tc := range []struct {
		tool  string
		args  any
		field string
		msg   string
	}{
		{mcp.ToolTasksCreate, map[string]any{"title": 5}, "title", "the argument title has the wrong type"},
		{mcp.ToolTasksCreate, map[string]any{"title": "t", "owner": "me"}, "owner", "the tool does not take the argument owner"},
		{mcp.ToolTasksList, map[string]any{"limit": 0}, "limit", "the limit must be from 1 to 50"},
		{mcp.ToolTasksList, map[string]any{"limit": 51}, "limit", "the limit must be from 1 to 50"},
		// A negative limit keeps its sign; -5 is not read as 5.
		{mcp.ToolTasksList, map[string]any{"limit": -5}, "limit", "the limit must be from 1 to 50"},
		{
			mcp.ToolTasksComplete,
			map[string]any{"id": "x", "expected_revision": 1 << 53},
			"expected_revision",
			"the argument expected_revision has the wrong type",
		},
		{mcp.ToolTasksList, map[string]any{"limit": 1.5}, "limit", "the argument limit has the wrong type"},
		// Numbers that a float64 rounds to an integer are not integers.
		{mcp.ToolTasksList, jsontext.Value(`{"limit":1e-400}`), "limit", "the argument limit has the wrong type"},
		{
			mcp.ToolTasksComplete,
			jsontext.Value(`{"id":"x","expected_revision":4503599627370496.5}`),
			"expected_revision",
			"the argument expected_revision has the wrong type",
		},
		{
			mcp.ToolTasksComplete,
			jsontext.Value(`{"id":"x","expected_revision":1e99999999999}`),
			"expected_revision",
			"the argument expected_revision has the wrong type",
		},
		{
			mcp.ToolTasksComplete,
			map[string]any{"id": "x", "expected_revision": "1"},
			"expected_revision",
			"the argument expected_revision has the wrong type",
		},
		{mcp.ToolTasksGet, []any{"id"}, "", "the arguments must be a JSON object"},
		// A change always names its revision; the bridge never looks it up.
		{mcp.ToolTasksComplete, map[string]any{"id": "x"}, "expected_revision", revisionRequired},
		{mcp.ToolTasksCancel, map[string]any{"id": "x", "expected_revision": 0}, "expected_revision", revisionRequired},
		{mcp.ToolTasksReopen, map[string]any{"id": "x", "expected_revision": -2}, "expected_revision", revisionRequired},
		{mcp.ToolTasksList, map[string]any{"statuses": "open"}, "statuses", "the argument statuses has the wrong type"},
	} {
		e := failed(c, b, tc.tool, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", tc.args))
		c.Assert(e.Message, qt.Equals, tc.msg)
		if tc.field != "" {
			c.Assert(e.Fields, qt.DeepEquals, []ipc.FieldError{{Field: tc.field, Reason: "invalid_value", Message: tc.msg}})
		}
	}
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0, qt.Commentf("refused arguments never reach the core"))

	// The bounds themselves are accepted, and so is an integer written
	// with a fraction or an exponent.
	for _, args := range []string{`{"limit":1}`, `{"limit":5.0}`, `{"limit":0.5e1}`, `{"limit":1E1}`, `{"limit":50000e-3}`} {
		ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, jsontext.Value(args))
	}
	calls, _, _ = core.snapshot()
	limits := []any{}
	for _, cl := range calls {
		limits = append(limits, cl.Params["limit"])
	}
	c.Assert(limits, qt.DeepEquals, []any{float64(1), float64(5), float64(5), float64(10), float64(50)})
	e := failed(c, b, mcp.ToolTasksComplete, map[string]any{"id": "bbbbbbbb-0000-4000-8000-000000000001", "expected_revision": 1<<53 - 1})
	c.Assert(e.Code, qt.Equals, ipc.CodeNotFound, qt.Commentf("the largest integer argument reaches the core"))
	c.Assert(e.IdempotencyKey, qt.Not(qt.Equals), "", qt.Commentf("a failed change carries its key"))
}

// TestAHugeExponentIsRefusedCheaply checks that the cost of refusing an
// integer argument does not grow with its exponent: building the digits
// of 1e100000000 would take 200 MB. It measures the allocations of the
// whole process, so it does not run in parallel; a sequential test runs
// while the parallel ones wait.
func TestAHugeExponentIsRefusedCheaply(t *testing.T) {
	c := qt.New(t)
	b := start(c, newCore(c, readWrite))
	// Warm up the session and the schemas.
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, map[string]any{"limit": 1})

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	e := failed(c, b, mcp.ToolTasksList, jsontext.Value(`{"limit":1e100000000}`))
	runtime.ReadMemStats(&after)
	c.Assert(e.Message, qt.Equals, "the argument limit has the wrong type")
	c.Assert(after.TotalAlloc-before.TotalAlloc < 16<<20, qt.IsTrue,
		qt.Commentf("refusing the argument allocated %d bytes", after.TotalAlloc-before.TotalAlloc))
}

func TestCoreErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "t"})

	key := "aaaaaaaa-0000-4000-8000-000000000002"
	e := failed(c, b, mcp.ToolTasksComplete, map[string]any{"id": created.Task.ID, "expected_revision": 7, "idempotency_key": key})
	c.Assert(e.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(e.Message, qt.Equals, "expected revision 7, but the task is at revision 1")
	c.Assert(e.Current.Revision, qt.Equals, int64(1))
	c.Assert(e.RequestID, qt.Equals, "r-2")
	c.Assert(e.IdempotencyKey, qt.Equals, key)

	e = failed(c, b, mcp.ToolTasksGet, map[string]any{"id": "bbbbbbbb-0000-4000-8000-000000000001"})
	c.Assert(e, qt.DeepEquals, toolError{
		Code: ipc.CodeNotFound, Message: "the task bbbbbbbb-0000-4000-8000-000000000001 does not exist", RequestID: "r-1",
	})

	// A core that breaks the connection: the bridge closes the session and
	// sends the call once more on a new one, which breaks too.
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) { return nil, io.ErrUnexpectedEOF }
	})
	calls, _, before := core.snapshot()
	e = failed(c, b, mcp.ToolTasksCreate, map[string]any{"title": "lost", "idempotency_key": key})
	c.Assert(e, qt.DeepEquals, toolError{
		Code: ipc.CodeTemporarilyUnavailable, Retryable: true, IdempotencyKey: key,
		Message: "the Taskline core could not be reached or did not answer; retry later, with the same idempotency_key for a change",
	})
	after, _, open := core.snapshot()
	c.Assert(open, qt.Equals, before-1, qt.Commentf("both broken sessions are closed"))
	c.Assert(after[len(calls):], qt.HasLen, 2)
	c.Assert(after[len(calls)+1], qt.DeepEquals, after[len(calls)], qt.Commentf("the retry is the same request"))
	c.Assert(b.logs.String(), qt.Contains, "unexpected EOF", qt.Commentf("the details go to the log"))

	// A request that runs out of time on a reused session is not sent
	// again.
	core.set(func(f *fakeCore) { f.answer = nil })
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) { return nil, os.ErrDeadlineExceeded }
	})
	calls, _, _ = core.snapshot()
	c.Assert(failed(c, b, mcp.ToolTasksList, nil).Code, qt.Equals, ipc.CodeTemporarilyUnavailable)
	after, _, _ = core.snapshot()
	c.Assert(after[len(calls):], qt.HasLen, 1)
	core.set(func(f *fakeCore) { f.answer = nil })
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)

	// A core error without a machine code is internal.
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			return nil, refusal(method, "", "boom")
		}
	})
	c.Assert(failed(c, b, mcp.ToolTasksList, nil).Code, qt.Equals, ipc.CodeInternal)

	// Only the failures of the core itself are logged; a refusal is the
	// agent's to handle.
	c.Assert(b.logs.count("call a tool"), qt.Equals, 3)
	c.Assert(b.logs.String(), qt.Contains, "code=temporarily_unavailable")
	c.Assert(b.logs.String(), qt.Contains, "code=internal")
}

// TestAnOversizedRequestIsInvalid has the session refuse a request that
// does not fit in a frame once the bridge added its fields: the agent
// learns that the arguments are too long, and the session stays.
func TestAnOversizedRequestIsInvalid(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) {
			return nil, errx.Wrap("encode tasks.create", local.ErrFrameTooLarge, local.ErrRequestTooLarge)
		}
	})
	_, dials, open := core.snapshot()

	e := failed(c, b, mcp.ToolTasksCreate, map[string]any{"title": "t", "details": "long"})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.Retryable, qt.IsFalse)
	c.Assert(e.Message, qt.Equals, "the request is larger than the Taskline core accepts; shorten the text arguments")
	c.Assert(e.IdempotencyKey, qt.Not(qt.Equals), "")
	calls, dialsAfter, openAfter := core.snapshot()
	c.Assert([]int{dialsAfter, openAfter}, qt.DeepEquals, []int{dials, open}, qt.Commentf("the session is kept"))
	c.Assert(calls[len(calls)-1].Method, qt.Equals, ipc.MethodTasksCreate)
}

// TestStaleSessionsAreReplaced ends the idle sessions, as a core restart
// does, before the watch session notices: the first call finds its
// session gone, closes the other idle ones and is sent again on a new
// session, so no call fails, and the new session serves the calls after
// it.
func TestStaleSessionsAreReplaced(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	fill(c, b, core, maxIdle)
	core.dropCalls()

	calls, dials, _ := core.snapshot()
	for i := range maxIdle {
		created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "after " + strconv.Itoa(i)})
		c.Assert(created.Outcome, qt.Equals, ipc.Outcome("applied"))
	}
	after, dialsAfter, _ := core.snapshot()
	c.Assert(after[len(calls):], qt.HasLen, maxIdle, qt.Commentf("an ended session takes no request"))
	c.Assert(dialsAfter, qt.Equals, dials+1, qt.Commentf("the first new session serves the later calls"))
}

// fill leaves n idle sessions in the bridge by running n calls at once.
func fill(c *qt.C, b *bridge, core *fakeCore, n int) {
	c.Helper()
	reached := make(chan struct{}, n)
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) {
			reached <- struct{}{}
			<-release
			return ipc.ListTasksResult{Tasks: []ipc.TaskSummary{}}, nil
		}
	})
	var calls sync.WaitGroup
	c.Cleanup(func() {
		free()
		calls.Wait()
	})
	for range n {
		calls.Go(func() {
			res, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
			if c.Check(err, qt.IsNil) {
				c.Check(res.IsError, qt.IsFalse)
			}
		})
	}
	timeout := deadline(c)
	for range n {
		select {
		case <-reached:
		case <-timeout:
			c.Fatal("the calls did not reach the core")
		}
	}
	free()
	calls.Wait()
	core.set(func(f *fakeCore) { f.answer = nil })
	_, _, open := core.snapshot()
	c.Assert(open, qt.Equals, n+1, qt.Commentf("n idle sessions and the watch session"))
}

func TestRotatedTokenTakesEffect(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)

	// A rotation that a session meets before the core ends it: the session
	// is refused once, and the bridge reads the new token by dialing again.
	core.set(func(f *fakeCore) { f.gen++ })
	_, before, _ := core.snapshot()
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
	calls, after, _ := core.snapshot()
	c.Assert(after, qt.Equals, before+1)
	c.Assert(calls[len(calls)-2].Method, qt.Equals, ipc.MethodTasksList, qt.Commentf("the refused attempt"))
}

// TestARevokedClientIsUnauthenticated revokes the client, whose token file
// is gone: the agent learns that only the owner can repair it, without
// the path of the file, which the log has.
func TestARevokedClientIsUnauthenticated(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)

	const file = "/Users/someone/Library/Application Support/Taskline/mcp-clients/codex-personal.token"
	core.change(func(f *fakeCore) {
		f.dialErr = errx.Classify(errors.New("MCP client codex-personal has no token file at "+file), mcp.ErrUnauthenticated)
	})
	for tool, args := range map[string]any{mcp.ToolTasksList: nil, mcp.ToolTasksCreate: map[string]any{"title": "t"}} {
		e := failed(c, b, tool, args)
		c.Assert(e.Code, qt.Equals, ipc.CodeUnauthenticated)
		c.Assert(e.Retryable, qt.IsFalse)
		c.Assert(e.Message, qt.Equals, "the MCP client codex-personal is revoked or not registered, or its token file is missing "+
			"or stale; the owner can register it with `taskline mcp register codex-personal` or issue a new token with "+
			"`taskline mcp rotate codex-personal`")
	}
	c.Assert(b.logs.String(), qt.Contains, file)
}

// TestACallTurnedAwayByADrainingCoreIsSentAgain: a core that drains to
// restart with a new build turns a call away unrun. The bridge closes that
// session and the idle ones, which the core is about to end, and sends the
// same request once more on a new session, so the agent sees no failure.
// A core that turns the second attempt away too is reported.
func TestACallTurnedAwayByADrainingCoreIsSentAgain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	fill(c, b, core, 2)
	draining := func(_ context.Context, method string, _ map[string]any) (any, error) {
		return nil, &local.CallError{Method: method, Err: ipc.Error{
			Code: ipc.RPCCommandFailed, Message: "the core is restarting to run a new build; retry on a new connection",
			Data: &ipc.ErrorData{Code: ipc.CodeTemporarilyUnavailable, RequestID: "r-1", Retryable: true},
		}}
	}
	var answered atomic.Int64
	core.set(func(f *fakeCore) {
		f.answer = func(ctx context.Context, method string, p map[string]any) (any, error) {
			if answered.Add(1) == 1 {
				return draining(ctx, method, p)
			}
			return f.tasksLogic(method, p)
		}
	})
	calls, dials, _ := core.snapshot()
	created := ok[mutation](c, b, mcp.ToolTasksCreate, map[string]any{"title": "during the handoff"})
	c.Assert(created.Outcome, qt.Equals, ipc.Outcome("applied"))
	after, dialsAfter, open := core.snapshot()
	c.Assert(after[len(calls):], qt.HasLen, 2)
	c.Assert(after[len(calls)+1], qt.DeepEquals, after[len(calls)], qt.Commentf("the retry is the same request"))
	c.Assert(dialsAfter, qt.Equals, dials+1)
	c.Assert(open, qt.Equals, 2, qt.Commentf("the new session and the watch session"))
	c.Assert(b.logs.String(), qt.Contains, "the core turned the call away; send it on a new session")

	core.set(func(f *fakeCore) { f.answer = draining })
	calls, dials, _ = core.snapshot()
	e := failed(c, b, mcp.ToolTasksList, nil)
	c.Assert(e.Code, qt.Equals, ipc.CodeTemporarilyUnavailable)
	c.Assert(e.Retryable, qt.IsTrue)
	after, dialsAfter, open = core.snapshot()
	c.Assert(after[len(calls):], qt.HasLen, 2)
	c.Assert(dialsAfter, qt.Equals, dials+1, qt.Commentf("sent again once at most"))
	c.Assert(open, qt.Equals, 1, qt.Commentf("both sessions that turned the call away are closed"))
}

func TestRefusedTwice(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)

	// A core that refuses even a fresh session: the bridge tries once more,
	// then reports the refusal without dialing again.
	core.set(func(f *fakeCore) {
		f.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
			return nil, refusal(method, ipc.CodeUnauthenticated, "the MCP client is not registered")
		}
	})
	calls, dials, _ := core.snapshot()
	e := failed(c, b, mcp.ToolTasksList, nil)
	c.Assert(e.Code, qt.Equals, ipc.CodeUnauthenticated)
	c.Assert(e.Retryable, qt.IsFalse)
	after, dialsAfter, _ := core.snapshot()
	c.Assert(after[len(calls):], qt.HasLen, 2)
	c.Assert(dialsAfter, qt.Equals, dials+1)
}

func TestStartNeedsTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	core.dialErr = errors.New("no core is running")
	_, st := mcpsdk.NewInMemoryTransports()

	err := mcp.Serve(c.Context(), mcp.Config{Dial: core.dial}, st)
	c.Assert(err, qt.ErrorMatches, "no core is running")
}

// TestACoreWithoutMCPClients has the dial meet a core that predates MCP
// clients: the agent is told to restart it.
func TestACoreWithoutMCPClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)
	core.change(func(f *fakeCore) {
		f.dialErr = errx.ClassifyNew("the running core did not accept the session as MCP client codex-personal",
			local.ErrClientsUnsupported)
	})
	e := failed(c, b, mcp.ToolTasksList, nil)
	c.Assert(e, qt.DeepEquals, toolError{
		Code: ipc.CodeIncompatibleVersion, Message: "the running Taskline core does not support MCP clients; restart it",
	})
}

// TestAFailedKeyIsNotACoreFailure has the bridge fail to make a key: the
// agent learns to send one, and the core is not blamed.
func TestAFailedKeyIsNotACoreFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	ct, st := mcpsdk.NewInMemoryTransports()
	logs := &syncBuffer{}
	// The test's context ends before the cleanups run, which would stop
	// the bridge before the client closes.
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Context()))
	served := serveBridge(ctx, mcp.Config{Dial: core.dial, IDs: failingIDs{}, Logger: slog.New(slog.NewTextHandler(logs, nil))}, st)
	// Registered first, so it runs after the client has closed, which ends
	// the bridge.
	c.Cleanup(func() {
		defer cancel()
		timer := clock.Real{}.NewTimer(realLimit)
		defer timer.Stop()
		select {
		case err := <-served:
			c.Check(err, qt.IsNil)
		case <-timer.C():
			c.Error("the bridge did not stop after the client closed")
		}
	})
	cs, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil).Connect(bounded(c), ct, nil)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cs.Close(), qt.IsNil) })
	b := &bridge{cs: cs, logs: logs}

	e := failed(c, b, mcp.ToolTasksCreate, map[string]any{"title": "t"})
	c.Assert(e, qt.DeepEquals, toolError{Code: ipc.CodeInternal, Message: "the bridge could not make an idempotency key; send one"})
	c.Assert(logs.String(), qt.Contains, "the random source failed")
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 0)
}

type failingIDs struct{}

func (failingIDs) NewUUID() (uuid.UUID, error) {
	return uuid.Nil(), errors.New("the random source failed")
}

func TestCancellation(t *testing.T) {
	t.Parallel()
	eachRevision(t, testCancellation)
}

// testCancellation cancels a call that the core is running: the bridge
// cancels the context of the session's call and closes the session. A
// real core cancels the command when its connection closes, which
// TestAPeerThatLeavesCancelsItsRequests in the local transport checks.
func testCancellation(c *qt.C, rev string) {
	core := newCore(c, readWrite)
	b := startAt(c, core, rev)
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)

	reached, ended := make(chan struct{}), make(chan error, 1)
	core.set(func(f *fakeCore) {
		f.answer = func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			close(reached)
			<-ctx.Done()
			ended <- context.Cause(ctx)
			return nil, ctx.Err()
		}
	})
	_, _, open := core.snapshot()
	ctx, cancel := context.WithCancel(bounded(c))
	go func() {
		<-reached
		cancel()
	}()
	_, err := b.cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	select {
	case err := <-ended:
		c.Assert(err, qt.ErrorIs, context.Canceled, qt.Commentf("the session's call is canceled"))
	case <-deadline(c):
		c.Fatal("the session's call was not canceled")
	}
	waitFor(c, func() bool {
		_, _, now := core.snapshot()
		return now == open-1
	}, "the bridge did not close the session of the canceled call")

	// The bridge goes on with a new session.
	core.set(func(f *fakeCore) { f.answer = nil })
	ok[ipc.ListTasksResult](c, b, mcp.ToolTasksList, nil)
}

// waitFor waits until cond holds; otherwise the test fails with msg.
func waitFor(c *qt.C, cond func() bool, msg string) {
	c.Helper()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	for !cond() {
		select {
		case <-timer.C():
			c.Fatal(msg)
		default:
			c.Assert(clock.Sleep(c.Context(), clock.Real{}, 5*time.Millisecond), qt.IsNil)
		}
	}
}

func TestOversizedMessageEndsTheConnection(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	inR, inW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- mcp.Serve(c.Context(), mcp.Config{Dial: core.dial},
			&mcpsdk.IOTransport{Reader: inR, Writer: nopCloser{io.Discard}, MaxLineLength: mcp.MaxMessageSize})
	}()
	line := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tasks_create","arguments":{"title":"` +
		strings.Repeat("x", mcp.MaxMessageSize) + `"}}}` + "\n"
	go func() {
		_, err := io.WriteString(inW, line)
		c.Check(err, qt.IsNotNil, qt.Commentf("the bridge stops reading"))
	}()
	select {
	case err := <-served:
		c.Assert(err, qt.ErrorMatches, ".*maximum line length.*")
	case <-deadline(c):
		c.Fatal("the bridge kept reading an oversized message")
	}
	c.Check(inR.Close(), qt.IsNil)
	_, _, open := core.snapshot()
	c.Assert(open, qt.Equals, 0)
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// TestConcurrentCalls runs more calls at once than the bridge opens
// sessions for: seven reach the core, the rest wait for a session, and
// after the burst the bridge keeps four idle sessions besides the one it
// watches.
func TestConcurrentCalls(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readWrite)
	b := start(c, core)

	const n = 12
	var arrived atomic.Int32
	reached := make(chan struct{}, n)
	release := make(chan struct{})
	core.set(func(f *fakeCore) {
		f.answer = func(context.Context, string, map[string]any) (any, error) {
			arrived.Add(1)
			reached <- struct{}{}
			<-release
			return ipc.ListTasksResult{Tasks: []ipc.TaskSummary{}}, nil
		}
	})
	free := sync.OnceFunc(func() { close(release) })
	c.Cleanup(free)
	var calls sync.WaitGroup
	for range n {
		calls.Go(func() {
			res, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: mcp.ToolTasksList})
			if c.Check(err, qt.IsNil) {
				c.Check(res.IsError, qt.IsFalse)
			}
		})
	}
	for range maxCalls {
		select {
		case <-reached:
		case <-deadline(c):
			c.Fatal("the calls did not reach the core")
		}
	}
	// No eighth call reaches the core while seven hold their sessions.
	select {
	case <-reached:
		c.Fatal("more calls than sessions reached the core")
	case <-clock.Real{}.NewTimer(50 * time.Millisecond).C():
	}
	_, _, open := core.snapshot()
	c.Assert(open, qt.Equals, maxSessions)
	free()
	calls.Wait()
	c.Assert(arrived.Load(), qt.Equals, int32(n))
	var most int
	core.set(func(f *fakeCore) { most = f.most })
	c.Assert(most, qt.Equals, maxSessions, qt.Commentf("the bridge never holds more sessions"))
	_, _, open = core.snapshot()
	c.Assert(open, qt.Equals, maxIdle+1, qt.Commentf("the idle sessions and the watch session"))
}

// The limits the bridge promises; the tests check them from the outside.
const (
	maxSessions = 8
	maxCalls    = maxSessions - 1
	maxIdle     = 4
)
