package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

func identityDetail(c *qt.C, e *collectionEnv, id domain.TaskID) application.TaskDetail {
	c.Helper()
	d, err := e.svc.GetTaskDetail(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: id})
	c.Assert(err, qt.IsNil)
	return d
}

func identityPair(c *qt.C, e *collectionEnv, a, b domain.TaskID, merge bool) application.ChangeTaskIdentity {
	c.Helper()
	root, member := identityDetail(c, e, a), identityDetail(c, e, b)
	return application.ChangeTaskIdentity{
		Workspace: e.ws, Key: e.f.key(), Canonical: a, Member: b, CanonicalRevision: root.Task.Task.Revision(),
		MemberRevision: member.Task.Task.Revision(), MemberPlan: member.IdentityPlan, KeepCanonical: merge,
	}
}

func expectEvidenceCount(c *qt.C, e *collectionEnv, id domain.TaskID, n int) {
	c.Helper()
	c.Assert(e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		proposals, err := tx.Proposals(ctx, e.ws, application.ProposalFilter{Task: id}, 10)
		c.Assert(proposals, qt.HasLen, n)
		return err
	}), qt.IsNil)
}

func TestTaskAliasesSurviveRescanRestoreAndSplit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	accept := func(id string, at int) domain.TaskID {
		c.Helper()
		e.put(id, "Review the release", at)
		e.scan(c)
		list := e.proposals(c)
		c.Assert(list, qt.HasLen, 1)
		p := list[0].Proposal
		result, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
			Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		})
		c.Assert(err, qt.IsNil)
		return result.Task().ID()
	}
	a, b := accept("request", 1), accept("also", 2)
	c.Assert(a, qt.Not(qt.Equals), b)
	at := e.f.clock.Now().Add(2 * time.Hour)
	review := setTaskReview(c, e.provenanceEnv, b, 0, at, true)
	merge := identityPair(c, e, a, b, true)
	original := identityDetail(c, e, b).Task.Reminders[0].Record()
	result, err := e.svc.MergeTasks(bounded(c), e.owner, merge)
	c.Assert(err, qt.IsNil)
	expectEvidenceCount(c, e, a, 2)
	e.put("also", "Updated request", 3)
	e.scan(c)
	e.resync(c)
	c.Assert(e.proposals(c), qt.HasLen, 0)
	assertContextSeenRestores(c, e.provenanceEnv)
	again, err := e.svc.MergeTasks(bounded(c), e.owner, merge)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.CommitSeq, qt.Equals, result.CommitSeq)
	expectEvidenceCount(c, e, a, 2)
	c.Assert(identityDetail(c, e, a).Identity.Aliases[0], qt.Equals, b)
	alias := identityDetail(c, e, b)
	c.Assert(alias.Identity.MergedInto, qt.Equals, a)
	c.Assert(alias.Task.Reminders[0].Record().Current.State, qt.Equals, domain.OccurrenceCanceled)
	_, err = e.svc.SplitTasks(bounded(c), e.owner, identityPair(c, e, a, b, false))
	c.Assert(err, qt.IsNil)
	assertContextSeenRestores(c, e.provenanceEnv)
	expectEvidenceCount(c, e, a, 1)
	expectEvidenceCount(c, e, b, 1)
	revived := identityDetail(c, e, b)
	c.Assert(revived.Task.ReviewAt, qt.Equals, at)
	c.Assert(revived.Task.Reminders, qt.HasLen, 1)
	plan := revived.Task.Reminders[0].Record()
	c.Assert(plan.ID, qt.Equals, review.Reminder)
	c.Assert(plan.Recipient, qt.Equals, original.Recipient)
	c.Assert(plan.Current.Generation > original.Current.Generation, qt.IsTrue)
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM task_identity_decisions"), qt.DeepEquals, []int{2})
	c.Assert(column[int](c, e.f.raw(), "SELECT COUNT(*) FROM task_aliases"), qt.DeepEquals, []int{0})
}

func TestCompletionAndMergeCannotBothCommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	a := reviewTask(c, e.provenanceEnv, "First")
	b := reviewTask(c, e.provenanceEnv, "Second")
	merge := identityPair(c, e, a.ID(), b.ID(), true)
	complete := application.CompleteTask{Workspace: e.ws, Key: e.f.key(), ID: a.ID(), ExpectedRevision: a.Revision()}
	ctx := bounded(c)
	results := make(chan error, 2)
	go func() { _, err := e.svc.MergeTasks(ctx, e.owner, merge); results <- err }()
	go func() { _, err := e.svc.CompleteTask(ctx, e.owner, complete); results <- err }()
	var applied, stale int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			applied++
		case errors.Is(err, application.ErrRevisionConflict):
			stale++
		default:
			c.Fatal(err)
		}
	}
	c.Assert(applied, qt.Equals, 1)
	c.Assert(stale, qt.Equals, 1)
	root, member := identityDetail(c, e, a.ID()), identityDetail(c, e, b.ID())
	c.Assert(member.Task.Task.Archived(), qt.Equals, root.Task.Task.Status() != domain.StatusCompleted)
	c.Assert(member.Identity.MergedInto.IsZero(), qt.Equals, !member.Task.Task.Archived())
}

func TestMergedReviewHiddenBeforePagingAndRestoredBySplit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	a := reviewTask(c, e.provenanceEnv, "First").ID()
	b := reviewTask(c, e.provenanceEnv, "Second").ID()
	at := e.f.clock.Now().Add(time.Hour)
	review := setTaskReview(c, e.provenanceEnv, b, 0, at, true)
	e.f.clock.advance(2 * time.Hour)
	page := func() application.ReviewPage {
		list, err := e.svc.ListReviews(bounded(c), e.owner, application.ListReviews{Workspace: e.ws, Limit: 1})
		c.Assert(err, qt.IsNil)
		return list
	}
	c.Assert(page().Reviews[0].State, qt.Equals, domain.ReviewDue)
	_, err := e.svc.MergeTasks(bounded(c), e.owner, identityPair(c, e, a, b, true))
	c.Assert(err, qt.IsNil)
	assertContextSeenRestores(c, e.provenanceEnv)
	c.Assert(page().Reviews, qt.HasLen, 0)
	c.Assert(identityDetail(c, e, b).Task.ReviewAt, qt.Equals, at)
	first := setTaskReview(c, e.provenanceEnv, a, 0, at.Add(3*time.Hour), false)
	c.Assert(page().Reviews[0].Review.ID, qt.Equals, first.ID)
	c.Assert(page().More, qt.IsFalse)
	_, err = e.svc.SplitTasks(bounded(c), e.owner, identityPair(c, e, a, b, false))
	c.Assert(err, qt.IsNil)
	c.Assert(page().More, qt.IsTrue)
	restored, err := e.svc.ListReviews(bounded(c), e.owner, application.ListReviews{Workspace: e.ws, Task: b})
	c.Assert(err, qt.IsNil)
	c.Assert(restored.Reviews[0].Review.ID, qt.Equals, review.ID)
	c.Assert(restored.Reviews[0].State, qt.Equals, domain.ReviewDue)
	c.Assert(restored.Reviews[0].Alert, qt.IsFalse)
}
