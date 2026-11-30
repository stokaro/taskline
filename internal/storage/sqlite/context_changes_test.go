package sqlite_test

import (
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestContextSeenAcknowledgesOnlyWhatWasExposed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Prepare the project briefing")
	other := reviewTask(c, e, "Other context")
	target := domain.TaskContext(task.ID())
	initial := recordContextChange(c, e, target, domain.ContextItem{}, "The review is on Thursday.")
	first := changesOfContext(c, e, target)
	c.Assert(first.Changes, qt.HasLen, 1)
	id := first.Changes[0].Change.Sequence
	same(c, changesOfContext(c, e, target), first)

	formatted := recordContextChange(c, e, target, initial, "The review is on\nThursday.")
	c.Assert(formatted.Revision, qt.Equals, initial.Revision+1)
	same(c, changesOfContext(c, e, target), first)
	newer := recordContextChange(c, e, target, formatted, "The review moved to Friday.")
	boundedPage := changesOfContext(c, e, target)
	c.Assert(boundedPage.More, qt.IsTrue)
	c.Assert(boundedPage.Changes[0].Change.Sequence, qt.Equals, id)

	cmd := application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{id, id + 1}}
	_, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the off-page change was not exposed"))
	c.Assert(changesOfContext(c, e, target).Changes[0].Change.Sequence, qt.Equals, id)

	cmd = application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: domain.TaskContext(other.ID()), ChangeIDs: []int64{id}}
	_, err = e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an exposure belongs to its original context"))

	cmd = application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{id}}
	marked, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(marked.Outcome, qt.Equals, application.OutcomeApplied)
	replay, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)

	assertContextSeenRestores(c, e)
	left := changesOfContext(c, e, target)
	c.Assert(left.Changes, qt.HasLen, 1)
	c.Assert(left.Changes[0].Change.Sequence > id, qt.IsTrue)
	c.Assert(left.Changes[0].View.Item.Revision, qt.Equals, newer.Revision)
	c.Assert(left.Changes[0].View.Item.Statement.Text, qt.Equals, "The review moved to Friday.")
	c.Assert(left.More, qt.IsFalse)
	c.Assert(readTaskWithReview(c, e, task.ID()).Task.Revision(), qt.Equals, task.Revision())
}

func recordContextChange(c *qt.C, e *provenanceEnv, target domain.ContextTarget, before domain.ContextItem, text string,
) domain.ContextItem {
	c.Helper()
	res, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target, ID: before.ID, Expected: before.Revision,
		Statement: domain.ContextStatement{Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: text},
	})
	c.Assert(err, qt.IsNil)
	item, ok := res.Entity.(application.ContextItemEntity)
	c.Assert(ok, qt.IsTrue)
	return item.Item
}

func changesOfContext(c *qt.C, e *provenanceEnv, scope domain.ContextTarget) application.ContextChangePage {
	c.Helper()
	page, err := e.svc.ListContextChanges(bounded(c), e.owner, application.ContextChangeQuery{Workspace: e.ws, Target: scope, Limit: 1})
	c.Assert(err, qt.IsNil)
	return page
}

func assertContextSeenRestores(c *qt.C, e *provenanceEnv) {
	c.Helper()
	backup := filepath.Join(c.TempDir(), "context-seen.sqlite")
	backUp(c, e.s, backup)
	_, manifest := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	got, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Manifest.Tables, qt.DeepEquals, manifest.Tables)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
}
