package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestReviewTimeSurvivesSnoozeAndItsPlanRearms(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Check the synthetic delivery")
	initialTime := e.f.clock.Now().Add(time.Hour)
	first := setTaskReview(c, e, task.ID(), 0, initialTime, true)
	c.Assert(first.Reminder.IsZero(), qt.IsFalse)
	got := readTaskWithReview(c, e, task.ID())
	c.Assert(got.ReviewAt, qt.Equals, initialTime)
	c.Assert(got.Task.Deadline().Kind(), qt.Equals, domain.DeadlineNone)
	c.Assert(got.Reminders, qt.HasLen, 1)
	occurrence := got.Reminders[0].Record().Current
	e.f.clock.advance(2 * time.Hour)
	_, err := e.svc.SnoozeTask(bounded(c), e.owner, application.SnoozeTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), Until: e.f.clock.Now().Add(time.Hour),
	})
	c.Assert(err, qt.IsNil)
	page, err := e.svc.ListReviews(bounded(c), e.owner, application.ListReviews{Workspace: e.ws, Task: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Reviews, qt.HasLen, 1)
	c.Assert(page.Reviews[0].State, qt.Equals, domain.ReviewDue)
	c.Assert(page.Reviews[0].Review.ReviewAt, qt.Equals, initialTime)
	_, err = e.svc.ResolveReview(bounded(c), e.owner, application.ResolveReview{
		Workspace: e.ws, Key: e.f.key(), Task: task.ID(), Expected: first.Revision, State: domain.ReviewSatisfied,
	})
	c.Assert(err, qt.IsNil)
	stale, err := e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(),
		Alert: application.Alert{Occurrence: occurrence.ID, Generation: occurrence.Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(stale.Outcome, qt.Equals, application.OutcomeStaleAction)
	got = readTaskWithReview(c, e, task.ID())
	c.Assert(got.Task.Status(), qt.Equals, domain.StatusOpen)
	c.Assert(got.ReviewAt.IsZero(), qt.IsTrue)
	c.Assert(got.Reminders, qt.HasLen, 0)
	nextTime := e.f.clock.Now().Add(2 * time.Hour)
	next := setTaskReview(c, e, task.ID(), first.Revision+1, nextTime, true)
	c.Assert(next.ID, qt.Equals, first.ID)
	c.Assert(next.Reminder, qt.Equals, first.Reminder)
	got = readTaskWithReview(c, e, task.ID())
	c.Assert(got.Reminders, qt.HasLen, 1)
	c.Assert(got.Reminders[0].Record().Current.Generation, qt.Equals, occurrence.Generation+1)
	assertReviewRestores(c, e, next)
}

func TestUndatedTaskKeepsItsReviewWithoutAnAlert(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Read the synthetic proposal")
	at := e.f.clock.Now().Add(time.Hour)
	r := setTaskReview(c, e, task.ID(), 0, at, false)
	c.Assert(r.Reminder.IsZero(), qt.IsTrue)
	err := e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error { return tx.SaveReview(ctx, r) })
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("the stored review is at this revision already"))
	e.f.clock.advance(2 * time.Hour)
	page, err := e.svc.ListTasks(bounded(c), e.owner, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].ReviewAt, qt.Equals, at)
	_, err = e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
	})
	c.Assert(err, qt.IsNil)
	reviews, err := e.svc.ListReviews(bounded(c), e.owner, application.ListReviews{Workspace: e.ws, Task: task.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(reviews.Reviews[0].State, qt.Equals, domain.ReviewCanceled)
	c.Assert(readTaskWithReview(c, e, task.ID()).ReviewAt.IsZero(), qt.IsTrue)
}

func reviewTask(c *qt.C, e *provenanceEnv, title string) domain.Task {
	c.Helper()
	res, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), Title: title})
	c.Assert(err, qt.IsNil)
	return res.Task()
}

func setTaskReview(c *qt.C, e *provenanceEnv, task domain.TaskID, revision domain.Revision, at time.Time, alert bool,
) domain.ReviewCondition {
	c.Helper()
	res, err := e.svc.SetReview(bounded(c), e.owner, application.SetReview{
		Workspace: e.ws, Key: e.f.key(), Task: task, Expected: revision, At: at, Zone: "UTC", Alert: alert,
	})
	c.Assert(err, qt.IsNil)
	entity, ok := res.Entity.(application.ReviewEntity)
	c.Assert(ok, qt.IsTrue)
	return entity.Review
}

func readTaskWithReview(c *qt.C, e *provenanceEnv, task domain.TaskID) application.TaskEntity {
	c.Helper()
	got, err := e.svc.GetTask(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: task})
	c.Assert(err, qt.IsNil)
	return got
}

func assertReviewRestores(c *qt.C, e *provenanceEnv, review domain.ReviewCondition) {
	c.Helper()
	backup := filepath.Join(c.TempDir(), "review.sqlite")
	backUp(c, e.s, backup)
	_, want := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	result, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Manifest.Tables, qt.DeepEquals, want.Tables)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	got := readTaskWithReview(c, e, review.Task)
	c.Assert(got.ReviewAt, qt.Equals, review.ReviewAt)
	c.Assert(got.Reminders[0].ID(), qt.Equals, review.Reminder)
}
