package core_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// agent is an MCP client talking in memory to a bridge, and the bridge
// talking to the real core as one registered client.
type agent struct {
	cs      *mcpsdk.ClientSession
	changed chan struct{}
}

// revisions are the MCP revisions the conformance tests run under: the
// stateless one and the newest with the initialize handshake.
var revisions = []string{"2026-07-28", "2025-11-25"}

func eachRevision(t *testing.T, test func(c *qt.C, revision string)) {
	t.Helper()
	for _, rev := range revisions {
		t.Run(rev, func(t *testing.T) {
			t.Parallel()
			test(qt.New(t), rev)
		})
	}
}

// agent starts a bridge for the client name and connects an MCP client
// that asks for revision.
func (e *clientEnv) agent(name, revision string) *agent {
	e.c.Helper()
	c := e.c
	dial := func(ctx context.Context) (mcp.Session, error) {
		// As `taskline mcp --client` does, the token file is read for
		// every session, and a missing one means the client is not
		// accepted.
		b, err := os.ReadFile(e.p.MCPTokenFile(name))
		if err != nil {
			return nil, errx.Classify(err, mcp.ErrUnauthenticated)
		}
		cl, err := local.DialAs(ctx, e.r.socket, ipc.ClientInfo{Name: "core-test-bridge"},
			ipc.Credential{Client: name, Token: strings.TrimSpace(string(b))}, clock.Real{})
		if err != nil {
			return nil, err
		}
		return cl, nil
	}
	ct, st := mcpsdk.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Context()))
	served := make(chan error, 1)
	go func() {
		served <- mcp.Serve(ctx, mcp.Config{Client: name, Dial: dial, IDs: ids.Random(), Version: "test", Zone: pragueZone}, st)
	}()
	a := &agent{changed: make(chan struct{}, 16)}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "core-test", Version: "1"}, &mcpsdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcpsdk.ToolListChangedRequest) { a.changed <- struct{}{} },
	})
	transport := listenOn(ct)
	cs, err := client.Connect(c.Context(), transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: revision})
	c.Assert(err, qt.IsNil)
	c.Assert(cs.InitializeResult().ProtocolVersion, qt.Equals, revision)
	transport.waitListening(c, cs)
	a.cs = cs
	c.Cleanup(func() {
		c.Check(cs.Close(), qt.IsNil)
		c.Check(<-served, qt.IsNil)
		cancel()
	})
	return a
}

// pragueZone is the local time zone of the bridges these tests start.
func pragueZone() (string, error) { return "Europe/Prague", nil }

func (a *agent) tools(c *qt.C) []string {
	c.Helper()
	res, err := a.cs.ListTools(c.Context(), nil)
	c.Assert(err, qt.IsNil)
	var out []string
	for _, t := range res.Tools {
		out = append(out, t.Name)
	}
	return out
}

// call calls a tool and decodes its JSON text into v. It reports whether
// the result is an error.
func (a *agent) call(c *qt.C, name string, args map[string]any, v any) bool {
	c.Helper()
	res, err := a.cs.CallTool(c.Context(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Content, qt.HasLen, 1)
	tc, ok := res.Content[0].(*mcpsdk.TextContent)
	c.Assert(ok, qt.IsTrue)
	c.Assert(json.Unmarshal([]byte(tc.Text), v), qt.IsNil, qt.Commentf("%s", tc.Text))
	return res.IsError
}

func (a *agent) ok(c *qt.C, name string, args map[string]any, v any) {
	c.Helper()
	c.Assert(a.call(c, name, args, v), qt.IsFalse, qt.Commentf("%s %v: %+v", name, args, v))
}

func (a *agent) fails(c *qt.C, name string, args map[string]any) agentError {
	c.Helper()
	var e struct {
		Error agentError `json:"error"`
	}
	c.Assert(a.call(c, name, args, &e), qt.IsTrue)
	return e.Error
}

type agentError struct {
	Code           ipc.Code  `json:"code"`
	Message        string    `json:"message"`
	Retryable      bool      `json:"retryable"`
	Current        *ipc.Task `json:"current"`
	IdempotencyKey string    `json:"idempotency_key"`
	// Fields are the invalid fields of a validation_failed error.
	Fields []ipc.FieldError `json:"fields"`
}

func (a *agent) waitChanged(c *qt.C) {
	c.Helper()
	timer := clock.Real{}.NewTimer(2 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case <-a.changed:
	case <-timer.C():
		c.Fatal("no tools/list_changed notification")
	}
}

// TestMCPBridgeOnTheCore runs the tools through the bridge against the
// real core: the conformance contract of P1-01b2 end to end, short of the
// process boundary that cmd/taskline tests.
func TestMCPBridgeOnTheCore(t *testing.T) {
	t.Parallel()
	eachRevision(t, testMCPBridgeOnTheCore)
}

func testMCPBridgeOnTheCore(c *qt.C, rev string) {
	e := newClientEnv(c)
	e.register("codex-personal")
	a := e.agent("codex-personal", rev)
	c.Assert(a.tools(c), qt.DeepEquals, []string{
		mcp.ToolCollectItemsList,
		mcp.ToolContextChanges, mcp.ToolContextFeedback, mcp.ToolContextGet, mcp.ToolContextItemsGet, mcp.ToolContextItemsList,
		mcp.ToolContextItemsRecord, mcp.ToolContextMarkSeen,
		mcp.ToolContextPark, mcp.ToolContextResume, mcp.ToolGroupsList,
		mcp.ToolProposalsAccept, mcp.ToolProposalsAssociate, mcp.ToolProposalsAttach, mcp.ToolProposalsDismiss,
		mcp.ToolProposalsList, mcp.ToolProposalsSeparate,
		mcp.ToolReviewsList, mcp.ToolReviewsResolve, mcp.ToolReviewsSet,
		mcp.ToolSourcesList, mcp.ToolSourcesRefresh, mcp.ToolSourcesRuns,
		mcp.ToolTasksAssignOrganization, mcp.ToolTasksAssist, mcp.ToolTasksCancel, mcp.ToolTasksComplete, mcp.ToolTasksCreate,
		mcp.ToolTasksGet, mcp.ToolTasksList, mcp.ToolTasksMerge, mcp.ToolTasksMove,
		mcp.ToolTasksReopen, mcp.ToolTasksSearch, mcp.ToolTasksSnooze, mcp.ToolTasksSplit, mcp.ToolTasksUpdate,
	})

	var created ipc.MutationResult
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Water the plants", "details": "All of them", "urgency": "high"}, &created)
	id := created.Task.ID
	var got ipc.Task
	a.ok(c, mcp.ToolTasksGet, map[string]any{"id": id}, &got)
	c.Assert(got.Details, qt.Equals, "All of them")
	c.Assert(got.Urgency, qt.Equals, ipc.Urgency("high"))

	// The change is the owner's, made through the client.
	var mine ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: e.ws, IdempotencyKey: "bbbbbbbb-0000-4000-8000-000000000001", Title: "by hand",
	}, &mine), qt.IsNil)
	c.Assert(got.CreatedBy, qt.Equals, mine.Task.CreatedBy)

	var page ipc.ListTasksResult
	a.ok(c, mcp.ToolTasksList, map[string]any{"limit": 1}, &page)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.NextCursor, qt.Not(qt.Equals), "")
	a.ok(c, mcp.ToolTasksList, map[string]any{"cursor": page.NextCursor}, &page)
	c.Assert(page.Tasks[0].Title, qt.Equals, "by hand")

	// A snooze without an end lasts until 09:00 tomorrow in the bridge's
	// zone. It changes the caller's reminders, not the task: the core
	// adds one at the end, which the owner sees and the agent does not, and
	// the task keeps the revision that the completion below expects.
	var snoozed struct {
		ipc.MutationResult

		Until string `json:"until"`
	}
	a.ok(c, mcp.ToolTasksSnooze, map[string]any{"id": id}, &snoozed)
	until, err := time.Parse(time.RFC3339, snoozed.Until)
	c.Assert(err, qt.IsNil)
	prague, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	c.Assert(until.In(prague).Format("15:04"), qt.Equals, "09:00")
	c.Assert([]any{snoozed.Outcome, snoozed.Task.Revision, snoozed.Task.SnoozedUntil.Equal(until), snoozed.Task.Reminders == nil},
		qt.DeepEquals, []any{ipc.Outcome("applied"), int64(1), true, true})
	var seen ipc.Task
	c.Assert(e.call(e.owner, ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: e.ws, ID: id}, &seen), qt.IsNil)
	c.Assert(seen.Reminders, qt.HasLen, 1)
	c.Assert([]any{seen.Reminders[0].BySnooze, seen.Reminders[0].Occurrence.State}, qt.DeepEquals, []any{true, ipc.OccurrenceState("snoozed")})

	var done ipc.MutationResult
	a.ok(c, mcp.ToolTasksComplete, map[string]any{"id": id, "expected_revision": 1}, &done)
	c.Assert(done.Task.Status, qt.Equals, ipc.Status("completed"))
	c.Assert(done.Task.SnoozedUntil.IsZero(), qt.IsTrue, qt.Commentf("the completion cancels the snoozed occurrence"))
	late := a.fails(c, mcp.ToolTasksSnooze, map[string]any{"id": id, "for": "1h"})
	c.Assert(late.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(late.Fields, qt.HasLen, 1)
	c.Assert([]string{late.Fields[0].Field, late.Fields[0].Reason}, qt.DeepEquals, []string{"id", "invalid_transition"})
	stale := a.fails(c, mcp.ToolTasksComplete, map[string]any{"id": id, "expected_revision": 1})
	c.Assert(stale.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(stale.Current.Revision, qt.Equals, int64(2))

	// The agent reopens and cancels through the same core.
	var reopened, canceled ipc.MutationResult
	a.ok(c, mcp.ToolTasksReopen, map[string]any{"id": id, "expected_revision": 2, "status": "waiting"}, &reopened)
	c.Assert(reopened.Task.Status, qt.Equals, ipc.Status("waiting"))
	c.Assert(reopened.Task.ActivationSeq, qt.Equals, int64(2))
	a.ok(c, mcp.ToolTasksCancel, map[string]any{"id": id, "expected_revision": 3}, &canceled)
	c.Assert(canceled.Task.Status, qt.Equals, ipc.Status("canceled"))
	var again ipc.MutationResult
	a.ok(c, mcp.ToolTasksCancel, map[string]any{"id": id, "expected_revision": 4}, &again)
	c.Assert([]any{again.Outcome, again.Task.Revision}, qt.DeepEquals, []any{ipc.Outcome("unchanged"), int64(4)})
	terminal := a.fails(c, mcp.ToolTasksComplete, map[string]any{"id": id, "expected_revision": 4})
	c.Assert(terminal.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("terminal to terminal"))
	c.Assert(terminal.IdempotencyKey, qt.Not(qt.Equals), "")

	// The agent edits the canceled task, which keeps its status; null
	// clears the details, and the pin is set on its explicit request.
	var edited, same ipc.MutationResult
	a.ok(c, mcp.ToolTasksUpdate, map[string]any{
		"id": id, "expected_revision": 4, "excerpt": "Short.", "details": nil, "pinned": true,
	}, &edited)
	c.Assert([]any{edited.Outcome, edited.Task.Revision, edited.Task.Excerpt, edited.Task.Details, edited.Task.Pinned, edited.Task.Status},
		qt.DeepEquals, []any{ipc.Outcome("applied"), int64(5), "Short.", "", true, ipc.Status("canceled")})
	a.ok(c, mcp.ToolTasksUpdate, map[string]any{"id": id, "expected_revision": 5, "pinned": true, "urgency": "high"}, &same)
	c.Assert([]any{same.Outcome, same.Task.Revision}, qt.DeepEquals, []any{ipc.Outcome("unchanged"), int64(5)})
	cleared := a.fails(c, mcp.ToolTasksUpdate, map[string]any{"id": id, "expected_revision": 5, "title": nil, "urgency": nil})
	c.Assert(cleared.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(cleared.Fields, qt.HasLen, 2, qt.Commentf("every invalid field at once: %+v", cleared.Fields))

	missing := a.fails(c, mcp.ToolTasksGet, map[string]any{"id": "cccccccc-0000-4000-8000-000000000001"})
	c.Assert(missing.Code, qt.Equals, ipc.CodeNotFound)
	invalid := a.fails(c, mcp.ToolTasksCreate, map[string]any{"title": strings.Repeat("x", 201)})
	c.Assert(invalid.Code, qt.Equals, ipc.CodeValidationFailed)
}

func TestMCPRetries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("claude-personal")
	a := e.agent("claude-personal", revisions[0])
	key := "dddddddd-0000-4000-8000-000000000001"

	var first, again ipc.MutationResult
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Once", "idempotency_key": key}, &first)
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Once", "idempotency_key": key}, &again)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task.ID, qt.Equals, first.Task.ID)
	conflict := a.fails(c, mcp.ToolTasksCreate, map[string]any{"title": "Other", "idempotency_key": key})
	c.Assert(conflict.Code, qt.Equals, ipc.CodeIdempotencyConflict)

	// Without a key, each call is a change of its own: the documented
	// duplicate.
	var x, y ipc.MutationResult
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Twice"}, &x)
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Twice"}, &y)
	c.Assert(x.Task.ID, qt.Not(qt.Equals), y.Task.ID)
	var page ipc.ListTasksResult
	a.ok(c, mcp.ToolTasksList, nil, &page)
	c.Assert(page.Tasks, qt.HasLen, 3)

	// Another client keeps its own keys: the same key makes its own
	// change, and so does the owner's.
	e.register("codex-personal")
	b := e.agent("codex-personal", revisions[1])
	var theirs ipc.MutationResult
	b.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Other", "idempotency_key": key}, &theirs)
	c.Assert(theirs.Replayed, qt.IsFalse)
	c.Assert(theirs.Task.ID, qt.Not(qt.Equals), first.Task.ID)
	var mine ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodTasksCreate, ipc.CreateTaskParams{WorkspaceID: e.ws, IdempotencyKey: key, Title: "Mine"},
		&mine), qt.IsNil)
	c.Assert(mine.Replayed, qt.IsFalse)
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Once", "idempotency_key": key}, &again)
	c.Assert(again.Task.ID, qt.Equals, first.Task.ID, qt.Commentf("the first client's receipt is untouched"))
}

func TestMCPFollowsTheOwnersChanges(t *testing.T) {
	t.Parallel()
	eachRevision(t, testMCPFollowsTheOwnersChanges)
}

// testMCPFollowsTheOwnersChanges has the owner change the client while
// the agent never asks for the tool list: the core ends the client's
// sessions, and the bridge announces the new tools on its own.
func testMCPFollowsTheOwnersChanges(c *qt.C, rev string) {
	e := newClientEnv(c)
	e.register("claude-acme")
	a := e.agent("claude-acme", rev)
	var page ipc.ListTasksResult
	a.ok(c, mcp.ToolTasksList, nil, &page)
	create := func(title string) error {
		res, err := a.cs.CallTool(c.Context(), &mcpsdk.CallToolParams{Name: mcp.ToolTasksCreate, Arguments: map[string]any{"title": title}})
		if err != nil || !res.IsError {
			return err
		}
		tc, ok := res.Content[0].(*mcpsdk.TextContent)
		c.Assert(ok, qt.IsTrue)
		return errors.New(tc.Text)
	}

	// Narrowed scopes: the tools follow without a tools/list.
	var updated ipc.Client
	c.Assert(e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{Name: "claude-acme", Scopes: []ipc.Scope{"read"}},
		&updated), qt.IsNil)
	a.waitChanged(c)
	c.Assert(create("x"), qt.ErrorMatches, ".*unknown tool.*")

	// Widened again.
	c.Assert(e.call(e.owner, ipc.MethodClientsSetScopes, ipc.SetClientScopesParams{
		Name: "claude-acme", Scopes: []ipc.Scope{"read", "write"},
	}, &updated), qt.IsNil)
	a.waitChanged(c)
	c.Assert(create("after the widening"), qt.IsNil)

	// A rotated token: the bridge reads the new file and goes on.
	var rotated ipc.IssuedClient
	c.Assert(e.call(e.owner, ipc.MethodClientsRotate, ipc.ClientParams{Name: "claude-acme"}, &rotated), qt.IsNil)
	c.Assert(create("after the rotation"), qt.IsNil)

	// A revoked client: every call is refused, and the agent learns that
	// only the owner can repair it.
	var revoked ipc.RevokedClient
	c.Assert(e.call(e.owner, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "claude-acme"}, &revoked), qt.IsNil)
	gone := a.fails(c, mcp.ToolTasksList, nil)
	c.Assert(gone.Code, qt.Equals, ipc.CodeUnauthenticated)
	c.Assert(gone.Retryable, qt.IsFalse)
	c.Assert(gone.Message, qt.Contains, "revoked or not registered")
	c.Assert(gone.Message, qt.Contains, "`taskline mcp register claude-acme`")
	c.Assert(gone.Message, qt.Not(qt.Contains), e.p.MCPTokenFile("claude-acme"))
}

// listening is a client transport that reports when the server has
// acknowledged the subscriptions/listen stream of MCP 2026-07-28. The SDK
// client opens that stream without waiting for the acknowledgment, so a
// tools/list_changed sent before it would reach no subscriber.
type listening struct {
	mcpsdk.Transport
	acked chan struct{}
	once  sync.Once
}

func listenOn(t mcpsdk.Transport) *listening {
	return &listening{Transport: t, acked: make(chan struct{})}
}

func (l *listening) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	conn, err := l.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return listeningConn{Connection: conn, l: l}, nil
}

type listeningConn struct {
	mcpsdk.Connection
	l *listening
}

func (c listeningConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if req, ok := msg.(*jsonrpc.Request); ok && req.Method == "notifications/subscriptions/acknowledged" {
		c.l.once.Do(func() { close(c.l.acked) })
	}
	return msg, err
}

// waitListening waits until the server listens for cs, when cs speaks a
// revision that subscribes.
func (l *listening) waitListening(c *qt.C, cs *mcpsdk.ClientSession) {
	c.Helper()
	if cs.InitializeResult().ProtocolVersion < "2026-07-28" {
		return
	}
	timer := clock.Real{}.NewTimer(2 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case <-l.acked:
	case <-timer.C():
		c.Fatal("the bridge did not acknowledge the subscriptions/listen stream")
	}
}

func TestMCPRecordsContextItemThroughTheLocalCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("codex-personal")
	a := e.agent("codex-personal", mcp.ProtocolVersions()[0])
	args := map[string]any{
		"idempotency_key": "bbbbbbbb-0000-4000-8000-000000000004",
		"statement": map[string]any{
			"kind": "decision", "state": "current", "text": "Review the synthetic release on Thursday",
		},
	}
	var saved, repeated ipc.MutationResult
	a.ok(c, mcp.ToolContextItemsRecord, args, &saved)
	c.Assert(saved.ContextItem, qt.IsNotNil)
	a.ok(c, mcp.ToolContextItemsRecord, args, &repeated)
	c.Assert(repeated.Replayed, qt.IsTrue)
	c.Assert(repeated.ContextItem, qt.DeepEquals, saved.ContextItem)
	var listed ipc.ListContextItemsResult
	a.ok(c, mcp.ToolContextItemsList, map[string]any{}, &listed)
	c.Assert(listed.Items, qt.HasLen, 1)
	c.Assert(listed.Items[0].Item, qt.DeepEquals, *saved.ContextItem)
	c.Assert(listed.Items[0].Verification, qt.Equals, ipc.ContextVerification("current"))
}

func TestMCPAcknowledgesAnExposedContextChange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("codex-personal")
	a := e.agent("codex-personal", mcp.ProtocolVersions()[0])

	var task ipc.MutationResult
	a.ok(c, mcp.ToolTasksCreate, map[string]any{"title": "Plan a synthetic workshop"}, &task)
	c.Assert(task.Task, qt.IsNotNil)
	id := task.Task.ID
	var recorded ipc.MutationResult
	a.ok(c, mcp.ToolContextItemsRecord, map[string]any{
		"task_id": id,
		"statement": map[string]any{
			"kind": "decision", "state": "current", "text": "The workshop starts on Thursday.",
		},
	}, &recorded)
	c.Assert(recorded.ContextItem, qt.IsNotNil)

	var page ipc.ContextChangesResult
	a.ok(c, mcp.ToolContextChanges, map[string]any{"task_id": id, "limit": 1}, &page)
	c.Assert(page.Changes, qt.HasLen, 1)
	changeID := page.Changes[0].ID
	var marked ipc.MutationResult
	a.ok(c, mcp.ToolContextMarkSeen, map[string]any{"task_id": id, "change_ids": []int64{changeID}}, &marked)
	c.Assert(marked.ContextSeen, qt.IsNotNil)
	c.Assert(marked.ContextSeen.ChangeIDs, qt.DeepEquals, []int64{changeID})
	c.Assert(marked.ContextSeen.Marked, qt.Equals, 1)
	a.ok(c, mcp.ToolContextChanges, map[string]any{"task_id": id, "limit": 1}, &page)
	c.Assert(page.Changes, qt.HasLen, 0)
}
