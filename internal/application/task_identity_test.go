package application_test

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) identityPreview(root, member domain.TaskID, merge bool) application.ChangeTaskIdentity {
	e.c.Helper()
	a, b := e.detail(root), e.detail(member)
	return application.ChangeTaskIdentity{
		Workspace: e.ws, Key: e.key(), Canonical: root, Member: member, CanonicalRevision: a.Task.Task.Revision(),
		MemberRevision: b.Task.Task.Revision(), MemberPlan: b.IdentityPlan, KeepCanonical: merge,
	}
}

func TestMergeAndSplitRetainValuesAndRejectStaleCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	root := e.create("Original").Task()
	member := e.mustUpdate(e.create("A similar commitment").Task(), due("2026-12-10"))
	id, _, err := e.addLink(member.ID(), "https://example.test/issue/12", nil)
	c.Assert(err, qt.IsNil)
	member = e.current(member.ID())
	original := e.detail(member.ID())
	cmd := e.identityPreview(root.ID(), member.ID(), true)
	result, err := e.svc.MergeTasks(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	a, b := e.detail(root.ID()), e.detail(member.ID())
	c.Assert(result.Task(), qt.Equals, a.Task.Task)
	c.Assert(a.Identity.Aliases, qt.CmpEquals(cmpDomain), []domain.TaskID{member.ID()})
	c.Assert(a.Task.Task.Record().Title, qt.Equals, root.Record().Title)
	c.Assert(a.Task.Task.Revision(), qt.Equals, root.Revision()+1)
	c.Assert(b.Identity.MergedInto, qt.Equals, root.ID())
	c.Assert(b.Task.Task.Archived(), qt.IsTrue)
	c.Assert(b.Task.Task.Revision(), qt.Equals, member.Revision()+1)
	c.Assert(b.Links, qt.HasLen, 1)
	c.Assert(b.Links[0].ID(), qt.Equals, id)
	_, err = e.transition(member.ID(), b.Task.Task.Revision(), domain.Transition{Action: domain.ActionUnarchive})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.transition(root.ID(), a.Task.Task.Revision(), domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.update(e.key(), member.ID(), b.Task.Task.Revision(), domain.TaskPatch{Title: domain.Set("overwrite")})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	undo := e.identityPreview(root.ID(), member.ID(), false)
	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: root.ID(), ExpectedRevision: a.Task.Task.Revision(),
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, undo)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	undo = e.identityPreview(root.ID(), member.ID(), false)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, undo)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.MergeTasks(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.CommitSeq, qt.Equals, result.CommitSeq)
	cmd.MemberRevision++
	_, err = e.svc.MergeTasks(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	restored := e.detail(member.ID())
	c.Assert(restored.Identity.MergedInto.IsZero(), qt.IsTrue)
	c.Assert(restored.Task.Task.Archived(), qt.IsFalse)
	c.Assert(restored.Task.Task.Record().Title, qt.Equals, member.Record().Title)
	c.Assert(restored.Task.Task.Deadline(), qt.Equals, original.Task.Task.Deadline())
	c.Assert(restored.Links[0], qt.Equals, original.Links[0])
	c.Assert(e.current(root.ID()).Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(e.detail(root.ID()).Identity.Aliases, qt.HasLen, 0)
}

func TestMergePinsSnoozeAndReviewIndependently(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	a, b := e.create("First").Task().ID(), e.create("Second").Task().ID()
	at := e.now().Add(time.Hour)
	before := e.identityPreview(a, b, true)
	e.mustSnooze(b, at)
	changed := e.identityPreview(a, b, true)
	c.Assert(changed.MemberPlan, qt.Not(qt.Equals), "")
	e.mustSnooze(b, at.Add(time.Hour))
	later := e.identityPreview(a, b, true)
	e.mustSetReview(application.SetReview{Task: b, At: at})
	prior := e.identityPreview(a, b, true)
	e.mustSetReview(application.SetReview{Task: b, At: at.Add(time.Hour), Expected: 1})
	current := e.identityPreview(a, b, true)
	c.Assert(e.detail(b).Task.Reminders, qt.HasLen, 1)
	c.Assert(e.detail(b).Task.ReviewAt, qt.Equals, at.Add(time.Hour))
	for _, cmd := range []application.ChangeTaskIdentity{before, changed, later, prior} {
		c.Assert(cmd.MemberRevision, qt.Equals, current.MemberRevision)
		c.Assert(cmd.MemberPlan, qt.Not(qt.Equals), current.MemberPlan)
		_, err := e.svc.MergeTasks(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	}
	reminders := e.reminders(b)
	c.Assert(reminders, qt.HasLen, 1)
	saved := reminders[0].Record()
	_, err := e.svc.MergeTasks(t.Context(), e.actor, current)
	c.Assert(err, qt.IsNil)
	c.Assert(e.reminders(b)[0].Record().Current.State, qt.Equals, domain.OccurrenceCanceled)
	c.Assert(e.reminders(a), qt.HasLen, 0)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(a, b, false))
	c.Assert(err, qt.IsNil)
	restored := e.reminders(b)[0].Record()
	c.Assert(restored.ID, qt.Equals, saved.ID)
	c.Assert(restored.Recipient, qt.Equals, saved.Recipient)
	c.Assert(restored.At, qt.Equals, saved.At)
	c.Assert(restored.Current.Generation > saved.Current.Generation, qt.IsTrue)
	c.Assert(e.reminders(a), qt.HasLen, 0)
}

func TestTaskIdentityRequiresAnExplicitValidPair(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	a, b := e.create("One").Task().ID(), e.create("Another").Task().ID()
	good := e.identityPreview(a, b, true)
	for _, alter := range []func(*application.ChangeTaskIdentity){
		func(p *application.ChangeTaskIdentity) { p.CanonicalRevision = 0 },
		func(p *application.ChangeTaskIdentity) { p.MemberRevision = 0 },
		func(p *application.ChangeTaskIdentity) { p.Member = p.Canonical },
		func(p *application.ChangeTaskIdentity) { p.Member = domain.TaskID{} },
		func(p *application.ChangeTaskIdentity) { p.KeepCanonical = false },
	} {
		bad := good
		alter(&bad)
		_, err := e.svc.MergeTasks(t.Context(), e.actor, bad)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	_, err := e.svc.SplitTasks(t.Context(), e.actor, good)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(a, b, false))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	e.mustUpdate(e.current(b), domain.TaskPatch{Title: domain.Set("Another request")})
	_, err = e.svc.MergeTasks(t.Context(), e.actor, good)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	e.assign(e.current(b), domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.createOrg("Other").ID()})
	_, err = e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(a, b, true))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.transition(a, e.current(a).Revision(), domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(a, e.create("Unrelated").Task().ID(), true))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestIdentityIsBoundedToOneLevel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	a, b := e.create("Root").Task().ID(), e.create("Other root").Task().ID()
	for i := range application.MaxTaskAliases {
		m := e.create(fmt.Sprintf("Same request %d", i)).Task().ID()
		_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(a, m, true))
		c.Assert(err, qt.IsNil)
		_, err = e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(b, m, true))
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(b, m, false))
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(a, b, true))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(b, a, true))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.detail(a).Identity.Aliases, qt.HasLen, application.MaxTaskAliases)
}

func TestMergedOriginsDoNotExpandEligibility(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: org.ID()}).Group
	root := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Commitment")
	other := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Forwarded copy")
	e.addPersonalEvidence(other)
	eligible := func(task domain.Task) bool { return e.detail(task.ID()).Origins.OrganizationKeyEligible(org.ID()) }
	c.Assert(eligible(root), qt.IsTrue)
	c.Assert(eligible(other), qt.IsFalse)
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), other.ID(), true))
	c.Assert(err, qt.IsNil)
	c.Assert(eligible(root), qt.IsFalse)
	c.Assert(e.detail(root.ID()).Origins.Origins.Mixed(), qt.IsTrue)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(root.ID(), other.ID(), false))
	c.Assert(err, qt.IsNil)
	c.Assert(eligible(root), qt.IsTrue)
	c.Assert(eligible(other), qt.IsFalse)
}

func TestSourceOnlyMemberContributesItsActualOrigins(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("One source")
	root, member := e.summarizedTask(org), e.summarizedTask(org)
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	got := e.detail(root.ID()).Origins.Origins.Origins()
	c.Assert(got, qt.HasLen, 1)
	c.Assert(got[0], qt.Equals, domain.OrganizationOrigin(org.ID()))
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), false))
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(member.ID(), "https://example.test/decision", nil)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	c.Assert(e.detail(root.ID()).Origins.Origins.Mixed(), qt.IsTrue)
}

func TestMergedMemberRejectsOrdinaryWritesAndRecordsStaleNotifications(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	a, b := e.create("First").Task().ID(), e.create("Second").Task().ID()
	alert := alertOf(e.mustSnooze(b, e.now().Add(time.Hour))[0])
	review := e.mustSetReview(application.SetReview{Task: b, At: e.now().Add(2 * time.Hour)})
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(a, b, true))
	c.Assert(err, qt.IsNil)
	c.Assert(e.detail(b).Task.ReviewAt, qt.Equals, review.ReviewAt)
	c.Assert(e.reviews(application.ListReviews{}).Reviews, qt.HasLen, 0)
	c.Assert(e.review(b).Review.ID, qt.Equals, review.ID)
	complete := application.CompleteTask{Workspace: e.ws, ID: b, Key: e.key(), Alert: alert}
	before := e.current(b)
	got, err := e.svc.CompleteTask(t.Context(), e.actor, complete)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Outcome, qt.Equals, application.OutcomeStaleAction)
	c.Assert(got.Stale, qt.Equals, "canceled")
	c.Assert(e.lastAudit().Reason, qt.Equals, application.ReasonStaleAction)
	snooze, err := e.svc.SnoozeTask(t.Context(), e.actor, application.SnoozeTask{
		Workspace: e.ws, ID: b, Key: e.key(), Until: e.now().Add(2 * time.Hour), Alert: alert,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(snooze.Outcome, qt.Equals, application.OutcomeStaleAction)
	ack, err := e.svc.AcknowledgeReminder(t.Context(), e.actor, application.AcknowledgeReminder{
		Workspace: e.ws, ID: b, Key: e.key(), Alert: alert,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(ack.Outcome, qt.Equals, application.OutcomeStaleAction)
	forged := complete
	forged.Key = e.key()
	forged.Alert.Generation++
	_, err = e.svc.CompleteTask(t.Context(), e.actor, forged)
	assertFieldError(c, err, "generation", domain.ReasonInvalidValue)
	_, err = e.snooze(b, e.now().Add(2*time.Hour))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.current(b), qt.Equals, before)
	_, err = e.svc.SplitTasks(t.Context(), e.actor, e.identityPreview(a, b, false))
	c.Assert(err, qt.IsNil)
	replay, err := e.svc.CompleteTask(t.Context(), e.actor, complete)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Outcome, qt.Equals, application.OutcomeStaleAction)
	complete.Key = e.key()
	old, err := e.svc.CompleteTask(t.Context(), e.actor, complete)
	c.Assert(err, qt.IsNil)
	c.Assert(old.Outcome, qt.Equals, application.OutcomeStaleAction)
	c.Assert(e.current(b).Alertable(), qt.IsTrue)
}

func TestMemberWithOnlyAContactContributesPersonalContent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("Supplier")
	root, member := e.summarizedTask(org), e.summarizedTask(org)
	e.relate(member.ID(), e.createContact("Fixture").ID(), domain.RoleRequester)
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	origins := e.detail(root.ID()).Origins
	c.Assert(origins.Origins.Mixed(), qt.IsTrue)
	c.Assert(origins.OrganizationKeyEligible(org.ID()), qt.IsFalse)
}
