package application_test

import (
	"errors"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// epoch is the epoch of the change feed of a new memStore.
const epoch = "epoch-1"

func (e *env) changes(after int64, limit int) application.ChangePage {
	e.c.Helper()
	return e.changesIn(epoch, after, limit)
}

func (e *env) changesIn(epoch string, after int64, limit int) application.ChangePage {
	e.c.Helper()
	page, err := e.svc.ListChanges(e.c.Context(), e.actor, application.ListChanges{
		Workspace: e.ws, Epoch: epoch, After: after, Limit: limit,
	})
	e.c.Assert(err, qt.IsNil)
	return page
}

// indexed asks for the page after the position (after, index), as a
// client that sends the index does.
func (e *env) indexed(after int64, index, limit int) application.ChangePage {
	e.c.Helper()
	page, err := e.svc.ListChanges(e.c.Context(), e.actor, application.ListChanges{
		Workspace: e.ws, Epoch: epoch, After: after, AfterIndex: index, Indexed: true, Limit: limit,
	})
	e.c.Assert(err, qt.IsNil)
	return page
}

func seqsOf(page application.ChangePage) []int64 {
	var out []int64
	for _, r := range page.Changes {
		out = append(out, r.Seq)
	}
	return out
}

func TestListChangesPagesByCommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for _, title := range []string{"a", "b", "c", "d", "e"} {
		e.create(title)
	}
	all := e.store.snapshot().changes

	tests := []struct {
		after int64
		limit int
		seqs  []int64
		next  int64
		more  bool
	}{
		{0, 2, []int64{1, 2}, 2, true},
		{2, 2, []int64{3, 4}, 4, true},
		{4, 2, []int64{5}, 5, false},
		{3, 2, []int64{4, 5}, 5, false},
		{0, 0, []int64{1, 2, 3, 4, 5}, 5, false},
		{5, 1, nil, 5, false},
	}
	for _, tc := range tests {
		page := e.changes(tc.after, tc.limit)
		comment := qt.Commentf("after %d, limit %d", tc.after, tc.limit)
		c.Assert(seqsOf(page), qt.DeepEquals, tc.seqs, comment)
		c.Assert([]any{page.Next, page.More, page.Reset}, qt.DeepEquals, []any{tc.next, tc.more, false}, comment)
	}
	c.Assert(e.changes(1, 1).Changes, qt.CmpEquals(cmpDomain), all[1:2], qt.Commentf("a page carries the stored records"))
}

// step is where a page of the feed ends and how many records it holds.
type step struct {
	Next  int64
	Index int
	More  bool
	Held  int
}

func stepOf(p application.ChangePage) step {
	return step{Next: p.Next, Index: p.NextIndex, More: p.More, Held: len(p.Changes)}
}

// TestListChangesSplitsOnlyAnOversizedCommit pages through a feed whose
// second commit holds more records than two pages: a page ends before a
// commit that does not fit beside the ones it holds, and splits a commit
// only when it alone does not fit. The pages hold every record once, in
// order.
func TestListChangesSplitsOnlyAnOversizedCommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	const full = application.MaxPageChanges
	e.store.commit(e.ws, 3)
	e.store.commit(e.ws, 2*full+5)
	e.store.commit(e.ws, 1)
	all := e.store.snapshot().changes

	var (
		got   []application.ChangeRecord
		steps []step
	)
	after, index := int64(0), 0
	for range 10 {
		page := e.indexed(after, index, 0)
		got, steps = append(got, page.Changes...), append(steps, stepOf(page))
		after, index = page.Next, page.NextIndex
		if !page.More {
			break
		}
	}
	c.Assert(steps, qt.DeepEquals, []step{
		{Next: 1, More: true, Held: 3},
		{Next: 1, Index: full, More: true, Held: full},
		{Next: 1, Index: 2 * full, More: true, Held: full},
		{Next: 3, Held: 6},
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), all, qt.Commentf("every record once, in order"))

	c.Assert(stepOf(e.indexed(1, full, 1)), qt.DeepEquals, step{Next: 1, Index: 2 * full, More: true, Held: full},
		qt.Commentf("the limit counts a split commit once"))
	c.Assert(stepOf(e.indexed(1, 2*full, 1)), qt.DeepEquals, step{Next: 2, More: true, Held: 5})
	c.Assert(e.indexed(1, 2*full+4, 0).Changes[0], qt.CmpEquals(cmpDomain), all[3+2*full+4],
		qt.Commentf("the last record of the commit"))
}

// TestListChangesRefusesASplitToAClientWithoutIndex checks that a client
// that sends no index pages as before through commits that fit a page,
// and gets an error, never a split page it would ask for again, at a
// commit that does not.
func TestListChangesRefusesASplitToAClientWithoutIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.store.commit(e.ws, 3)
	e.store.commit(e.ws, application.MaxPageChanges+1)
	e.store.commit(e.ws, 2)

	c.Assert(stepOf(e.changes(0, 0)), qt.DeepEquals, step{Next: 1, More: true, Held: 3})
	_, err := e.svc.ListChanges(t.Context(), e.actor, application.ListChanges{Workspace: e.ws, Epoch: epoch, After: 1})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	fe, ok := errors.AsType[*domain.FieldError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert([]string{fe.Field, fe.Reason, fe.Message}, qt.DeepEquals, []string{
		"after_index", domain.ReasonRequired, "this commit is larger than one page; this client must send after_index",
	})
	c.Assert(stepOf(e.changes(2, 0)), qt.DeepEquals, step{Next: 3, Held: 2}, qt.Commentf("past the commit, it pages again"))
}

// TestListChangesHoldsAFullPage reads exactly as many records as a page
// holds: one commit of that size is a whole page, and a commit after it
// starts the next page.
func TestListChangesHoldsAFullPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.store.commit(e.ws, application.MaxPageChanges)
	e.store.commit(e.ws, 1)

	c.Assert(stepOf(e.changes(0, 1)), qt.DeepEquals, step{Next: 1, More: true, Held: application.MaxPageChanges})
	c.Assert(stepOf(e.changes(0, 0)), qt.DeepEquals, step{Next: 1, More: true, Held: application.MaxPageChanges})
	c.Assert(stepOf(e.changes(1, 0)), qt.DeepEquals, step{Next: 2, Held: 1})
}

// TestListChangesResetsAnIndexItDidNotGive checks the positions with an
// index that no page gives: past the end of its commit, which the store
// answers with the records of the next commit or none, after the last
// commit, and without an epoch.
func TestListChangesResetsAnIndexItDidNotGive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.store.commit(e.ws, 3)
	e.store.commit(e.ws, 4)
	e.store.commit(e.ws, 2)

	tests := []struct {
		name  string
		epoch string
		after int64
		index int
	}{
		{"just past the end of the first commit", epoch, 0, 3},
		{"far past the end of the first commit", epoch, 0, 7},
		{"past the end of the second commit", epoch, 1, 4},
		{"past the end of the last commit", epoch, 2, 2},
		{"after the last commit", epoch, 3, 1},
		{"without an epoch", "", 0, 1},
	}
	for _, tc := range tests {
		page, err := e.svc.ListChanges(t.Context(), e.actor, application.ListChanges{
			Workspace: e.ws, Epoch: tc.epoch, After: tc.after, AfterIndex: tc.index, Indexed: true,
		})
		c.Assert(err, qt.IsNil)
		c.Assert(page, qt.DeepEquals, application.ChangePage{Epoch: epoch, Next: 3, Reset: true}, qt.Commentf("%s", tc.name))
	}
	c.Assert(seqsOf(e.indexed(1, 3, 0)), qt.DeepEquals, []int64{2, 3, 3}, qt.Commentf("the last record of a commit is a position"))
}

func TestListChangesResetsOutsideTheFeed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.store.setFeed(e.ws, 5, 7)

	for _, after := range []int64{0, 4, 8} {
		page := e.changes(after, 0)
		c.Assert(page, qt.DeepEquals, application.ChangePage{Epoch: epoch, Next: 7, Reset: true}, qt.Commentf("after %d", after))
	}
	for _, after := range []int64{5, 7} {
		page := e.changes(after, 0)
		c.Assert(page.Reset, qt.IsFalse, qt.Commentf("after %d is inside the feed", after))
		c.Assert(page.Next, qt.Equals, int64(7))
	}
}

// TestListChangesFencesOtherEpochs checks that only a position of the
// feed's own epoch continues: one without an epoch, or from the epoch
// before a restore, resets even when its sequence exists again.
func TestListChangesFencesOtherEpochs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for _, title := range []string{"a", "b", "c"} {
		e.create(title)
	}
	reset := func(epoch string) application.ChangePage {
		return application.ChangePage{Epoch: epoch, Next: 3, Reset: true}
	}

	c.Assert(seqsOf(e.changesIn("", 0, 0)), qt.DeepEquals, []int64{1, 2, 3}, qt.Commentf("the beginning needs no epoch"))
	c.Assert(seqsOf(e.changesIn(epoch, 0, 0)), qt.DeepEquals, []int64{1, 2, 3})
	c.Assert(seqsOf(e.changesIn(epoch, 1, 0)), qt.DeepEquals, []int64{2, 3})
	c.Assert(e.changesIn("", 1, 0), qt.DeepEquals, reset(epoch), qt.Commentf("a position without its epoch"))
	c.Assert(e.changesIn("epoch-0", 1, 0), qt.DeepEquals, reset(epoch), qt.Commentf("a position of another epoch"))
	c.Assert(e.changesIn("epoch-0", 0, 0), qt.DeepEquals, reset(epoch), qt.Commentf("the beginning of another epoch"))

	e.store.setEpoch("epoch-2")
	c.Assert(e.changesIn(epoch, 1, 0), qt.DeepEquals, reset("epoch-2"), qt.Commentf("the epoch before a restore"))
	page := e.changesIn("epoch-2", 1, 0)
	c.Assert([]any{seqsOf(page), page.Epoch, page.Reset}, qt.DeepEquals, []any{[]int64{2, 3}, "epoch-2", false})
}

func TestListChangesValidates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	tests := []struct {
		name  string
		q     application.ListChanges
		field string
	}{
		{"no workspace", application.ListChanges{}, "workspace_id"},
		{"negative position", application.ListChanges{Workspace: e.ws, After: -1}, "after_seq"},
		{"negative index", application.ListChanges{Workspace: e.ws, AfterIndex: -1, Indexed: true}, "after_index"},
		{"epoch too long", application.ListChanges{Workspace: e.ws, Epoch: strings.Repeat("ж", application.MaxEpochLength+1)}, "epoch"},
		{"limit too large", application.ListChanges{Workspace: e.ws, Limit: application.MaxPageSize + 1}, "limit"},
		{"negative limit", application.ListChanges{Workspace: e.ws, Limit: -1}, "limit"},
	}
	for _, tc := range tests {
		_, err := e.svc.ListChanges(t.Context(), e.actor, tc.q)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		fe, ok := errors.AsType[*domain.FieldError](err)
		c.Assert(ok, qt.IsTrue)
		c.Assert(fe.Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
	}
	page, err := e.svc.ListChanges(t.Context(), e.actor, application.ListChanges{Workspace: e.ws, Limit: application.MaxPageSize})
	c.Assert(err, qt.IsNil)
	c.Assert(page, qt.DeepEquals, application.ChangePage{Epoch: epoch})
	page, err = e.svc.ListChanges(t.Context(), e.actor, application.ListChanges{
		Workspace: e.ws, Epoch: strings.Repeat("ж", application.MaxEpochLength),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(page, qt.DeepEquals, application.ChangePage{Epoch: epoch, Reset: true},
		qt.Commentf("the longest epoch is not this feed's, so the start in it resets"))
}

func TestListChangesIsAuthorized(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.create("Visible")

	_, err := e.svc.ListChanges(t.Context(), application.Actor{Principal: e.principal()}, application.ListChanges{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a stranger does not learn that the workspace exists"))

	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	page, err := e.svc.ListChanges(t.Context(), reader, application.ListChanges{Workspace: e.ws})
	c.Assert(err, qt.IsNil, qt.Commentf("the read scope reads the feed"))
	c.Assert(seqsOf(page), qt.DeepEquals, []int64{1})

	_, err = e.svc.RevokeClient(t.Context(), e.actor, "reader")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ListChanges(t.Context(), reader, application.ListChanges{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
}
