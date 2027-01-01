package mcp_test

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const (
	wsID   = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"
	userID = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
)

// realLimit bounds every wait on the bridge, far above any answer over an
// in-memory pipe; the race detector gets it times testlimit.Scale.
const realLimit = 2 * time.Second * testlimit.Scale

var (
	readOnly = []string{
		ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodOrganizationsList,
		ipc.MethodGroupsList, ipc.MethodContextGet, ipc.MethodProposalsList, ipc.MethodSourcesList, ipc.MethodSourcesRuns,
		ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
		ipc.MethodReviewsList, ipc.MethodContextChanges,
	}
	// The tools of a client with the read scope alone.
	readOnlyTools = []string{
		mcp.ToolContextChanges, mcp.ToolContextGet, mcp.ToolContextItemsGet, mcp.ToolContextItemsList, mcp.ToolGroupsList,
		mcp.ToolProposalsList, mcp.ToolReviewsList, mcp.ToolSourcesList, mcp.ToolSourcesRuns,
		mcp.ToolTasksGet, mcp.ToolTasksList, mcp.ToolTasksSearch,
	}
	// The tools of a client with the read and write scopes, sorted.
	readWriteTools = []string{
		mcp.ToolContextChanges, mcp.ToolContextFeedback, mcp.ToolContextGet, mcp.ToolContextItemsGet, mcp.ToolContextItemsList,
		mcp.ToolContextItemsRecord, mcp.ToolContextMarkSeen,
		mcp.ToolContextPark, mcp.ToolContextResume, mcp.ToolGroupsList,
		mcp.ToolProposalsAccept, mcp.ToolProposalsAssociate, mcp.ToolProposalsAttach, mcp.ToolProposalsDismiss, mcp.ToolProposalsList,
		mcp.ToolProposalsSeparate,
		mcp.ToolReviewsList, mcp.ToolReviewsResolve, mcp.ToolReviewsSet,
		mcp.ToolSourcesList, mcp.ToolSourcesRefresh, mcp.ToolSourcesRuns, mcp.ToolTasksAssignOrganization,
		mcp.ToolTasksCancel, mcp.ToolTasksComplete, mcp.ToolTasksCreate, mcp.ToolTasksGet, mcp.ToolTasksList,
		mcp.ToolTasksMerge, mcp.ToolTasksMove, mcp.ToolTasksReopen, mcp.ToolTasksSearch,
		mcp.ToolTasksSnooze, mcp.ToolTasksSplit, mcp.ToolTasksUpdate,
	}
	readWrite = []string{
		ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodOrganizationsList,
		ipc.MethodGroupsList, ipc.MethodContextGet, ipc.MethodProposalsList, ipc.MethodSourcesList, ipc.MethodSourcesRuns,
		ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksComplete, ipc.MethodTasksCancel, ipc.MethodTasksReopen,
		ipc.MethodTasksSetStatus, ipc.MethodTasksMove, ipc.MethodTasksMerge, ipc.MethodTasksSplit,
		ipc.MethodTasksAssignOrganization, ipc.MethodContextPark,
		ipc.MethodContextResume, ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge,
		ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss, ipc.MethodSourcesRefresh,
		ipc.MethodProposalsAssociate, ipc.MethodProposalsSeparate,
		ipc.MethodContextItemsGet, ipc.MethodContextItemsList, ipc.MethodContextItemsRecord,
		ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodReviewsSet, ipc.MethodReviewsResolve, ipc.MethodContextMarkSeen,
		ipc.MethodContextFeedback,
	}
)

// zone is the local time zone of the bridges these tests start.
const zone = "Europe/Prague"

// call is one request the fake core received.
type call struct {
	Method string
	Params map[string]any
}

// fakeCore stands for the local core behind the bridge: a session is a
// credential generation and the methods of its hello. Rotating the token
// starts a new generation, which refuses the sessions of the old one, as
// the core does. The core can also end sessions, as it does when the
// owner changes the client or the core stops.
type fakeCore struct {
	c       *qt.C
	mu      sync.Mutex
	methods []string
	gen     int
	dialErr error
	dials   int
	open    int
	// most is the largest number of sessions open at once.
	most     int
	sessions []*fakeSession
	calls    []call
	tasks    []ipc.Task
	groups   []ipc.Group
	orgs     []ipc.Organization
	results  map[string]ipc.MutationResult
	// current is the ID of the task or group of the current context.
	current string
	// snoozes holds the until of each snooze by its idempotency key.
	snoozes map[string]string
	// answer, when set, answers instead of the task logic.
	answer func(ctx context.Context, method string, params map[string]any) (any, error)
	ids    *ids.Sequence
	// noWorkspace makes hello list no workspace.
	noWorkspace bool
}

func newCore(c *qt.C, methods []string) *fakeCore {
	return &fakeCore{
		c: c, methods: methods, results: map[string]ipc.MutationResult{}, snoozes: map[string]string{}, ids: ids.NewSequence("fake-core"),
	}
}

func (f *fakeCore) set(fn func(f *fakeCore)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeCore) snapshot() (calls []call, dials, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls), f.dials, f.open
}

func (f *fakeCore) dial(ctx context.Context) (mcp.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dialErr != nil {
		return nil, f.dialErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.dials++
	f.open++
	f.most = max(f.most, f.open)
	workspaces := []ipc.Workspace{{ID: wsID, Kind: ipc.WorkspaceLocal}}
	if f.noWorkspace {
		workspaces = nil
	}
	s := &fakeSession{core: f, gen: f.gen, ended: make(chan struct{}), hello: ipc.HelloResult{
		API: ipc.Version{Major: 1}, Methods: slices.Clone(f.methods), Workspaces: workspaces,
	}}
	f.sessions = append(f.sessions, s)
	return s, nil
}

// end ends the open sessions that match, as the core does. The caller
// holds f.mu.
func (f *fakeCore) end(match func(s *fakeSession) bool) {
	for _, s := range f.sessions {
		if !s.closed && !s.isEnded() && match(s) {
			close(s.ended)
		}
	}
}

// change applies fn and ends every session, as the core does when the
// owner changes the client's scopes or token or revokes it.
func (f *fakeCore) change(fn func(f *fakeCore)) {
	f.set(func(f *fakeCore) {
		fn(f)
		f.end(func(*fakeSession) bool { return true })
	})
}

// dropCalls ends the sessions that carry calls and keeps the one the
// bridge watches, so the bridge finds out only when it uses one.
func (f *fakeCore) dropCalls() {
	f.set(func(f *fakeCore) { f.end(func(s *fakeSession) bool { return !s.watched }) })
}

type fakeSession struct {
	core  *fakeCore
	gen   int
	hello ipc.HelloResult
	// ended is closed when the core ends the session.
	ended chan struct{}
	// closed and watched are guarded by core.mu.
	closed  bool
	watched bool
}

func (s *fakeSession) Hello() ipc.HelloResult { return s.hello }

func (s *fakeSession) isEnded() bool {
	select {
	case <-s.ended:
		return true
	default:
		return false
	}
}

func (s *fakeSession) Wait(ctx context.Context) error {
	s.core.set(func(*fakeCore) { s.watched = true })
	select {
	case <-s.ended:
		return io.EOF
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (s *fakeSession) Close() error {
	f := s.core
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.closed {
		f.c.Error("a session closed twice")
	}
	s.closed = true
	f.open--
	return nil
}

func refusal(method string, code ipc.Code, msg string) error {
	return &local.CallError{Method: method, Err: ipc.Error{
		Code: ipc.RPCCommandFailed, Message: msg, Data: &ipc.ErrorData{Code: code, RequestID: "r-1"},
	}}
}

func (s *fakeSession) Call(ctx context.Context, method string, params, result any) error {
	f := s.core
	b, err := json.Marshal(params)
	f.c.Assert(err, qt.IsNil)
	var p map[string]any
	f.c.Assert(json.Unmarshal(b, &p), qt.IsNil)
	f.mu.Lock()
	if s.closed {
		f.c.Error("a call on a closed session")
	}
	if s.isEnded() {
		f.mu.Unlock()
		return errors.Join(errors.New(method), io.EOF)
	}
	f.calls = append(f.calls, call{method, p})
	gen, methods, answer := f.gen, f.methods, f.answer
	f.mu.Unlock()
	var out any
	switch {
	case s.gen != gen:
		return refusal(method, ipc.CodeUnauthenticated, "the MCP client is not registered, or its token was rotated or revoked")
	case !slices.Contains(methods, method):
		return refusal(method, ipc.CodeForbidden, "the MCP client does not have the scope")
	case answer != nil:
		out, err = answer(ctx, method, p)
	default:
		out, err = f.tasksLogic(method, p)
	}
	if err != nil {
		return err
	}
	b, err = json.Marshal(out)
	f.c.Assert(err, qt.IsNil)
	return json.Unmarshal(b, result)
}

// tasksLogic is enough of the core to drive the tools.
func (f *fakeCore) tasksLogic(method string, p map[string]any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	str := func(k string) string {
		s, ok := p[k].(string)
		if !ok {
			return ""
		}
		return s
	}
	find := func(id string) int { return slices.IndexFunc(f.tasks, func(t ipc.Task) bool { return t.ID == id }) }
	switch method {
	case ipc.MethodTasksList, ipc.MethodTasksSearch, ipc.MethodTasksGet:
		return f.readTasks(method, str, find)
	case ipc.MethodTasksCreate:
		return f.create(method, p, str), nil
	case ipc.MethodTasksComplete, ipc.MethodTasksCancel, ipc.MethodTasksReopen, ipc.MethodTasksUpdate, ipc.MethodTasksMove:
		return f.transition(method, p, str("id"), find(str("id")), str("status"))
	case ipc.MethodTasksAssignOrganization:
		return f.assign(p, str("id"), find(str("id")), str("organization_assignment"), str("organization_id"))
	case ipc.MethodTasksSnooze:
		return f.snooze(method, str("idempotency_key"), str("id"), find(str("id")), str("until"))
	case ipc.MethodGroupsList:
		return ipc.ListGroupsResult{Groups: append([]ipc.Group{}, f.groups...)}, nil
	case ipc.MethodOrganizationsList:
		return ipc.ListOrganizationsResult{Organizations: append([]ipc.Organization{}, f.orgs...)}, nil
	case ipc.MethodTasksAssist, ipc.MethodCollectItems:
		return fakeGuide(method, str("task_id"), str("mode")), nil
	case ipc.MethodContextGet, ipc.MethodContextPark, ipc.MethodContextResume:
		return f.contextLogic(method, p, str)
	}
	return nil, errors.New("the fake core has no method " + method)
}

// readTasks answers the task reads: every task as a list, the tasks whose
// title holds the query as hits, or one task. The caller holds the lock.
func (f *fakeCore) readTasks(method string, str func(string) string, find func(string) int) (any, error) {
	switch method {
	case ipc.MethodTasksList:
		out := ipc.ListTasksResult{Tasks: []ipc.TaskSummary{}}
		for i := range f.tasks {
			out.Tasks = append(out.Tasks, f.tasks[i].TaskSummary)
		}
		return out, nil
	case ipc.MethodTasksSearch:
		out := ipc.SearchTasksResult{Tasks: []ipc.SearchHit{}}
		for i := range f.tasks {
			if strings.Contains(f.tasks[i].Title, str("query")) {
				out.Tasks = append(out.Tasks, ipc.SearchHit{TaskSummary: f.tasks[i].TaskSummary, MatchedField: "title"})
			}
		}
		return out, nil
	}
	if i := find(str("id")); i >= 0 {
		return ipc.TaskDetail{Task: f.tasks[i], OriginSummary: typedOrigins(&f.tasks[i])}, nil
	}
	return nil, refusal(method, ipc.CodeNotFound, "the task "+str("id")+" does not exist")
}

// create is enough of a create to drive tasks_create: a new task, or the
// stored result of its key. The caller holds the lock.
func (f *fakeCore) create(method string, p map[string]any, str func(string) string) ipc.MutationResult {
	if r, ok := f.results[str("idempotency_key")]; ok {
		r.Replayed = true
		return r
	}
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	pinned, isBool := p["pinned"].(bool)
	t := ipc.Task{
		ID: u.String(), WorkspaceID: str("workspace_id"), Revision: 1, Title: str("title"), Status: "open", Urgency: "normal",
		CreatedAt: at, CreatedBy: userID, UpdatedAt: at, UpdatedBy: userID, Details: str("details"),
		ActivationSeq: 1, Pinned: pinned && isBool, Deadline: deadlineOf(p["deadline"]), GroupID: str("group_id"),
		// The bridge leaves the key out of every answer
		// (TestAnswersLeaveOutSortKeys).
		SortKey: "V", OrganizationAssignment: "inherited",
	}
	f.tasks = append(f.tasks, t)
	r := ipc.MutationResult{
		Outcome: "applied", Command: method, CommitSeq: int64(len(f.tasks)), Task: &t,
		Affected: []ipc.Affected{{Kind: "task", ID: t.ID, Revision: 1}},
	}
	f.results[str("idempotency_key")] = r
	return r
}

// typedOrigins is the origin summary of a task whose content its author
// typed: its organization's, which that organization's key may process,
// or personal.
func typedOrigins(t *ipc.Task) ipc.OriginSummary {
	if t.EffectiveOrganizationID == "" {
		return ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "personal"}}}
	}
	return ipc.OriginSummary{
		Origins: []ipc.Origin{{Scope: "organization", OrganizationID: t.EffectiveOrganizationID}}, OrganizationKeyEligible: true,
	}
}

// transition is enough of the lifecycle to drive the tools: the revision
// check, the target status and the terminal time. The caller holds the
// lock.
func (f *fakeCore) transition(method string, p map[string]any, id string, i int, status string) (any, error) {
	if i < 0 {
		return nil, refusal(method, ipc.CodeNotFound, "the task "+id+" does not exist")
	}
	if rev, ok := p["expected_revision"].(float64); !ok || int64(rev) != f.tasks[i].Revision {
		current := f.tasks[i]
		return nil, &local.CallError{Method: method, Err: ipc.Error{
			Code: ipc.RPCCommandFailed, Message: "expected revision " + strconv.Itoa(int(rev)) + ", but the task is at revision " +
				strconv.FormatInt(current.Revision, 10),
			Data: &ipc.ErrorData{Code: ipc.CodeRevisionConflict, RequestID: "r-2", Current: &current},
		}}
	}
	t := &f.tasks[i]
	if method == ipc.MethodTasksUpdate {
		return applyEdit(method, p, t)
	}
	if method == ipc.MethodTasksMove {
		// Enough of a move to drive tasks_move: null is Inbox.
		group, isID := p["group_id"].(string)
		if !isID {
			group = ""
		}
		t.GroupID, t.Revision = group, t.Revision+1
		out := *t
		return ipc.MutationResult{
			Outcome: "applied", Command: method, CommitSeq: 9, Task: &out,
			Affected: []ipc.Affected{{Kind: "task", ID: out.ID, Revision: out.Revision}},
		}, nil
	}
	t.CompletedAt, t.CanceledAt = time.Time{}, time.Time{}
	switch method {
	case ipc.MethodTasksComplete:
		t.Status, t.CompletedAt = "completed", at
	case ipc.MethodTasksCancel:
		t.Status, t.CanceledAt = "canceled", at
	default:
		if status != "" && !slices.Contains(ipc.ActiveStatus("").Enum(), status) {
			return nil, refusal(method, ipc.CodeValidationFailed, "status: the status must be open, in_progress or waiting")
		}
		t.Status, t.ActivationSeq = ipc.Status(cmp.Or(status, "open")), t.ActivationSeq+1
	}
	t.Revision++
	out := *t
	return ipc.MutationResult{
		Outcome: "applied", Command: method, CommitSeq: 9, Task: &out,
		Affected: []ipc.Affected{{Kind: "task", ID: out.ID, Revision: out.Revision}},
	}, nil
}

// assign is enough of an assignment to drive tasks_assign_organization:
// the revision check, an unknown assignment and an inherited one that
// names an organization refused, and the task's own organization set. The
// caller holds the lock.
func (f *fakeCore) assign(p map[string]any, id string, i int, assignment, org string) (any, error) {
	const method = ipc.MethodTasksAssignOrganization
	if i < 0 {
		return nil, refusal(method, ipc.CodeNotFound, "the task "+id+" does not exist")
	}
	if rev, ok := p["expected_revision"].(float64); !ok || int64(rev) != f.tasks[i].Revision {
		current := f.tasks[i]
		return nil, &local.CallError{Method: method, Err: ipc.Error{
			Code: ipc.RPCCommandFailed, Message: "the task changed",
			Data: &ipc.ErrorData{Code: ipc.CodeRevisionConflict, RequestID: "r-3", Current: &current},
		}}
	}
	if !slices.Contains(ipc.OrganizationAssignment("").Enum(), assignment) {
		return nil, refusal(method, ipc.CodeValidationFailed, "organization_assignment: the assignment must be inherited or explicit")
	}
	if assignment == "inherited" && org != "" {
		return nil, refusal(method, ipc.CodeValidationFailed, "organization_id: an inherited assignment names no organization")
	}
	t := &f.tasks[i]
	t.OrganizationAssignment, t.OrganizationID, t.EffectiveOrganizationID = ipc.OrganizationAssignment(assignment), org, org
	t.Revision++
	out := *t
	return ipc.MutationResult{
		Outcome: "applied", Command: method, CommitSeq: 9, Task: &out,
		Affected: []ipc.Affected{{Kind: "task", ID: out.ID, Revision: out.Revision}},
	}, nil
}

// snooze is enough of tasks.snooze to drive tasks_snooze: the task keeps
// its revision and shows the end as snoozed_until, and a key answers its
// first result again for the same until and idempotency_conflict for
// another. The caller holds the lock.
func (f *fakeCore) snooze(method, key, id string, i int, until string) (any, error) {
	if sent, ok := f.snoozes[key]; ok {
		if sent != until {
			return nil, refusal(method, ipc.CodeIdempotencyConflict, "the idempotency key was already used for a different request")
		}
		r := f.results[key]
		r.Replayed = true
		return r, nil
	}
	if i < 0 {
		return nil, refusal(method, ipc.CodeNotFound, "the task "+id+" does not exist")
	}
	end, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return nil, refusal(method, ipc.CodeValidationFailed, "until: the instant must be RFC 3339 with an offset")
	}
	t := &f.tasks[i]
	t.SnoozedUntil = end.UTC()
	// The core answers with the caller's reminders, which the bridge
	// leaves out (TestSnoozeTool).
	t.Reminders = []ipc.Reminder{{ID: id, Revision: 1, RemindAt: t.SnoozedUntil, State: "active", Generation: 1, BySnooze: true}}
	out := *t
	r := ipc.MutationResult{
		Outcome: "applied", Command: method, CommitSeq: 9, Task: &out,
		Affected: []ipc.Affected{{Kind: "task", ID: out.ID, Revision: out.Revision}},
	}
	f.snoozes[key], f.results[key] = until, r
	return r, nil
}

// applyEdit is enough of an edit to drive tasks_update: a member sets its
// field, null clears excerpt or details, and a cleared title is refused.
// The caller holds the lock.
func applyEdit(method string, p map[string]any, t *ipc.Task) (any, error) {
	if v, ok := p["title"]; ok && v == nil {
		return nil, refusal(method, ipc.CodeValidationFailed, "title: the title cannot be cleared")
	}
	text := func(k string, dst *string) {
		if v, ok := p[k]; ok {
			// null clears; the bridge sends nothing else but a string.
			s, isText := v.(string)
			if !isText {
				s = ""
			}
			*dst = s
		}
	}
	text("title", &t.Title)
	text("excerpt", &t.Excerpt)
	text("details", &t.Details)
	if v, ok := p["urgency"].(string); ok {
		t.Urgency = ipc.Urgency(v)
	}
	if v, ok := p["pinned"].(bool); ok {
		t.Pinned = v
	}
	if v, ok := p["deadline"]; ok {
		t.Deadline = deadlineOf(v)
	}
	t.Revision++
	out := *t
	return ipc.MutationResult{
		Outcome: "applied", Command: method, CommitSeq: 9, Task: &out,
		Affected: []ipc.Affected{{Kind: "task", ID: out.ID, Revision: out.Revision}},
	}, nil
}

var at = time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)

// deadlineOf is enough of a deadline to drive the tools: the members the
// bridge forwarded, read back as the core would answer; a local time
// reads as the start of its day in UTC.
func deadlineOf(v any) ipc.Deadline {
	m, ok := v.(map[string]any)
	if !ok {
		return ipc.Deadline{Kind: "none"}
	}
	get := func(k string) string {
		if s, ok := m[k].(string); ok {
			return s
		}
		return ""
	}
	d := ipc.Deadline{Kind: ipc.DeadlineKind(get("kind")), Date: get("date"), TimeZone: get("time_zone")}
	if due, err := time.Parse(time.RFC3339, get("at")); err == nil {
		d.At = due.UTC()
	}
	if d.Kind == "none" {
		d.TimeZone = ""
	}
	return d
}

// bridge is a running bridge and an MCP client connected to it in memory.
type bridge struct {
	cs      *mcpsdk.ClientSession
	changed chan struct{}
	tools   map[string]*mcpsdk.Tool
	// logs is what the bridge logged.
	logs *syncBuffer
}

// revisions are the MCP revisions the conformance tests run under: the
// stateless one and both handshake revisions the bridge speaks.
var revisions = []string{"2026-07-28", "2025-11-25", "2025-06-18"}

// eachRevision runs test once per revision, with a client that asks for
// it.
func eachRevision(t *testing.T, test func(c *qt.C, revision string)) {
	t.Helper()
	for _, rev := range revisions {
		t.Run(rev, func(t *testing.T) {
			t.Parallel()
			test(qt.New(t), rev)
		})
	}
}

func start(c *qt.C, core *fakeCore) *bridge {
	c.Helper()
	return startAt(c, core, "")
}

// startAt starts a bridge and connects a client that asks for revision,
// or for the newest the SDK speaks when revision is empty.
func startAt(c *qt.C, core *fakeCore, revision string) *bridge {
	c.Helper()
	return startWith(c, core, revision, nil)
}

// startWith is startAt with a Config that configure changes, if not nil.
func startWith(c *qt.C, core *fakeCore, revision string, configure func(cfg *mcp.Config)) *bridge {
	c.Helper()
	ct, st := mcpsdk.NewInMemoryTransports()
	// The test context ends before the cleanup runs; the bridge must stop
	// because the client closed, so it gets a context of its own.
	ctx, cancel := context.WithCancel(context.WithoutCancel(c.Context()))
	c.Cleanup(cancel)
	b := &bridge{changed: make(chan struct{}, 16), logs: &syncBuffer{}}
	cfg := mcp.Config{
		Client: "codex-personal", Dial: core.dial, IDs: ids.NewSequence("bridge"), Version: "test",
		Logger: slog.New(slog.NewTextHandler(b.logs, nil)), Zone: func() (string, error) { return zone, nil },
	}
	if configure != nil {
		configure(&cfg)
	}
	served := serveBridge(ctx, cfg, st)
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, &mcpsdk.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcpsdk.ToolListChangedRequest) {
			// A burst during a reconnect can fill the buffer after the
			// last assertion. Close waits for this handler, and cleanup
			// has no reader. Keep every notification while the test runs.
			select {
			case b.changed <- struct{}{}:
			case <-c.Context().Done():
			}
		},
	})
	transport := listenOn(ct)
	cs, err := client.Connect(bounded(c), transport, &mcpsdk.ClientSessionOptions{ProtocolVersion: revision})
	c.Assert(err, qt.IsNil)
	if revision != "" {
		c.Assert(cs.InitializeResult().ProtocolVersion, qt.Equals, revision)
	}
	transport.waitListening(c, cs)
	b.cs = cs
	c.Cleanup(func() {
		c.Check(cs.Close(), qt.IsNil)
		// A cleanup cannot register another, so the timer is stopped here.
		timer := clock.Real{}.NewTimer(realLimit)
		defer timer.Stop()
		select {
		case err := <-served:
			c.Check(err, qt.IsNil)
		case <-timer.C():
			c.Error("the bridge did not stop after the client closed")
		}
		_, _, open := core.snapshot()
		c.Check(open, qt.Equals, 0, qt.Commentf("the bridge closes its sessions when it stops"))
	})
	return b
}

// serveBridge runs a bridge on st and sends what Serve returned once it
// stopped. A bridge that stops without reading its end of the in-memory
// pipe would leave the client's writes blocked, and closing the client
// waits for them, so the test would hang instead of failing; serveBridge
// closes that end when the bridge stops. Closing an end the bridge already
// closed changes nothing.
func serveBridge(ctx context.Context, cfg mcp.Config, st *mcpsdk.InMemoryTransport) <-chan error {
	served := make(chan error, 1)
	go func() {
		err := mcp.Serve(ctx, cfg, st)
		conn, cerr := st.Connect(ctx)
		if cerr == nil {
			cerr = conn.Close()
		}
		served <- errors.Join(err, cerr)
	}()
	return served
}

// deadline returns a channel that fires after realLimit.
func deadline(c *qt.C) <-chan time.Time {
	timer := clock.Real{}.NewTimer(realLimit)
	c.Cleanup(func() { timer.Stop() })
	return timer.C()
}

func bounded(c *qt.C) context.Context {
	ctx, cancel := context.WithTimeout(c.Context(), realLimit)
	c.Cleanup(cancel)
	return ctx
}

func (b *bridge) list(c *qt.C) []string {
	c.Helper()
	res, err := b.cs.ListTools(bounded(c), nil)
	c.Assert(err, qt.IsNil)
	b.tools = map[string]*mcpsdk.Tool{}
	var names []string
	for _, t := range res.Tools {
		names = append(names, t.Name)
		b.tools[t.Name] = t
	}
	return names
}

func (b *bridge) callTool(c *qt.C, name string, args any) *mcpsdk.CallToolResult {
	c.Helper()
	res, err := b.cs.CallTool(bounded(c), &mcpsdk.CallToolParams{Name: name, Arguments: args})
	c.Assert(err, qt.IsNil)
	return res
}

// ok calls a tool that must succeed, checks the answer against the
// tool's output schema and decodes it into T.
func ok[T any](c *qt.C, b *bridge, name string, args any) T {
	c.Helper()
	res := b.callTool(c, name, args)
	c.Assert(res.IsError, qt.IsFalse, qt.Commentf("%s", text(c, res)))
	if b.tools == nil {
		b.list(c)
	}
	conform(c, b.tools[name].OutputSchema, res.StructuredContent)
	var v T
	c.Assert(json.Unmarshal([]byte(text(c, res)), &v), qt.IsNil)
	structured, err := json.Marshal(res.StructuredContent)
	c.Assert(err, qt.IsNil)
	var again T
	c.Assert(json.Unmarshal(structured, &again), qt.IsNil)
	c.Assert(again, qt.DeepEquals, v, qt.Commentf("the text and the structured content agree"))
	return v
}

// toolError is the error object of an error result.
type toolError struct {
	Code           ipc.Code         `json:"code"`
	Message        string           `json:"message"`
	Retryable      bool             `json:"retryable"`
	Fields         []ipc.FieldError `json:"fields"`
	Current        *ipc.Task        `json:"current"`
	CurrentChannel *ipc.Channel     `json:"current_channel"`
	RequestID      string           `json:"request_id"`
	IdempotencyKey string           `json:"idempotency_key"`
	Until          string           `json:"until"`
}

// mutation is the answer of a mutating tool.
type mutation struct {
	ipc.MutationResult
	IdempotencyKey string `json:"idempotency_key"`
}

func failed(c *qt.C, b *bridge, name string, args any) toolError {
	c.Helper()
	res := b.callTool(c, name, args)
	c.Assert(res.IsError, qt.IsTrue, qt.Commentf("%s", text(c, res)))
	c.Assert(res.StructuredContent, qt.IsNil)
	var v struct {
		Error toolError `json:"error"`
	}
	c.Assert(json.Unmarshal([]byte(text(c, res)), &v, json.RejectUnknownMembers(true)), qt.IsNil)
	return v.Error
}

func text(c *qt.C, res *mcpsdk.CallToolResult) string {
	c.Helper()
	c.Assert(res.Content, qt.HasLen, 1)
	tc, isText := res.Content[0].(*mcpsdk.TextContent)
	c.Assert(isText, qt.IsTrue)
	return tc.Text
}

func conform(c *qt.C, schema, instance any) {
	c.Helper()
	b, err := json.Marshal(schema)
	c.Assert(err, qt.IsNil)
	var s jsonschema.Schema
	c.Assert(json.Unmarshal(b, &s), qt.IsNil)
	rs, err := s.Resolve(nil)
	c.Assert(err, qt.IsNil)
	c.Assert(rs.Validate(instance), qt.IsNil, qt.Commentf("%v", instance))
}

// waitChanged waits for a tools/list_changed notification.
func (b *bridge) waitChanged(c *qt.C) {
	c.Helper()
	select {
	case <-b.changed:
	case <-deadline(c):
		c.Fatal("no tools/list_changed notification")
	}
}

// settle drains the tools/list_changed notifications until none arrives
// for a while, and returns how many it drained. The SDK sends one 10 ms
// after the last change to the tool list, so a list that changes in
// steps, under load, can send two; settling before a change keeps a late
// one from passing for the next change's.
func (b *bridge) settle(c *qt.C) int {
	c.Helper()
	const quiet = 100 * time.Millisecond
	n := 0
	for {
		timer := clock.Real{}.NewTimer(quiet)
		select {
		case <-b.changed:
			timer.Stop()
			n++
		case <-timer.C():
			return n
		}
	}
}

func mustJSON(tb testing.TB, v any) jsontext.Value {
	tb.Helper()
	b, err := json.Marshal(v, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		tb.Fatal(err)
	}
	return b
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
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	select {
	case <-l.acked:
	case <-timer.C():
		c.Fatal("the bridge did not acknowledge the subscriptions/listen stream")
	}
}

// syncBuffer is a log destination that tests read while the bridge writes.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// count returns how often msg was logged.
func (s *syncBuffer) count(msg string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Count(s.b.String(), "msg=\""+msg+"\"")
}

// manualClock is a clock that moves only when the test advances it. It
// announces the duration of every timer the bridge asks for on armed, so a
// test can wait until the bridge sleeps and see for how long.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
	armed  chan time.Duration
}

func newManualClock() *manualClock {
	return &manualClock{now: at, armed: make(chan time.Duration, 1024)}
}

func (m *manualClock) Now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

func (m *manualClock) NewTimer(d time.Duration) clock.Timer {
	m.mu.Lock()
	t := &manualTimer{m: m, at: m.now.Add(d), c: make(chan time.Time, 1)}
	m.timers = append(m.timers, t)
	m.fire()
	m.mu.Unlock()
	m.armed <- d
	return t
}

// fire sends the time on every timer that is due. The caller holds m.mu.
func (m *manualClock) fire() {
	m.timers = slices.DeleteFunc(m.timers, func(t *manualTimer) bool {
		if t.at.After(m.now) {
			return false
		}
		t.c <- m.now
		return true
	})
}

// advance moves the clock by d and fires the timers that are due.
func (m *manualClock) advance(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = m.now.Add(d)
	m.fire()
}

// next waits until the bridge asks for a timer and returns its duration.
func (m *manualClock) next(c *qt.C) time.Duration {
	c.Helper()
	select {
	case d := <-m.armed:
		return d
	case <-deadline(c):
		c.Fatal("the bridge asked for no timer")
		return 0
	}
}

type manualTimer struct {
	m  *manualClock
	at time.Time
	c  chan time.Time
}

func (t *manualTimer) C() <-chan time.Time { return t.c }

func (t *manualTimer) Stop() bool {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	i := slices.Index(t.m.timers, t)
	if i < 0 {
		return false
	}
	t.m.timers = slices.Delete(t.m.timers, i, i+1)
	return true
}

// waitWatched waits until the bridge has opened its dials-th session and
// waits on it as its watch session.
func (f *fakeCore) waitWatched(c *qt.C, dials int) {
	c.Helper()
	f.waitForf(c, func(f *fakeCore) bool {
		return f.dials == dials && f.sessions[dials-1].watched
	}, "the bridge does not watch session %d", dials)
}

// waitOpen waits until the bridge holds n sessions open.
func (f *fakeCore) waitOpen(c *qt.C, n int) {
	c.Helper()
	f.waitForf(c, func(f *fakeCore) bool { return f.open == n }, "the bridge does not hold %d sessions", n)
}

// waitForf waits up to realLimit until cond holds under f.mu.
func (f *fakeCore) waitForf(c *qt.C, cond func(f *fakeCore) bool, format string, args ...any) {
	c.Helper()
	timeout := deadline(c)
	for {
		f.mu.Lock()
		ok := cond(f)
		f.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-timeout:
			c.Fatalf(format, args...)
		default:
			c.Assert(clock.Sleep(c.Context(), clock.Real{}, time.Millisecond), qt.IsNil)
		}
	}
}
