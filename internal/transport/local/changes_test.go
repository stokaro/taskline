package local_test

import (
	"context"
	"encoding/json/v2"
	"math"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestListChanges runs its cases one after another on one server, so a
// server that stops answering costs one wait instead of one per case.
func TestListChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	ws := mustParse(c, wsID, domain.ParseWorkspaceID)
	var got []application.ListChanges
	answer := func(page application.ChangePage, err error) {
		fake.changes = func(_ context.Context, q application.ListChanges) (application.ChangePage, error) {
			got = append(got, q)
			return page, err
		}
	}
	srv := newServer(c, fake)
	p := connect(c, srv)
	p.hello()

	answer(application.ChangePage{
		Changes: []application.ChangeRecord{
			{Workspace: ws, Seq: 8, Kind: "task", ID: taskA, Revision: 3, Op: application.ChangeChanged, CommittedAt: at},
			{
				Workspace: ws, Seq: 9, Ordinal: 1, Kind: "task", ID: taskA, Revision: 3, Op: application.ChangeDerived,
				CommittedAt: at.Add(time.Second),
			},
		},
		Epoch: "3f2a", Next: 9, More: true,
	}, nil)
	r := p.call(1, ipc.MethodChangesList, map[string]any{"workspace_id": wsID, "epoch": "3f2a", "after_seq": 7, "limit": 2})
	c.Assert(string(r.Result), qt.Equals, `{"epoch":"3f2a","changes":[`+
		`{"seq":8,"kind":"task","id":"`+taskA+`","revision":3,"op":"changed"},`+
		`{"seq":9,"kind":"task","id":"`+taskA+`","revision":3,"op":"derived"}],"next_seq":9,"more":true,"reset":false}`)

	answer(application.ChangePage{Epoch: "3f2b", Next: 12, Reset: true}, nil)
	reset := result[ipc.ListChangesResult](c, p.call(2, ipc.MethodChangesList, map[string]any{"workspace_id": wsID}))
	c.Assert(reset, qt.DeepEquals, ipc.ListChangesResult{Epoch: "3f2b", Changes: []ipc.Change{}, NextSeq: 12, Reset: true})
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.ListChanges{
		{Workspace: ws, Epoch: "3f2a", After: 7, Limit: 2},
		{Workspace: ws},
	}, qt.Commentf("absent members are the defaults"))

	r = p.call(3, ipc.MethodChangesList, map[string]any{"workspace_id": "nope"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "workspace_id", Reason: "invalid_id", Message: "the workspace_id must be a lowercase canonical UUID"},
	})
	r = p.call(4, ipc.MethodChangesList, map[string]any{"workspace_id": wsID, "since": 1})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("an unknown member is refused"))
	answer(application.ChangePage{}, domain.Invalid("after_seq", domain.ReasonInvalidValue, "the position must not be negative"))
	r = p.call(5, ipc.MethodChangesList, map[string]any{"workspace_id": wsID, "after_seq": -1})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "after_seq", Reason: "invalid_value", Message: "the position must not be negative"},
	})
	c.Assert(got, qt.HasLen, 3, qt.Commentf("invalid params never reach the command layer"))

	// An MCP client with the read scope may read the feed.
	actor := asClient(c, fake, domain.ScopeRead)
	before := len(fake.actors)
	answer(application.ChangePage{Epoch: "3f2a", Next: 1}, nil)
	agent := connect(c, srv)
	result[ipc.HelloResult](c, agent.call(1, ipc.MethodHello, clientHello("codex-personal")))
	page := result[ipc.ListChangesResult](c, agent.call(2, ipc.MethodChangesList, map[string]any{"workspace_id": wsID}))
	c.Assert(page, qt.DeepEquals, ipc.ListChangesResult{Epoch: "3f2a", Changes: []ipc.Change{}, NextSeq: 1})
	c.Assert(fake.actors[before:], qt.CmpEquals(cmpDomain), []application.Actor{actor, actor},
		qt.Commentf("hello and the feed run as the client, which the command layer checks"))
}

// TestListChangesCarriesTheIndex checks that after_index reaches the
// command layer, as a client that continues inside a commit, only when the
// client sends it, 0 included, and that next_index comes back.
func TestListChangesCarriesTheIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	ws := mustParse(c, wsID, domain.ParseWorkspaceID)
	var got []application.ListChanges
	fake.changes = func(_ context.Context, q application.ListChanges) (application.ChangePage, error) {
		got = append(got, q)
		return application.ChangePage{Epoch: "3f2a", Next: 7, NextIndex: application.MaxPageChanges, More: true}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	for i, params := range []map[string]any{
		{"workspace_id": wsID, "epoch": "3f2a", "after_seq": 7, "after_index": 2048},
		{"workspace_id": wsID, "epoch": "3f2a", "after_seq": 7, "after_index": 0},
		{"workspace_id": wsID, "epoch": "3f2a", "after_seq": 7},
	} {
		page := result[ipc.ListChangesResult](c, p.call(i+1, ipc.MethodChangesList, params))
		c.Assert([]any{page.NextSeq, page.NextIndex, page.More}, qt.DeepEquals, []any{int64(7), application.MaxPageChanges, true})
	}
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.ListChanges{
		{Workspace: ws, Epoch: "3f2a", After: 7, AfterIndex: 2048, Indexed: true},
		{Workspace: ws, Epoch: "3f2a", After: 7, Indexed: true},
		{Workspace: ws, Epoch: "3f2a", After: 7},
	})
	r := p.call(4, ipc.MethodChangesList, map[string]any{"workspace_id": wsID, "after_index": "2"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("an index that is not a number"))
	c.Assert(got, qt.HasLen, 3)
}

// TestAFullPageFitsTheBudget pins the record cap of the command layer
// against the byte budget of a page: a full page of records of the largest
// size the store admits (a kind of 64 characters, the largest sequence and
// revision) fits, so the first commit a page keeps never crosses it.
func TestAFullPageFitsTheBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	worst := ipc.Change{
		Seq: math.MaxInt64, Kind: strings.Repeat("z", 64), ID: "ffffffff-ffff-4fff-bfff-ffffffffffff", Revision: math.MaxInt64,
		Op: ipc.ChangeOp(application.ChangeChanged),
	}
	b, err := json.Marshal(worst)
	c.Assert(err, qt.IsNil)
	c.Assert(len(b)+1, qt.Equals, 192, qt.Commentf("a record and its comma, as the cap's comment says"))
	c.Assert((len(b)+1)*application.MaxPageChanges <= ipc.PageBudget, qt.IsTrue)
}

// TestRequestIDsReachTheCommandLayer checks that the command layer runs
// each request under the ID the server gives it, with the boot ID of the
// server first, and that an error names the same ID.
func TestRequestIDsReachTheCommandLayer(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	var seen []string
	fake.changes = func(ctx context.Context, q application.ListChanges) (application.ChangePage, error) {
		seen = append(seen, application.RequestID(ctx))
		if q.After == 1 {
			return application.ChangePage{}, domain.Invalid("after_seq", domain.ReasonInvalidValue, "refused")
		}
		return application.ChangePage{Epoch: "3f2a"}, nil
	}
	p := connect(c, newServerWith(c, fake, func(cfg *local.Config) { cfg.Boot = "0123456789ab" }))
	p.hello()

	result[ipc.ListChangesResult](c, p.call(2, ipc.MethodChangesList, map[string]any{"workspace_id": wsID}))
	r := p.call(3, ipc.MethodChangesList, map[string]any{"workspace_id": wsID, "after_seq": 1})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(seen, qt.HasLen, 2)
	c.Assert(seen[0], qt.Matches, `0123456789ab-[1-9][0-9]*`)
	c.Assert(seen[1], qt.Equals, r.Error.Data.RequestID, qt.Commentf("the error names the request the command layer ran"))
	c.Assert(seen[1], qt.Not(qt.Equals), seen[0])
}
