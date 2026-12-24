package application_test

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// cmpReview compares the identifiers of reviews by value.
var cmpReview = cmpopts.EquateComparable(domain.ReviewConditionID{})

// setReview sets the review of the task, in UTC unless the command names
// another time zone.
func (e *env) setReview(cmd application.SetReview) (domain.ReviewCondition, error) {
	e.c.Helper()
	cmd.Workspace, cmd.Key = e.ws, e.key()
	res, err := e.svc.SetReview(e.c.Context(), e.actor, cmd)
	if err != nil {
		return domain.ReviewCondition{}, err
	}
	entity, ok := res.Entity.(application.ReviewEntity)
	e.c.Assert(ok, qt.IsTrue)
	return entity.Review, nil
}

func (e *env) mustSetReview(cmd application.SetReview) domain.ReviewCondition {
	e.c.Helper()
	r, err := e.setReview(cmd)
	e.c.Assert(err, qt.IsNil)
	return r
}

func (e *env) resolveReview(task domain.TaskID, expected domain.Revision, state domain.ReviewState) (domain.ReviewCondition, error) {
	e.c.Helper()
	res, err := e.svc.ResolveReview(e.c.Context(), e.actor, application.ResolveReview{
		Workspace: e.ws, Key: e.key(), Task: task, Expected: expected, State: state,
	})
	if err != nil {
		return domain.ReviewCondition{}, err
	}
	entity, ok := res.Entity.(application.ReviewEntity)
	e.c.Assert(ok, qt.IsTrue)
	return entity.Review, nil
}

func (e *env) reviews(q application.ListReviews) application.ReviewPage {
	e.c.Helper()
	q.Workspace = e.ws
	page, err := e.svc.ListReviews(e.c.Context(), e.actor, q)
	e.c.Assert(err, qt.IsNil)
	return page
}

// review returns the review of the task as a list shows it.
func (e *env) review(task domain.TaskID) application.ReviewView {
	e.c.Helper()
	page := e.reviews(application.ListReviews{Task: task})
	e.c.Assert(page.Reviews, qt.HasLen, 1)
	return page.Reviews[0]
}

func (e *env) read(task domain.TaskID) application.TaskEntity {
	e.c.Helper()
	got, err := e.svc.GetTask(e.c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: task})
	e.c.Assert(err, qt.IsNil)
	return got
}

// TestReviewAlertsOnceAndRearms follows one review and the reminder it
// alerts with from its first time to its second.
func TestReviewAlertsOnceAndRearms(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	task := e.create("Check the delivery").Task()
	at := e.now().Add(time.Hour)
	first := e.mustSetReview(application.SetReview{Task: task.ID(), At: at, Zone: "Europe/Vienna", Alert: true})
	c.Assert(first.Revision, qt.Equals, domain.Revision(1))
	c.Assert(first.TimeZone, qt.Equals, "Europe/Vienna")
	c.Assert(first.StartedAt, qt.Equals, e.now())
	entries := e.lastAudit().Affected
	c.Assert(entries, qt.HasLen, 2)
	c.Assert(entries[0].Kind, qt.Equals, application.KindReview)
	c.Assert([]domain.Revision{entries[0].Before, entries[0].After}, qt.DeepEquals, []domain.Revision{0, 1})
	c.Assert(entries[1].ID, qt.Equals, first.Reminder.String())

	got := e.read(task.ID())
	c.Assert(got.ReviewAt, qt.Equals, at)
	c.Assert(got.Reminders, qt.HasLen, 1)
	c.Assert(got.Reminders[0].Record().At, qt.Equals, at)
	view := e.review(task.ID())
	c.Assert(view.Alert, qt.IsTrue)
	c.Assert(view.State, qt.Equals, domain.ReviewWaiting)
	c.Assert(view.SourceCheck, qt.Equals, application.ReviewSourceCheck{}, qt.Commentf("the review waits for no source"))

	// The same time again leaves the reminder as it is.
	generation := got.Reminders[0].Record().Current.Generation
	same := e.mustSetReview(application.SetReview{Task: task.ID(), Expected: 1, At: at, Alert: true})
	c.Assert(same.TimeZone, qt.Equals, "UTC")
	c.Assert(e.lastAudit().Affected, qt.HasLen, 1)
	c.Assert(e.read(task.ID()).Reminders[0].Record().Current.Generation, qt.Equals, generation)
	moved := e.mustSetReview(application.SetReview{Task: task.ID(), Expected: 2, At: at.Add(time.Hour), Alert: true})
	c.Assert(moved.ID == first.ID && moved.Reminder == first.Reminder, qt.IsTrue)
	c.Assert(e.lastAudit().Affected, qt.HasLen, 2, qt.Commentf("the review and its reminder"))
	c.Assert(e.read(task.ID()).Reminders[0].Record().Current.Generation, qt.Equals, generation+1)
	occurrence := e.read(task.ID()).Reminders[0].Record().Current

	e.clock.advance(2 * time.Hour)
	c.Assert(e.review(task.ID()).State, qt.Equals, domain.ReviewDue, qt.Commentf("the review is due at its time"))
	done, err := e.resolveReview(task.ID(), 3, domain.ReviewSatisfied)
	c.Assert(err, qt.IsNil)
	c.Assert(done.Revision, qt.Equals, domain.Revision(4))
	c.Assert(done.ResolvedBy == e.actor.Principal, qt.IsTrue)
	c.Assert(e.review(task.ID()).Alert, qt.IsFalse)
	stale, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(),
		Alert: application.Alert{Occurrence: occurrence.ID, Generation: occurrence.Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(stale.Outcome, qt.Equals, application.OutcomeStaleAction)
	got = e.read(task.ID())
	c.Assert(got.ReviewAt.IsZero(), qt.IsTrue)
	c.Assert(got.Reminders, qt.HasLen, 0)
	_, err = e.resolveReview(task.ID(), 4, domain.ReviewCanceled)
	c.Assert(err, qt.ErrorMatches, ".*the review is already closed.*")

	again := e.mustSetReview(application.SetReview{Task: task.ID(), Expected: 4, At: e.now().Add(time.Hour), Alert: true})
	c.Assert(again.Reminder == first.Reminder, qt.IsTrue)
	c.Assert(again.State, qt.Equals, domain.ReviewWaiting)
	c.Assert(again.ResolvedBy.IsZero(), qt.IsTrue)
	c.Assert(e.read(task.ID()).Reminders, qt.HasLen, 1)
	quiet := e.mustSetReview(application.SetReview{Task: task.ID(), Expected: 5, At: e.now().Add(time.Hour)})
	c.Assert(quiet.Reminder == first.Reminder, qt.IsTrue)
	c.Assert(e.lastAudit().Affected, qt.HasLen, 2, qt.Commentf("the reminder is removed"))
	c.Assert(e.review(task.ID()).Alert, qt.IsFalse)
	c.Assert(e.read(task.ID()).Reminders, qt.HasLen, 0)
}

// TestAlertOfAReviewActsOnItsTask: the alert of a review that still waits
// is a live one.
func TestAlertOfAReviewActsOnItsTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	task := e.create("Check the delivery").Task()
	e.mustSetReview(application.SetReview{Task: task.ID(), At: e.now().Add(time.Hour), Alert: true})
	occurrence := e.read(task.ID()).Reminders[0].Record().Current
	e.clock.advance(time.Hour)
	done, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(),
		Alert: application.Alert{Occurrence: occurrence.ID, Generation: occurrence.Generation},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(done.Outcome, qt.Equals, application.OutcomeApplied)
	view := e.review(task.ID())
	c.Assert(view.State, qt.Equals, domain.ReviewCanceled, qt.Commentf("a completed task has no open review"))
	c.Assert(view.Review.Revision, qt.Equals, domain.Revision(2))
	kinds := map[string]bool{}
	for _, entry := range e.lastAudit().Affected {
		kinds[entry.Kind] = true
	}
	c.Assert(kinds[application.KindReview], qt.IsTrue)
}

// TestAlertOfAMovedReview: the alert of an earlier time of the review,
// which was seen then, does nothing to the task.
func TestAlertOfAMovedReview(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	task := e.create("Check the delivery").Task()
	e.mustSetReview(application.SetReview{Task: task.ID(), At: e.now().Add(time.Hour), Alert: true})
	e.clock.advance(time.Hour)
	seen := alertOf(e.read(task.ID()).Reminders[0])
	_, err := e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: seen,
	})
	c.Assert(err, qt.IsNil)
	complete := func(alert application.Alert) application.Outcome {
		c.Helper()
		res, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
			Workspace: e.ws, Key: e.key(), ID: task.ID(), Alert: alert,
		})
		c.Assert(err, qt.IsNil)
		return res.Outcome
	}
	e.mustSetReview(application.SetReview{Task: task.ID(), Expected: 1, At: e.now().Add(time.Hour), Alert: true})
	c.Assert(complete(seen), qt.Equals, application.OutcomeStaleAction)
	e.clock.advance(time.Hour)
	c.Assert(complete(alertOf(e.read(task.ID()).Reminders[0])), qt.Equals, application.OutcomeApplied)
}

func TestSetReviewRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	conn := e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI)
	missing, err := domain.SourceConnectionIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	task := e.create("Check the delivery").Task().ID()
	ahead := e.now().Add(time.Hour)
	reply := func(id domain.SourceConnectionID, resource string) application.SetReview {
		return application.SetReview{Task: task, At: ahead, Predicate: domain.ReviewPredicate{
			Kind: domain.ReviewReply, Connection: id, Resource: resource, Thread: "thread",
		}}
	}
	selected := reply(conn.ID(), sourceResource)
	selected.Task = e.create("c").Task().ID()
	for name, tc := range map[string]struct {
		cmd  application.SetReview
		want error
	}{
		"no time":               {application.SetReview{Task: task}, domain.ErrValidation},
		"the present":           {application.SetReview{Task: task, At: e.now()}, domain.ErrValidation},
		"too early a year":      {application.SetReview{Task: task, At: time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)}, domain.ErrValidation},
		"too late a year":       {application.SetReview{Task: task, At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, domain.ErrValidation},
		"a negative revision":   {application.SetReview{Task: task, At: ahead, Expected: -1}, domain.ErrValidation},
		"no name of a zone":     {application.SetReview{Task: task, At: ahead, Zone: "../etc"}, domain.ErrValidation},
		"an unknown zone":       {application.SetReview{Task: task, At: ahead, Zone: "Europe/Atlantis"}, domain.ErrValidation},
		"no task":               {application.SetReview{At: ahead}, domain.ErrValidation},
		"an unknown task":       {application.SetReview{Task: e.taskID(), At: ahead}, application.ErrNotFound},
		"a review not there":    {application.SetReview{Task: task, At: ahead, Expected: 1}, application.ErrNotFound},
		"a predicate of none":   {reply(domain.SourceConnectionID{}, sourceResource), domain.ErrValidation},
		"an unknown source":     {reply(missing, sourceResource), application.ErrNotFound},
		"an unselected place":   {reply(conn.ID(), "acme/api"), domain.ErrValidation},
		"the last year":         {application.SetReview{Task: e.create("b").Task().ID(), At: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)}, nil},
		"a place of the source": {selected, nil},
	} {
		_, err = e.setReview(tc.cmd)
		if tc.want == nil {
			c.Check(err, qt.IsNil, qt.Commentf("%s", name))
			continue
		}
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%s", name))
	}
	for year, want := range map[int]string{1899: ".*select a review instant.*", 1900: ".*select a future review.*"} {
		_, err = e.setReview(application.SetReview{Task: task, At: time.Date(year, 7, 1, 0, 0, 0, 0, time.UTC)})
		c.Check(err, qt.ErrorMatches, want, qt.Commentf("%d", year))
	}
	e.mustSetReview(application.SetReview{Task: task, At: ahead})
	_, err = e.setReview(application.SetReview{Task: task, At: ahead})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	_, err = e.setReview(application.SetReview{Task: task, At: ahead, Expected: 2})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	for _, tc := range []struct {
		task     domain.TaskID
		expected domain.Revision
		state    domain.ReviewState
		want     error
	}{
		{task, 0, domain.ReviewSatisfied, domain.ErrValidation},
		{task, 1, domain.ReviewWaiting, domain.ErrValidation},
		{task, 1, domain.ReviewDue, domain.ErrValidation},
		{domain.TaskID{}, 1, domain.ReviewCanceled, domain.ErrValidation},
		{e.taskID(), 1, domain.ReviewCanceled, application.ErrNotFound},
		{e.create("d").Task().ID(), 1, domain.ReviewCanceled, application.ErrNotFound},
		{task, 2, domain.ReviewCanceled, application.ErrRevisionConflict},
	} {
		_, err = e.resolveReview(tc.task, tc.expected, tc.state)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%+v", tc))
	}
	canceled, err := e.resolveReview(task, 1, domain.ReviewCanceled)
	c.Assert(err, qt.IsNil)
	c.Assert(canceled.State, qt.Equals, domain.ReviewCanceled)

	gone := e.create("Gone").Task()
	e.deleteTask(gone)
	_, err = e.setReview(application.SetReview{Task: gone.ID(), At: ahead})
	c.Assert(err, qt.ErrorMatches, ".*active task.*")
}

// TestReviewCountsAsAReminder: a review with an alert is one of the
// reminders of its task, of which there is a cap.
func TestReviewCountsAsAReminder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check the delivery").Task().ID()
	ahead := e.now().Add(24 * time.Hour)
	for i := range domain.MaxReminders - 1 {
		e.remind(task, ahead.Add(time.Duration(i)*time.Minute))
	}
	e.mustSetReview(application.SetReview{Task: task, At: ahead, Alert: true})
	e.mustSetReview(application.SetReview{Task: task, At: ahead.Add(time.Hour), Expected: 1, Alert: true})
	quiet := e.mustSetReview(application.SetReview{Task: task, At: ahead, Expected: 2})
	e.remind(task, ahead.Add(48*time.Hour))
	_, err := e.setReview(application.SetReview{Task: task, At: ahead, Expected: quiet.Revision, Alert: true})
	c.Assert(err, qt.ErrorMatches, ".*this one has them all.*")
}

func TestListReviewsPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	ahead := e.now().Add(24 * time.Hour)
	for i := range application.MaxReviewPage + 1 {
		e.mustSetReview(application.SetReview{Task: e.create(fmt.Sprint("Task ", i)).Task().ID(), At: ahead})
	}
	first := e.reviews(application.ListReviews{})
	c.Assert(first.Reviews, qt.HasLen, application.MaxReviewPage)
	c.Assert(first.More, qt.IsTrue)
	last := first.Reviews[len(first.Reviews)-1].Review
	rest := e.reviews(application.ListReviews{After: last.ID, Limit: 1})
	c.Assert(rest.Reviews, qt.HasLen, 1)
	c.Assert(rest.More, qt.IsFalse)
	c.Assert(e.reviews(application.ListReviews{Task: last.Task}).Reviews, qt.HasLen, 1)
	c.Assert(e.reviews(application.ListReviews{Task: last.Task, After: last.ID}).Reviews, qt.HasLen, 0)
	c.Assert(e.reviews(application.ListReviews{Task: e.taskID()}).Reviews, qt.HasLen, 0)
	for _, q := range []application.ListReviews{
		{}, {Workspace: e.ws, Limit: -1}, {Workspace: e.ws, Limit: application.MaxReviewPage + 1},
	} {
		_, err := e.svc.ListReviews(t.Context(), e.actor, q)
		c.Check(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%+v", q))
	}
	_, err := e.svc.ListReviews(t.Context(), application.Actor{Principal: e.principal()}, application.ListReviews{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestReplayedReviewResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	conn := e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI)
	set := application.SetReview{
		Workspace: e.ws, Key: e.key(), Task: e.create("Check the delivery").Task().ID(), At: e.now().Add(time.Hour), Alert: true,
		Predicate: domain.ReviewPredicate{Kind: domain.ReviewReply, Connection: conn.ID(), Resource: sourceResource, Thread: "thread"},
	}
	first, err := e.svc.SetReview(t.Context(), e.actor, set)
	c.Assert(err, qt.IsNil)
	resolve := application.ResolveReview{Workspace: e.ws, Key: e.key(), Task: set.Task, Expected: 1, State: domain.ReviewCanceled}
	resolved, err := e.svc.ResolveReview(t.Context(), e.actor, resolve)
	c.Assert(err, qt.IsNil)
	replaySet := func() (application.MutationResult, error) { return e.svc.SetReview(t.Context(), e.actor, set) }
	replayResolve := func() (application.MutationResult, error) { return e.svc.ResolveReview(t.Context(), e.actor, resolve) }
	got, err := replaySet()
	c.Assert(err, qt.IsNil)
	c.Assert(got.Entity, qt.CmpEquals(cmpDomain, cmpReview), first.Entity)
	got, err = replayResolve()
	c.Assert(err, qt.IsNil)
	c.Assert(got.Entity, qt.CmpEquals(cmpDomain, cmpReview), resolved.Entity)
	for name, edit := range map[string]func(map[string]any){
		"an unknown member": func(m map[string]any) { m["mood"] = 1 },
		"no ID":             func(m map[string]any) { m["id"] = "none" },
		"no reminder":       func(m map[string]any) { m["reminder_id"] = "none" },
		"no revision":       func(m map[string]any) { m["revision"] = 0 },
	} {
		saved := e.store.snapshot()
		e.corruptReceipt(application.CommandSetReview, edit)
		_, err := replaySet()
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
		e.store.mu.Lock()
		e.store.state = saved
		e.store.mu.Unlock()
	}
}

// reviewSourceEnv is a collection whose clock stands at the minute after
// which its reviews start.
type reviewSourceEnv struct {
	*env
	k *collection
}

func newReviewSourceEnv(c *qt.C) reviewSourceEnv {
	c.Helper()
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	e.clock.hold(true)
	e.clock.set(minute(1))
	return reviewSourceEnv{env: e, k: k}
}

// wait starts a review of a new task that waits for the source, two hours
// ahead, and lets ten minutes pass.
func (e reviewSourceEnv) wait(p domain.ReviewPredicate) domain.ReviewCondition {
	e.c.Helper()
	p.Connection, p.Resource = e.k.conn.ID(), sourceResource
	r := e.mustSetReview(application.SetReview{
		Task: e.create("Read the answer").Task().ID(), At: minute(121), Predicate: p, Alert: true,
	})
	e.clock.advance(10 * time.Minute)
	return r
}

func (e reviewSourceEnv) message(id, thread, sender string, at int) {
	e.c.Helper()
	e.k.add(contract.Item{
		ExternalID: id, Version: "v" + id, Kind: "message", Thread: thread, Title: "Reply", URL: issueURL(id),
		Author: contract.Party{Handle: sender}, CreatedAt: minute(at), UpdatedAt: minute(at),
	})
}

func TestReviewIsSatisfiedByAReply(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	r := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread", ExpectedActor: "vendor"})
	anyone := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "elsewhere"})
	waits := func(id string) {
		c.Helper()
		c.Assert(e.review(r.Task).Review, qt.CmpEquals(cmpDomain, cmpReview), r, qt.Commentf("%s", id))
	}
	for _, m := range []struct {
		id, thread, sender string
		at                 int
	}{
		{"old", "thread", "vendor", 1},
		{"future", "thread", "vendor", 22},
		{"other", "thread", "observer", 3},
		{"thread", "thread", "vendor", 4},
		{"loose", "", "vendor", 5},
	} {
		e.message(m.id, m.thread, m.sender, m.at)
		waits(m.id)
	}
	comment := issue("8", 6)
	comment.Thread, comment.Author = "thread", contract.Party{Handle: "vendor"}
	e.k.add(comment)
	waits("an issue is no reply")
	c.Assert(e.review(anyone.Task).State, qt.Equals, domain.ReviewWaiting)

	audits := len(e.store.snapshot().audits)
	e.message("reply", "thread", "vendor", 21)
	view := e.review(r.Task)
	c.Assert(view.State, qt.Equals, domain.ReviewSatisfied)
	c.Assert(view.Alert, qt.IsFalse)
	c.Assert(view.Review.Revision, qt.Equals, domain.Revision(2))
	c.Assert(view.Review.Evidence == e.k.ref("reply"), qt.IsTrue)
	c.Assert(view.Review.ResolvedBy.IsZero(), qt.IsTrue)
	c.Assert(e.read(r.Task).Reminders, qt.HasLen, 0)
	last := e.lastAudit()
	c.Assert(len(e.store.snapshot().audits), qt.Equals, audits+1)
	kinds := map[string]bool{}
	for _, entry := range last.Affected {
		kinds[entry.Kind] = true
	}
	c.Assert(kinds[application.KindReview], qt.IsTrue)
	c.Assert(kinds[application.KindReminder], qt.IsTrue)
	e.message("reply", "thread", "vendor", 21)
	c.Assert(e.review(r.Task).Review.Revision, qt.Equals, domain.Revision(2))
	e.message("any", "elsewhere", "someone", 12)
	c.Assert(e.review(anyone.Task).State, qt.Equals, domain.ReviewSatisfied, qt.Commentf("a review without a sender takes any"))
}

func TestReviewIsSatisfiedByADoneSource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	put := func(at int, status contract.Status, deleted bool) {
		c.Helper()
		item := issue("7", at)
		item.Status, item.Deleted = status, deleted
		e.k.add(item)
	}
	r := e.wait(domain.ReviewPredicate{Kind: domain.ReviewSourceDone, ExternalID: "7"})
	waits := func(what string) {
		c.Helper()
		c.Assert(e.review(r.Task).State, qt.Equals, domain.ReviewWaiting, qt.Commentf("%s", what))
	}
	put(2, contract.StatusDone, false)
	waits("it was done when first seen")
	put(3, contract.StatusDone, false)
	waits("it is still done")
	put(4, contract.StatusOpen, false)
	waits("it was opened again")
	put(5, contract.StatusOpen, true)
	waits("it is gone")
	put(6, contract.StatusDone, false)
	waits("it was gone before")
	put(7, contract.StatusOpen, false)
	put(8, contract.StatusDone, false)
	c.Assert(e.review(r.Task).State, qt.Equals, domain.ReviewSatisfied)
}

// TestManyReviewsWaitForOneReply: one reply satisfies all the reviews
// that wait for it, also more than a page of them.
func TestManyReviewsWaitForOneReply(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	for range application.MaxReviewPage + 1 {
		e.mustSetReview(application.SetReview{
			Task: e.create("Read the answer").Task().ID(), At: minute(121),
			Predicate: domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread", Connection: e.k.conn.ID(), Resource: sourceResource},
		})
	}
	e.clock.advance(10 * time.Minute)
	e.message("reply", "thread", "vendor", 5)
	reviews := e.store.snapshot().collection.reviews
	c.Assert(reviews, qt.HasLen, application.MaxReviewPage+1)
	for id := range reviews {
		c.Check(reviews[id].State, qt.Equals, domain.ReviewSatisfied)
	}
}

func (e reviewSourceEnv) schedule(expected domain.Revision, every time.Duration, enabled bool) {
	e.c.Helper()
	_, err := e.svc.SetSourceSchedule(e.c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.k.conn.ID(), Resource: sourceResource, ExpectedRevision: expected, Enabled: enabled,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: every}, Capability: domain.CapabilityDelta,
	})
	e.c.Assert(err, qt.IsNil)
}

func (e reviewSourceEnv) claim() (application.SourceRun, bool) {
	e.c.Helper()
	out, ok, err := e.svc.ClaimSourceRun(e.c.Context(), e.actor.Principal, application.ClaimSourceRun{Workspace: e.ws})
	e.c.Assert(err, qt.IsNil)
	return out.Run, ok
}

func (e reviewSourceEnv) finish(r application.SourceRun, o application.RunOutcome) {
	e.c.Helper()
	_, err := e.svc.FinishSourceRun(e.c.Context(), e.actor.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: r.ID, Generation: r.Generation, Outcome: o,
	})
	e.c.Assert(err, qt.IsNil)
}

// TestDueReviewChecksItsSourceOnce: a source is asked once shortly before
// a review is due, when no scan of it is.
func TestDueReviewChecksItsSourceOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	r := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread"})
	status := func() application.ReviewSourceStatus {
		c.Helper()
		return e.review(r.Task).SourceCheck.Status
	}
	c.Assert(status(), qt.Equals, application.ReviewSourceUnavailable, qt.Commentf("the source has no schedule"))
	e.schedule(0, 6*time.Hour, false)
	c.Assert(status(), qt.Equals, application.ReviewSourceUnavailable, qt.Commentf("its schedule is paused"))
	e.schedule(1, 6*time.Hour, true)
	first, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(first, application.RunOutcome{Pages: 1})
	c.Assert(status(), qt.Equals, application.ReviewSourceDeferred)
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse)

	e.clock.set(minute(111).Add(-time.Second))
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the check leads by ten minutes"))
	e.clock.set(minute(111))
	check, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	c.Assert(check.Trigger, qt.Equals, application.RunRequested)
	c.Assert(status(), qt.Equals, application.ReviewSourceChecking)
	e.finish(check, application.RunOutcome{Pages: 1})
	c.Assert(status(), qt.Equals, application.ReviewSourceChecked)
	got := e.review(r.Task).SourceCheck
	c.Assert(got.StartedAt, qt.Equals, minute(111))
	c.Assert(got.EndedAt, qt.Equals, minute(111))
	e.clock.set(minute(121))
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("one check for one review"))
	_, err := e.resolveReview(r.Task, 1, domain.ReviewSatisfied)
	c.Assert(err, qt.IsNil)
	c.Assert(status(), qt.Equals, application.ReviewSourceStatus(""), qt.Commentf("a closed review needs no source"))
}

// TestReviewsOfOneSourceShareACheck: one scan is the check of all the
// reviews that are due by then, and each is recorded as checked.
func TestReviewsOfOneSourceShareACheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	one := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread"})
	two := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "another"})
	e.schedule(0, 6*time.Hour, true)
	first, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(first, application.RunOutcome{Pages: 1})
	e.clock.set(minute(111))
	_, ok = e.claim()
	c.Assert(ok, qt.IsTrue)
	checks := e.store.snapshot().collection.checks
	c.Assert(checks[one.ID], qt.Equals, one.Revision)
	c.Assert(checks[two.ID], qt.Equals, two.Revision)

	// A connection that no longer reads the place cannot check it.
	e.store.mu.Lock()
	for id := range e.store.state.collection.reviews {
		r := e.store.state.collection.reviews[id]
		r.Predicate.Resource = "acme/api"
		e.store.state.collection.reviews[id] = r
	}
	for key, s := range e.store.state.collection.schedules {
		key.resource, s.Resource = "acme/api", "acme/api"
		e.store.state.collection.schedules[key] = s
	}
	e.store.mu.Unlock()
	c.Assert(e.review(one.Task).SourceCheck.Status, qt.Equals, application.ReviewSourceUnavailable)
}

// TestReviewSourceStatus: what a review says of its source after the runs
// that its source had since the check was due.
func TestReviewSourceStatus(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		outcome application.RunOutcome
		want    application.ReviewSourceStatus
	}{
		"complete":      {application.RunOutcome{Pages: 1}, application.ReviewSourceChecked},
		"with a hole":   {application.RunOutcome{Pages: 1, Holes: 1}, application.ReviewSourcePartial},
		"not at an end": {application.RunOutcome{Pages: 1, InFlight: true}, application.ReviewSourcePartial},
		"blocked":       {application.RunOutcome{Failure: "access_denied", Blocked: true}, application.ReviewSourceUnavailable},
		"failed":        {application.RunOutcome{Failure: "unavailable"}, application.ReviewSourceDeferred},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newReviewSourceEnv(c)
			r := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread"})
			e.clock.set(minute(115))
			e.schedule(0, 6*time.Hour, true)
			run, ok := e.claim()
			c.Assert(ok, qt.IsTrue)
			e.finish(run, tc.outcome)
			c.Assert(e.review(r.Task).SourceCheck.Status, qt.Equals, tc.want)
		})
	}
}

// TestReviewCheckLeavesAScheduledScan: a scan of the source that is due by
// the time of the review is its check.
func TestReviewCheckLeavesAScheduledScan(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newReviewSourceEnv(c)
	r := e.wait(domain.ReviewPredicate{Kind: domain.ReviewReply, Thread: "thread"})
	e.clock.set(minute(61))
	e.schedule(0, time.Hour, true)
	first, ok := e.claim()
	c.Assert(ok, qt.IsTrue)
	e.finish(first, application.RunOutcome{Pages: 1})
	e.clock.set(minute(112))
	_, ok = e.claim()
	c.Assert(ok, qt.IsFalse, qt.Commentf("the next scan starts when the review is due"))
	c.Assert(e.review(r.Task).SourceCheck.Status, qt.Equals, application.ReviewSourceDeferred)
	_, err := e.svc.RefreshSource(t.Context(), e.actor, application.RefreshSource{
		Workspace: e.ws, Key: e.key(), Connection: e.k.conn.ID(), Resource: sourceResource,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.review(r.Task).SourceCheck.Status, qt.Equals, application.ReviewSourceQueued)
}
