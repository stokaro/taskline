package local_test

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeContexts is the context service of a test: it records the command
// or the query it got and returns the answers set on it.
type fakeContexts struct {
	mu     sync.Mutex
	got    any
	res    application.MutationResult
	card   application.ContextCard
	found  bool
	recent []application.RecentContext
	err    error
}

func (f *fakeContexts) record(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = v
}

func (f *fakeContexts) command() any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got
}

func (f *fakeContexts) ParkContext(
	_ context.Context, _ application.Actor, cmd application.ParkContext,
) (application.MutationResult, error) {
	f.record(cmd)
	return f.res, f.err
}

func (f *fakeContexts) ResumeContext(
	_ context.Context, _ application.Actor, cmd application.ResumeContext,
) (application.MutationResult, error) {
	f.record(cmd)
	return f.res, f.err
}

func (f *fakeContexts) GetContext(_ context.Context, _ application.Actor, q application.GetContext) (application.ContextCard, bool, error) {
	f.record(q)
	return f.card, f.found, f.err
}

func (f *fakeContexts) RecentContexts(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID,
) ([]application.RecentContext, error) {
	f.record(ws)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.recent, f.err
}

// contextPeer returns a connected peer of a server whose context service
// is f.
func contextPeer(c *qt.C, f *fakeContexts) *peer {
	c.Helper()
	fake := newFake(c)
	fake.ContextService = f
	p := connect(c, newServer(c, fake))
	p.hello()
	return p
}

// TestContextMethodsPassTheirCommands sends each context method with a
// task, a group or no target, and checks the command or the query it
// becomes; an empty note clears the note.
func TestContextMethodsPassTheirCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, key := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey)
	task := domain.TaskContext(mustParse(c, taskA, domain.ParseTaskID))
	group := domain.GroupContext(mustParse(c, groupA, domain.ParseGroupID))
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	tests := []struct {
		name   string
		method string
		params string
		want   any
	}{
		{
			"park a task", ipc.MethodContextPark,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":3,"resume_note":"Stopped at the totals.\nNext: send it."}`,
			application.ParkContext{Workspace: ws, Key: key, Target: task, ExpectedRevision: 3, Note: "Stopped at the totals.\nNext: send it."},
		},
		{
			"clear the note of a group", ipc.MethodContextPark,
			`{` + base + `,"group_id":"` + groupA + `","expected_revision":2,"resume_note":""}`,
			application.ParkContext{Workspace: ws, Key: key, Target: group, ExpectedRevision: 2},
		},
		{
			// The command layer refuses a missing target with its field.
			"park nothing", ipc.MethodContextPark, `{` + base + `,"expected_revision":2,"resume_note":""}`,
			application.ParkContext{Workspace: ws, Key: key, ExpectedRevision: 2},
		},
		{
			"resume a task", ipc.MethodContextResume, `{` + base + `,"task_id":"` + taskA + `"}`,
			application.ResumeContext{Workspace: ws, Key: key, Target: task},
		},
		{
			"resume a group", ipc.MethodContextResume, `{` + base + `,"group_id":"` + groupA + `"}`,
			application.ResumeContext{Workspace: ws, Key: key, Target: group},
		},
		{
			"get the current context", ipc.MethodContextGet, `{"workspace_id":"` + wsID + `"}`,
			application.GetContext{Workspace: ws},
		},
		{
			"get a task", ipc.MethodContextGet, `{"workspace_id":"` + wsID + `","task_id":"` + taskA + `"}`,
			application.GetContext{Workspace: ws, Target: task},
		},
		{
			"get a group", ipc.MethodContextGet, `{"workspace_id":"` + wsID + `","group_id":"` + groupA + `"}`,
			application.GetContext{Workspace: ws, Target: group},
		},
		{"list the recent contexts", ipc.MethodContextRecent, `{"workspace_id":"` + wsID + `"}`, ws},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := &fakeContexts{res: application.MutationResult{Outcome: application.OutcomeApplied, CommandType: tc.method}}
			p := contextPeer(c, f)
			r := p.call(1, tc.method, jsontext.Value(tc.params))
			c.Assert(r.Error, qt.IsNil)
			c.Assert(f.command(), qt.Equals, tc.want)
		})
	}
}

// TestContextMethodsReportEveryInvalidMember: identifiers that do not
// parse, and a task with a group, never reach the command layer.
func TestContextMethodsReportEveryInvalidMember(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		method string
		params string
		want   [][2]string
	}{
		{
			"park", ipc.MethodContextPark,
			`{"workspace_id":"bogus","idempotency_key":"","task_id":"bogus","expected_revision":1,"resume_note":""}`,
			[][2]string{{"workspace_id", "invalid_id"}, {"idempotency_key", "required"}, {"task_id", "invalid_id"}},
		},
		{
			"park a task and a group", ipc.MethodContextPark,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","task_id":"` + taskA + `","group_id":"` + groupA +
				`","expected_revision":1,"resume_note":"Next"}`,
			[][2]string{{"group_id", "invalid_value"}},
		},
		{
			// An absent note would read as the empty one, which clears
			// the note, so the method refuses it.
			"park without a note", ipc.MethodContextPark,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","task_id":"` + taskA + `","expected_revision":1}`,
			[][2]string{{"resume_note", "required"}},
		},
		{
			"park with a null note", ipc.MethodContextPark,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","task_id":"` + taskA +
				`","expected_revision":1,"resume_note":null}`,
			[][2]string{{"resume_note", "required"}},
		},
		{
			"resume", ipc.MethodContextResume, `{"workspace_id":"` + wsID + `","idempotency_key":"bogus","group_id":"bogus"}`,
			[][2]string{{"idempotency_key", "invalid_id"}, {"group_id", "invalid_id"}},
		},
		{
			"get a task and a group", ipc.MethodContextGet,
			`{"workspace_id":"","task_id":"` + taskA + `","group_id":"` + groupA + `"}`,
			[][2]string{{"workspace_id", "required"}, {"group_id", "invalid_value"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := &fakeContexts{}
			p := contextPeer(c, f)
			r := p.call(1, tc.method, jsontext.Value(tc.params))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidParams)
			var got [][2]string
			for _, fe := range r.Error.Data.Fields {
				got = append(got, [2]string{fe.Field, fe.Reason})
			}
			c.Assert(got, qt.DeepEquals, tc.want)
			c.Assert(f.command(), qt.IsNil, qt.Commentf("the command layer saw the request"))
		})
	}
}

// TestContextMethodsRefuseUnknownMembers: params with a member the method
// does not have do not match it.
func TestContextMethodsRefuseUnknownMembers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := &fakeContexts{}
	p := contextPeer(c, f)
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","task_id":"` + taskA + `"`
	for i, call := range []struct{ method, params string }{
		{ipc.MethodContextPark, `{` + base + `,"expected_revision":1,"note":"Next"}`},
		{ipc.MethodContextResume, `{` + base + `,"expected_revision":1}`},
		{ipc.MethodContextGet, `{"workspace_id":"` + wsID + `","limit":3}`},
	} {
		r := p.call(i+1, call.method, jsontext.Value(call.params))
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", call.method))
		c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidParams)
	}
	c.Assert(f.command(), qt.IsNil)
}

// TestContextResultsCarryTheEntityAndTheCard: park and resume answer with
// the target, a group as groups.update does; a conflict carries the stored
// target; context.get answers with the card, or with none.
func TestContextResultsCarryTheEntityAndTheCard(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	parked, _, err := task(c, 1, "").Park("Next: the totals", at.Add(time.Minute), owner(c).Principal)
	c.Assert(err, qt.IsNil)
	entity := application.TaskEntity{Task: parked}
	f := &fakeContexts{res: application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodContextPark, CommitSeq: 4, Entity: entity,
		Affected: []application.Affected{{Kind: application.KindTask, ID: parked.ID().String(), Revision: 2}},
	}}
	p := contextPeer(c, f)
	park := `{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","task_id":"` + parked.ID().String() +
		`","expected_revision":1,"resume_note":"Next: the totals"}`

	res := result[ipc.MutationResult](c, p.call(1, ipc.MethodContextPark, jsontext.Value(park)))
	want := ipc.TaskOf(entity, time.Time{})
	c.Assert(res, qt.DeepEquals, ipc.MutationResult{
		Outcome: "applied", Command: ipc.MethodContextPark, CommitSeq: 4, Task: &want,
		Affected: []ipc.Affected{{Kind: "task", ID: parked.ID().String(), Revision: 2}},
	})
	c.Assert(want.ResumeNote, qt.Equals, "Next: the totals")
	c.Assert(want.ResumeUpdatedAt, qt.Equals, at.Add(time.Minute))

	root, _ := newGroups(c)
	f.mu.Lock()
	f.res = application.MutationResult{Outcome: application.OutcomeUnchanged, CommandType: ipc.MethodContextResume, Entity: root}
	f.mu.Unlock()
	res = result[ipc.MutationResult](c, p.call(2, ipc.MethodContextResume,
		jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+`","group_id":"`+groupA+`"}`)))
	wantGroup := ipc.GroupOf(root)
	c.Assert(res.Group, qt.DeepEquals, &wantGroup)
	c.Assert(res.Outcome, qt.Equals, ipc.Outcome("unchanged"))

	f.mu.Lock()
	f.err = &application.RevisionConflictError{Expected: 1, Current: entity}
	f.mu.Unlock()
	r := p.call(3, ipc.MethodContextPark, jsontext.Value(park))
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(r.Error.Data.Current, qt.DeepEquals, &want, qt.Commentf("the stored note, to show beside the new one"))

	f.mu.Lock()
	f.err, f.found = nil, false
	f.mu.Unlock()
	get := jsontext.Value(`{"workspace_id":"` + wsID + `"}`)
	c.Assert(result[ipc.GetContextResult](c, p.call(4, ipc.MethodContextGet, get)), qt.DeepEquals, ipc.GetContextResult{})
	c.Assert(string(p.call(5, ipc.MethodContextGet, get).Result), qt.Equals, `{}`, qt.Commentf("no card at all"))

	card := application.ContextCard{Entity: entity, Current: true, ResumedAt: at.Add(2 * time.Minute)}
	f.mu.Lock()
	f.card, f.found = card, true
	f.mu.Unlock()
	wantCard := ipc.ContextCardOf(card)
	c.Assert(result[ipc.GetContextResult](c, p.call(6, ipc.MethodContextGet, get)), qt.DeepEquals, ipc.GetContextResult{Card: &wantCard})

	f.mu.Lock()
	f.err = application.ErrNotFound
	f.mu.Unlock()
	c.Assert(code(c, p.call(7, ipc.MethodContextGet, get)), qt.Equals, ipc.CodeNotFound)

	// The recent contexts: none is an empty list, and each names its
	// task with its status or its group, archived or not.
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	c.Assert(string(p.call(8, ipc.MethodContextRecent, get).Result), qt.Equals, `{"contexts":[]}`)
	archived, _, err := root.Group.Archive(at.Add(3*time.Minute), owner(c).Principal)
	c.Assert(err, qt.IsNil)
	f.mu.Lock()
	f.recent = []application.RecentContext{
		{Entity: entity, ResumedAt: at.Add(2 * time.Minute), Current: true},
		{Entity: application.GroupEntity{Group: archived}, ResumedAt: at.Add(time.Minute)},
	}
	f.mu.Unlock()
	c.Assert(result[ipc.RecentContextsResult](c, p.call(9, ipc.MethodContextRecent, get)), qt.DeepEquals, ipc.RecentContextsResult{
		Contexts: []ipc.RecentContext{
			{
				Kind: "task", ID: parked.ID().String(), Title: parked.Record().Title, Status: "open",
				ResumedAt: at.Add(2 * time.Minute), Current: true,
			},
			{Kind: "group", ID: groupA, Name: archived.Record().Name, ArchivedAt: at.Add(3 * time.Minute), ResumedAt: at.Add(time.Minute)},
		},
	})
	r = p.call(10, ipc.MethodContextRecent, jsontext.Value(`{"workspace_id":"not a workspace"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
}
