package sqlite_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

func TestReviewWaitsForANewMatchingReply(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	task := reviewTask(c, e.provenanceEnv, "Consider the proposal after the vendor replies")
	r := startSourceReview(c, e, task, domain.ReviewPredicate{
		Kind: domain.ReviewReply, Thread: "review-thread", ExpectedActor: "vendor",
	})
	putReviewReply(e, "old-message", "review-thread", "vendor", sourceMinute(0))
	e.scan(c)
	putReviewReply(e, "someone-else", "review-thread", "observer", sourceMinute(2))
	e.scan(c)
	putReviewReply(e, "other-conversation", "different-thread", "vendor", sourceMinute(3))
	e.scan(c)
	held := sourceReview(c, e, task.ID())
	same(c, held.Review, r)
	c.Assert(held.Alert, qt.IsTrue)
	putReviewReply(e, "review-thread", "review-thread", "vendor", sourceMinute(4))
	e.scan(c)
	same(c, sourceReview(c, e, task.ID()).Review, r)

	putReviewReply(e, "response", "review-thread", "vendor", sourceMinute(5))
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	resolved := assertSourceReviewSatisfied(c, e, task, r, changes[0].Evidence)
	putReviewReply(e, "response", "review-thread", "vendor", sourceMinute(5))
	e.scan(c)
	same(c, sourceReview(c, e, task.ID()), resolved)
}

func TestSourceReviewNeedsAnObservedOpenToDoneTransition(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	task := reviewTask(c, e.provenanceEnv, "Review the outcome without completing this task")
	e.source.Put(e.account, e.resource, fake.Object{ID: "ticket", Title: "Request", Done: true, At: sourceMinute(1)})
	e.scan(c)
	r := startSourceReview(c, e, task, domain.ReviewPredicate{Kind: domain.ReviewSourceDone, ExternalID: "ticket"})
	e.source.Put(e.account, e.resource, fake.Object{ID: "ticket", Title: "Edited closed request", Done: true, At: sourceMinute(2)})
	e.scan(c)
	same(c, sourceReview(c, e, task.ID()).Review, r)
	e.source.Put(e.account, e.resource, fake.Object{ID: "ticket", Title: "Reopened request", At: sourceMinute(3)})
	e.scan(c)
	same(c, sourceReview(c, e, task.ID()).Review, r)
	e.source.Put(e.account, e.resource, fake.Object{ID: "ticket", Title: "Finished request", Done: true, At: sourceMinute(4)})
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	assertSourceReviewSatisfied(c, e, task, r, changes[0].Evidence)
}

func startSourceReview(c *qt.C, e *collectionEnv, task domain.Task, p domain.ReviewPredicate) domain.ReviewCondition {
	c.Helper()
	// Store a start between the old event and the subsequent source events.
	e.f.clock.advance(sourceMinute(1).Sub(e.f.clock.Now()))
	p.Connection, p.Resource = e.conn.ID(), e.resource
	result, err := e.svc.SetReview(bounded(c), e.owner, application.SetReview{
		Workspace: e.ws, Key: e.f.key(), Task: task.ID(), At: sourceMinute(120), Predicate: p, Alert: true,
	})
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(10 * time.Minute)
	review, ok := result.Entity.(application.ReviewEntity)
	c.Assert(ok, qt.IsTrue)
	return review.Review
}

func putReviewReply(e *collectionEnv, id, thread, sender string, at time.Time) {
	src := contract.Source{Account: e.account, Resource: e.resource}
	e.source.PutRaw(e.account, e.resource, contract.Item{
		ExternalID: id, Version: "reply", Kind: "message", Thread: thread, Title: "Synthetic reply",
		URL: e.source.URLPrefixes(src)[0] + id, Author: contract.Party{Handle: sender}, CreatedAt: at, UpdatedAt: at,
	})
}

func sourceReview(c *qt.C, e *collectionEnv, task domain.TaskID) application.ReviewView {
	c.Helper()
	list, err := e.svc.ListReviews(bounded(c), e.owner, application.ListReviews{Workspace: e.ws, Task: task})
	c.Assert(err, qt.IsNil)
	c.Assert(list.Reviews, qt.HasLen, 1)
	return list.Reviews[0]
}

func assertSourceReviewSatisfied(c *qt.C, e *collectionEnv, task domain.Task, before domain.ReviewCondition,
	id domain.EvidenceID,
) application.ReviewView {
	c.Helper()
	got := sourceReview(c, e, task.ID())
	c.Assert(got.State, qt.Equals, domain.ReviewSatisfied)
	c.Assert(got.Review.Revision, qt.Equals, before.Revision+1)
	c.Assert(got.Review.Evidence.Evidence, qt.Equals, id)
	c.Assert(got.Review.Evidence.Revision > 0, qt.IsTrue)
	c.Assert(got.Review.Reminder, qt.Equals, before.Reminder)
	c.Assert(got.Alert, qt.IsFalse)
	held := readTaskWithReview(c, e.provenanceEnv, task.ID())
	same(c, held.Task.Record(), task.Record())
	c.Assert(held.Reminders, qt.HasLen, 0)
	return got
}
