package sqlite_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

func TestWaitingReviewChecksTheSelectedSourceOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	task := reviewTask(c, e.provenanceEnv, "Check the expected vendor reply")
	review := startSourceReview(c, e, task, domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "vendor-thread"})
	initial := sourceReview(c, e, task.ID())
	c.Assert(initial.SourceCheck.Status, qt.Equals, application.ReviewSourceUnavailable)
	c.Assert(initial.Alert, qt.IsTrue)
	_, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: domain.CapabilityDelta, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: 6 * time.Hour},
	})
	c.Assert(err, qt.IsNil)
	bootstrap, found := claimReviewCheck(c, e)
	c.Assert(found, qt.IsTrue, qt.Commentf("the newly enabled source has an initial scan"))
	finishReviewCheck(c, e, bootstrap, application.RunOutcome{Pages: 1})
	_, found = claimReviewCheck(c, e)
	c.Assert(found, qt.IsFalse)
	c.Assert(sourceReview(c, e, task.ID()).SourceCheck.Status, qt.Equals, application.ReviewSourceDeferred)

	e.f.clock.advance(100 * time.Minute)
	run, found := claimReviewCheck(c, e)
	c.Assert(found, qt.IsTrue)
	c.Assert(run.Trigger, qt.Equals, application.RunRequested)
	c.Assert(run.Resource, qt.Equals, e.resource)
	c.Assert(sourceReview(c, e, task.ID()).SourceCheck.Status, qt.Equals, application.ReviewSourceChecking)
	finishReviewCheck(c, e, run, application.RunOutcome{Pages: 1, Holes: 1})

	planned := listAlerts(c, e.svc, e.s).Upcoming
	c.Assert(planned, qt.HasLen, 1)
	assertReviewRestores(c, e.provenanceEnv, review)
	e.f.clock.advance(10 * time.Minute)
	_, found = claimReviewCheck(c, e)
	c.Assert(found, qt.IsFalse, qt.Commentf("restoring and crossing the review time must not claim a second check"))
	got := sourceReview(c, e, task.ID())
	c.Assert(got.SourceCheck.Status, qt.Equals, application.ReviewSourcePartial)
	c.Assert(got.SourceCheck.EndedAt.IsZero(), qt.IsFalse)
	c.Assert(got.State, qt.Equals, domain.ReviewDue)
	c.Assert(got.Alert, qt.IsTrue)
	c.Assert(got.Review.Reminder, qt.Equals, review.Reminder)

	c.Assert(namesOf(listAlerts(c, e.svc, e.s).Due), qt.DeepEquals, namesOf(planned))
	e.at = 111 // The collector reads through minute 121, after the reply.
	putReviewReply(e, "late", "vendor-thread", "vendor", sourceMinute(120))
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	assertSourceReviewSatisfied(c, e, task, review, changes[0].Evidence)
	c.Assert(listAlerts(c, e.svc, e.s).Due, qt.HasLen, 0)
	e.transition(c, task.ID(), task.Revision(), domain.ActionDelete)
	e.f.clock.advance(2 * time.Hour)
	purged, err := e.svc.PurgeDeleted(bounded(c), e.owner.Principal, window)
	c.Assert(err, qt.IsNil)
	c.Assert(purged.Tasks, qt.Equals, 1)
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM review_source_checks`), qt.DeepEquals, []int{0})
}

func claimReviewCheck(c *qt.C, e *collectionEnv) (application.SourceRun, bool) {
	c.Helper()
	out, ok, err := e.svc.ClaimSourceRun(bounded(c), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	return out.Run, ok
}

func finishReviewCheck(c *qt.C, e *collectionEnv, run application.SourceRun, result application.RunOutcome) {
	c.Helper()
	_, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: result,
	})
	c.Assert(err, qt.IsNil)
}
