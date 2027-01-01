package mcp_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

const (
	ctxTask  = "bbbbbbbb-0000-4000-8000-000000000001"
	ctxOther = "bbbbbbbb-0000-4000-8000-000000000002"
	ctxGroup = "cccccccc-0000-4000-8000-000000000001"
)

// contextLogic is enough of the context methods to drive the tools: the
// card of a task, of a group or of the current context, a park at the
// target's revision, and a resume. The caller holds the lock.
func (f *fakeCore) contextLogic(method string, p map[string]any, str func(string) string) (any, error) {
	task, group := str("task_id"), str("group_id")
	if method == ipc.MethodContextGet && task == "" && group == "" {
		if f.current == "" {
			return ipc.GetContextResult{}, nil
		}
		task = f.current
	}
	if group != "" {
		return f.groupContext(method, p, group, str("resume_note"))
	}
	i := slices.IndexFunc(f.tasks, func(t ipc.Task) bool { return t.ID == task })
	if i < 0 {
		return nil, refusal(method, ipc.CodeNotFound, "the task "+task+" does not exist")
	}
	switch method {
	case ipc.MethodContextGet:
		return f.taskCard(i), nil
	case ipc.MethodContextResume:
		t := &f.tasks[i]
		f.current = t.ID
		out := *t
		return ipc.MutationResult{
			Outcome: "applied", Command: "resume_context", CommitSeq: 9, Task: &out,
			Affected: []ipc.Affected{{Kind: "task", ID: t.ID, Revision: t.Revision}, {Kind: "current_context", ID: userID, Revision: 1}},
		}, nil
	}
	return f.parkTask(method, p, i, str("resume_note"))
}

// taskCard is the card of the i-th task: the other tasks are next, and
// its creation is its activity. The caller holds the lock.
func (f *fakeCore) taskCard(i int) ipc.GetContextResult {
	t := &f.tasks[i]
	card := ipc.ContextCard{
		Kind: "task", ID: t.ID, Title: t.Title, Status: t.Status, Revision: t.Revision, ResumeNote: t.ResumeNote,
		ResumeUpdatedAt: t.ResumeUpdatedAt, Current: t.ID == f.current, NextTasks: []ipc.TaskSummary{},
		Recent: []ipc.ContextActivity{{
			At: at, Command: "create_task", ClientKind: "mcp_client", ClientName: "agent",
			Target: ipc.Affected{Kind: "task", ID: t.ID, Revision: 1},
		}},
	}
	if card.Current {
		card.ResumedAt = at
	}
	for j := range f.tasks {
		if j != i {
			card.NextTasks = append(card.NextTasks, f.tasks[j].TaskSummary)
		}
	}
	return ipc.GetContextResult{Card: &card}
}

// parkTask saves the note of the i-th task at its revision; the same note
// is unchanged. The caller holds the lock.
func (f *fakeCore) parkTask(method string, p map[string]any, i int, note string) (any, error) {
	t := &f.tasks[i]
	if rev, ok := p["expected_revision"].(float64); !ok || int64(rev) != t.Revision {
		current := *t
		return nil, &local.CallError{Method: method, Err: ipc.Error{
			Code: ipc.RPCCommandFailed, Message: "the task is at revision " + strconv.FormatInt(t.Revision, 10),
			Data: &ipc.ErrorData{Code: ipc.CodeRevisionConflict, RequestID: "r-3", Current: &current},
		}}
	}
	outcome := ipc.Outcome("unchanged")
	if note != t.ResumeNote {
		outcome, t.ResumeNote, t.ResumeUpdatedAt, t.Revision = "applied", note, at.Add(time.Hour), t.Revision+1
		if note == "" {
			t.ResumeUpdatedAt = time.Time{}
		}
	}
	out := *t
	return ipc.MutationResult{
		Outcome: outcome, Command: "park_context", CommitSeq: 9, Task: &out,
		Affected: []ipc.Affected{{Kind: "task", ID: t.ID, Revision: t.Revision}},
	}, nil
}

// groupContext is contextLogic for a group: a card, or a park that takes
// any revision and keeps no note, since the group in the answer carries
// none. The caller holds the lock.
func (f *fakeCore) groupContext(method string, p map[string]any, id, note string) (any, error) {
	i := slices.IndexFunc(f.groups, func(g ipc.Group) bool { return g.ID == id })
	if i < 0 {
		return nil, refusal(method, ipc.CodeNotFound, "the group "+id+" does not exist")
	}
	g := &f.groups[i]
	if method == ipc.MethodContextGet {
		return ipc.GetContextResult{Card: &ipc.ContextCard{
			Kind: "group", ID: g.ID, Name: g.Name, Revision: g.Revision, ResumeNote: "Pick the venue", ResumeUpdatedAt: at,
			NextTasks: []ipc.TaskSummary{}, Recent: []ipc.ContextActivity{},
		}}, nil
	}
	f.c.Check(p["expected_revision"], qt.Equals, float64(g.Revision))
	f.c.Check(note, qt.Equals, "Pick the venue")
	g.Revision++
	out := *g
	return ipc.MutationResult{
		Outcome: "applied", Command: "park_context", CommitSeq: 9, Group: &out,
		Affected: []ipc.Affected{{Kind: "group", ID: g.ID, Revision: g.Revision}},
	}, nil
}

// contextCore is a core with two tasks and a group, which every scope may
// read.
func contextCore(c *qt.C, methods []string) *fakeCore {
	core := newCore(c, methods)
	task := func(id, title string) ipc.Task {
		return ipc.Task{
			ID: id, WorkspaceID: wsID, Revision: 2, Title: title, Status: "open", Urgency: "normal",
			Deadline: ipc.Deadline{Kind: "none"}, CreatedAt: at, CreatedBy: userID, UpdatedAt: at, UpdatedBy: userID,
			ActivationSeq: 1, SortKey: "V", OrganizationAssignment: "inherited",
		}
	}
	core.set(func(f *fakeCore) {
		f.tasks = []ipc.Task{task(ctxTask, "Write the report"), task(ctxOther, "Send the invoice")}
		f.groups = []ipc.Group{{
			ID: ctxGroup, WorkspaceID: wsID, Revision: 3, Name: "Offsite", SortKey: "V", CreatedAt: at, CreatedBy: userID,
			UpdatedAt: at, UpdatedBy: userID,
		}}
	})
	return core
}

// TestContextGetTool: context_get reads the card of the task or the group
// it names, in lowercase, or of the current context when it names
// neither, and answers without a card when there is none. The next tasks
// leave out their sort keys. An empty ID is refused before the core is
// asked, so that it never reads as the current context.
func TestContextGetTool(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := contextCore(c, readOnly)
	b := start(c, core)

	none := ok[ipc.GetContextResult](c, b, mcp.ToolContextGet, map[string]any{})
	c.Assert(none.Card, qt.IsNil)

	got := ok[ipc.GetContextResult](c, b, mcp.ToolContextGet, map[string]any{"task_id": strings.ToUpper(ctxTask)})
	c.Assert(got.Card, qt.IsNotNil)
	c.Assert([]any{got.Card.Kind, got.Card.ID, got.Card.Title, got.Card.Current}, qt.DeepEquals,
		[]any{ipc.ContextKind("task"), ctxTask, "Write the report", false})
	c.Assert(got.Card.NextTasks, qt.HasLen, 1)
	c.Assert([]string{got.Card.NextTasks[0].ID, got.Card.NextTasks[0].SortKey}, qt.DeepEquals, []string{ctxOther, ""})
	c.Assert(got.Card.Recent[0].ClientKind, qt.Equals, ipc.ClientKind("mcp_client"))

	group := ok[ipc.GetContextResult](c, b, mcp.ToolContextGet, map[string]any{"group_id": ctxGroup, "workspace_id": wsID})
	c.Assert([]any{group.Card.Kind, group.Card.Name, group.Card.ResumeNote}, qt.DeepEquals,
		[]any{ipc.ContextKind("group"), "Offsite", "Pick the venue"})

	for _, member := range []string{"task_id", "group_id"} {
		e := failed(c, b, mcp.ToolContextGet, map[string]any{member: ""})
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
		c.Assert(e.Fields, qt.DeepEquals, []ipc.FieldError{{
			Field: member, Reason: "invalid_value", Message: "the " + member + " needs an ID; leave it out instead",
		}})
	}
	missing := failed(c, b, mcp.ToolContextGet, map[string]any{"task_id": "dddddddd-0000-4000-8000-000000000001"})
	c.Assert(missing.Code, qt.Equals, ipc.CodeNotFound)

	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.DeepEquals, []call{
		{ipc.MethodContextGet, map[string]any{"workspace_id": wsID}},
		{ipc.MethodContextGet, map[string]any{"workspace_id": wsID, "task_id": ctxTask}},
		{ipc.MethodContextGet, map[string]any{"workspace_id": wsID, "group_id": ctxGroup}},
		{ipc.MethodContextGet, map[string]any{"workspace_id": wsID, "task_id": "dddddddd-0000-4000-8000-000000000001"}},
	})
}

// TestContextParkTool: context_park sends the note at the expected
// revision under the agent's key or one the bridge makes, and answers
// with the task and its note, or with the group. The same note again is
// unchanged, an empty one clears it, and a stale revision returns the
// current task with the note saved meanwhile. The revision and the note
// are required, so that a forgotten note never clears one.
func TestContextParkTool(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := contextCore(c, readWrite)
	b := start(c, core)
	const key = "eeeeeeee-0000-4000-8000-000000000001"

	parked := ok[mutation](c, b, mcp.ToolContextPark, map[string]any{
		"task_id": strings.ToUpper(ctxTask), "expected_revision": 2, "resume_note": "Stopped at the totals\nNext: March",
		"idempotency_key": strings.ToUpper(key),
	})
	c.Assert([]any{parked.Outcome, parked.IdempotencyKey, parked.Task.Revision, parked.Task.ResumeNote, parked.Task.SortKey},
		qt.DeepEquals, []any{ipc.Outcome("applied"), key, int64(3), "Stopped at the totals\nNext: March", ""})
	c.Assert(parked.Task.ResumeUpdatedAt, qt.Equals, at.Add(time.Hour))

	same := ok[mutation](c, b, mcp.ToolContextPark, map[string]any{
		"task_id": ctxTask, "expected_revision": 3, "resume_note": "Stopped at the totals\nNext: March",
	})
	c.Assert([]any{same.Outcome, same.Task.Revision}, qt.DeepEquals, []any{ipc.Outcome("unchanged"), int64(3)})
	c.Assert(same.IdempotencyKey, qt.Not(qt.Equals), "", qt.Commentf("the bridge makes a key"))

	// Revision 1 is the lowest the bridge passes on; the core finds it
	// stale.
	stale := failed(c, b, mcp.ToolContextPark, map[string]any{"task_id": ctxTask, "expected_revision": 1, "resume_note": "Other"})
	c.Assert(stale.Code, qt.Equals, ipc.CodeRevisionConflict)
	c.Assert([]any{stale.Current.Revision, stale.Current.ResumeNote, stale.Current.SortKey}, qt.DeepEquals,
		[]any{int64(3), "Stopped at the totals\nNext: March", ""})
	c.Assert(stale.IdempotencyKey, qt.Not(qt.Equals), "")

	cleared := ok[mutation](c, b, mcp.ToolContextPark, map[string]any{"task_id": ctxTask, "expected_revision": 3, "resume_note": ""})
	c.Assert([]any{cleared.Outcome, cleared.Task.ResumeNote, cleared.Task.ResumeUpdatedAt.IsZero()}, qt.DeepEquals,
		[]any{ipc.Outcome("applied"), "", true})

	group := ok[mutation](c, b, mcp.ToolContextPark, map[string]any{
		"group_id": ctxGroup, "expected_revision": 3, "resume_note": "Pick the venue",
	})
	c.Assert([]any{group.Group.ID, group.Group.Revision, group.Task == nil}, qt.DeepEquals, []any{ctxGroup, int64(4), true})

	before, _, _ := core.snapshot()
	for _, tc := range []struct {
		name  string
		args  map[string]any
		field string
	}{
		{"no revision", map[string]any{"task_id": ctxTask, "resume_note": "x"}, "expected_revision"},
		{"revision 0", map[string]any{"task_id": ctxTask, "expected_revision": 0, "resume_note": "x"}, "expected_revision"},
		{"no note", map[string]any{"task_id": ctxTask, "expected_revision": 4}, "resume_note"},
		{"a null note", map[string]any{"task_id": ctxTask, "expected_revision": 4, "resume_note": nil}, "resume_note"},
		{"an empty task ID", map[string]any{"task_id": "", "expected_revision": 4, "resume_note": "x"}, "task_id"},
		{"an empty group ID", map[string]any{"group_id": "", "expected_revision": 4, "resume_note": "x"}, "group_id"},
	} {
		e := failed(c, b, mcp.ToolContextPark, tc.args)
		c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", tc.name))
		c.Assert(e.Fields[0].Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
	}
	after, _, _ := core.snapshot()
	c.Assert(after, qt.HasLen, len(before), qt.Commentf("the bridge refuses them before asking the core"))
}

// TestContextResumeTool: context_resume sends the target under a key and
// answers with the target and the context it changed; context_get without
// a target then reads the current context.
func TestContextResumeTool(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := contextCore(c, readWrite)
	b := start(c, core)
	const key = "eeeeeeee-0000-4000-8000-000000000002"

	res := ok[mutation](c, b, mcp.ToolContextResume, map[string]any{"task_id": ctxTask, "idempotency_key": key})
	c.Assert(res.IdempotencyKey, qt.Equals, key)
	c.Assert(res.Affected, qt.DeepEquals, []ipc.Affected{
		{Kind: "task", ID: ctxTask, Revision: 2}, {Kind: "current_context", ID: userID, Revision: 1},
	})
	current := ok[ipc.GetContextResult](c, b, mcp.ToolContextGet, map[string]any{})
	c.Assert([]any{current.Card.ID, current.Card.Current, current.Card.ResumedAt}, qt.DeepEquals, []any{ctxTask, true, at})

	e := failed(c, b, mcp.ToolContextResume, map[string]any{"group_id": ""})
	c.Assert(e.Fields[0].Field, qt.Equals, "group_id")
	calls, _, _ := core.snapshot()
	c.Assert(calls[0], qt.DeepEquals, call{ipc.MethodContextResume, map[string]any{
		"workspace_id": wsID, "idempotency_key": key, "task_id": ctxTask,
	}})
	c.Assert(calls, qt.HasLen, 2)
}

func fakeGuide(method, task, mode string) ipc.AssistResult {
	var out ipc.AssistResult
	if task == ctxTask {
		out.Guide.Revision = 2
	}
	if method == ipc.MethodTasksAssist && mode == "gather" {
		out.Requested = 1
	}
	return out
}

func TestAssistToolsUseBoundWorkspaceAndNormalizeTheTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	methods := append(slices.Clone(readWrite), ipc.MethodCollectItems, ipc.MethodTasksAssist)
	b := start(c, contextCore(c, methods))
	args := map[string]any{"task_id": strings.ToUpper(ctxTask)}
	read := ok[ipc.AssistResult](c, b, mcp.ToolCollectItemsList, args)
	c.Assert(int(read.Guide.Revision), qt.Equals, 2)
	c.Assert(read.Requested, qt.Equals, 0)
	args["mode"] = "gather"
	gather := ok[ipc.AssistResult](c, b, mcp.ToolTasksAssist, args)
	c.Assert(int(gather.Guide.Revision), qt.Equals, 2)
	c.Assert(gather.Requested, qt.Equals, 1)
}
