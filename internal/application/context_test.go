package application_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) park(target domain.ContextTarget, rev domain.Revision, note string) (application.MutationResult, error) {
	return e.svc.ParkContext(e.c.Context(), e.actor, application.ParkContext{
		Workspace: e.ws, Key: e.key(), Target: target, ExpectedRevision: rev, Note: note,
	})
}

func (e *env) resume(target domain.ContextTarget) (application.MutationResult, error) {
	return e.svc.ResumeContext(e.c.Context(), e.actor, application.ResumeContext{Workspace: e.ws, Key: e.key(), Target: target})
}

// card reads the context card of target, or of the current context for
// the zero target.
func (e *env) card(target domain.ContextTarget) (application.ContextCard, bool) {
	e.c.Helper()
	card, found, err := e.svc.GetContext(e.c.Context(), e.actor, application.GetContext{Workspace: e.ws, Target: target})
	e.c.Assert(err, qt.IsNil)
	return card, found
}

// cardTitles returns the titles of the next tasks of a card.
func cardTitles(card application.ContextCard) []string {
	var out []string
	for i := range card.NextTasks {
		out = append(out, card.NextTasks[i].Task.Record().Title)
	}
	return out
}

// cardTask returns the task of an entity.
func cardTask(c *qt.C, e application.Entity) domain.Task {
	c.Helper()
	return taskOf(c, application.MutationResult{Entity: e}).Task
}

func TestParkContextOnATask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Reconcile the ledger").Task()
	target := domain.TaskContext(task.ID())

	key := e.key()
	cmd := application.ParkContext{Workspace: e.ws, Key: key, Target: target, ExpectedRevision: 1, Note: "Stopped at March; check VAT next"}
	res, err := e.svc.ParkContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, application.CommandParkContext)
	parked := res.Task()
	c.Assert(parked.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(parked.Resume().Text, qt.Equals, "Stopped at March; check VAT next")
	c.Assert(parked.Status(), qt.Equals, domain.StatusOpen)
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: application.KindTask, ID: task.ID().String(), Revision: 2}})
	c.Assert(e.store.snapshot().tasks[task.ID()], qt.Equals, parked)
	audit := e.lastAudit()
	c.Assert(audit.Affected[0].Fields, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	_, current := e.card(domain.ContextTarget{})
	c.Assert(current, qt.IsFalse, qt.Commentf("parking does not resume"))

	again, err := e.svc.ParkContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.CmpEquals(cmpDomain), parked)
	cmd.Note = "Another note"
	_, err = e.svc.ParkContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)

	same, err := e.park(target, 2, "Stopped at March; check VAT next")
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(same.Task(), qt.Equals, parked)
	c.Assert(e.lastAudit().Reason, qt.Equals, application.ReasonUnchanged)

	// A stale park meets the note that is there now.
	_, err = e.park(target, 1, "Older note")
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(cardTask(c, conflict.Current), qt.Equals, parked)
	c.Assert(conflict.ConflictingFields, qt.IsNil)

	cleared, err := e.park(target, 2, "")
	c.Assert(err, qt.IsNil)
	c.Assert(cleared.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(cleared.Task().Resume(), qt.Equals, domain.ResumeNote{})
	c.Assert(cleared.Task().Revision(), qt.Equals, domain.Revision(3))

	done, err := e.transition(task.ID(), 3, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	res, err = e.park(target, 4, "Done; nothing left")
	c.Assert(err, qt.IsNil, qt.Commentf("a completed task can be parked"))
	c.Assert(res.Task().Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(res.Task().Record().CompletedAt, qt.Equals, done.Task().Record().CompletedAt)

	deleted := e.deleteTask(res.Task())
	_, err = e.park(target, deleted.Revision(), "Too late")
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"task_id"}, qt.Commentf("the member that names the target"))
	_, err = e.park(domain.TaskContext(e.taskID()), 1, "No such task")
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestParkContextOnAGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	root := e.newGroup(application.CreateGroup{Name: "Clients", Organization: acme.ID()}).Group
	sub := e.sub(root, "Initech")

	res, err := e.park(domain.GroupContext(sub.ID()), sub.Revision(), "Send the draft to legal")
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	g := groupOf(c, res)
	c.Assert(g.Group.Resume().Text, qt.Equals, "Send the draft to legal")
	c.Assert(g.Group.Revision(), qt.Equals, sub.Revision()+1)
	c.Assert(g.Organization, qt.Equals, acme.ID(), qt.Commentf("a subgroup inherits the organization of its root"))
	c.Assert(e.stored(sub.ID()), qt.Equals, g.Group)
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})

	same, err := e.park(domain.GroupContext(sub.ID()), g.Group.Revision(), "Send the draft to legal")
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(groupOf(c, same).Group, qt.Equals, g.Group)

	_, err = e.park(domain.GroupContext(sub.ID()), sub.Revision(), "Stale")
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(conflict.Current, qt.CmpEquals(cmpDomain), application.Entity(g))

	gone := e.root("Gone")
	_, err = e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: gone.ID(), ExpectedRevision: gone.Revision(),
	})
	c.Assert(err, qt.IsNil)
	gone = e.stored(gone.ID())
	_, err = e.park(domain.GroupContext(gone.ID()), gone.Revision(), "Too late")
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"group_id"}, qt.Commentf("the member that names the target"))

	key := e.key()
	cmd := application.ParkContext{
		Workspace: e.ws, Key: key, Target: domain.GroupContext(root.ID()), ExpectedRevision: root.Revision(), Note: "x",
	}
	first, err := e.svc.ParkContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	replay, err := e.svc.ParkContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Entity, qt.CmpEquals(cmpDomain), first.Entity, qt.Commentf("a stored group result replays as a group"))
}

func TestContextCommandsRejectARequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := domain.TaskContext(e.create("Task").Task().ID())
	long := strings.Repeat("x", domain.MaxResumeNoteLength+1)

	_, err := e.svc.ParkContext(t.Context(), e.actor, application.ParkContext{Workspace: e.ws, Target: task, ExpectedRevision: 1})
	c.Assert(err, qt.ErrorMatches, "idempotency_key: .*")
	_, err = e.svc.ParkContext(t.Context(), e.actor, application.ParkContext{Workspace: e.ws, Key: e.key(), Note: long})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"task_id", "expected_revision", "resume_note"},
		qt.Commentf("every invalid member is reported"))

	_, err = e.svc.ResumeContext(t.Context(), e.actor, application.ResumeContext{Target: task})
	c.Assert(err, qt.ErrorMatches, "workspace_id: .*")
	_, err = e.svc.ResumeContext(t.Context(), e.actor, application.ResumeContext{Workspace: e.ws, Key: e.key()})
	c.Assert(err, qt.ErrorMatches, "task_id: the task ID or the group ID is missing")

	_, _, err = e.svc.GetContext(t.Context(), e.actor, application.GetContext{Target: task})
	c.Assert(err, qt.ErrorMatches, "workspace_id: the workspace ID is missing")
	stranger := application.Actor{Principal: e.principal()}
	_, _, err = e.svc.GetContext(t.Context(), stranger, application.GetContext{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestResumeContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Draft the memo").Task()
	group := e.root("Memos")
	who := e.actor.Principal.String()
	ctxRef := func(rev domain.Revision) application.Affected {
		return application.Affected{Kind: application.KindCurrentContext, ID: who, Revision: rev}
	}

	key := e.key()
	cmd := application.ResumeContext{Workspace: e.ws, Key: key, Target: domain.TaskContext(task.ID())}
	changes := len(e.store.snapshot().changes)
	res, err := e.svc.ResumeContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.Task(), qt.Equals, task, qt.Commentf("resuming changes nothing in the task"))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: application.KindTask, ID: task.ID().String(), Revision: 1}, ctxRef(1)})
	c.Assert(e.store.snapshot().tasks[task.ID()], qt.Equals, task)
	recorded := e.changesSince(changes)
	c.Assert(recorded, qt.HasLen, 1)
	c.Assert([]any{recorded[0].Kind, recorded[0].ID, recorded[0].Revision}, qt.DeepEquals,
		[]any{application.KindCurrentContext, who, domain.Revision(1)})
	c.Assert(e.lastAudit().Affected[1].Fields, qt.DeepEquals, []string{"target", "resumed_at"})
	resumedAt := e.store.snapshot().contexts[memberKey{e.ws, e.actor.Principal}].ResumedAt()

	card, found := e.card(domain.ContextTarget{})
	c.Assert(found, qt.IsTrue)
	c.Assert(cardTask(c, card.Entity), qt.Equals, task)
	c.Assert(card.Current, qt.IsTrue)
	c.Assert(card.ResumedAt, qt.Equals, resumedAt)

	replay, err := e.svc.ResumeContext(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Task(), qt.CmpEquals(cmpDomain), task)

	same, err := e.resume(domain.TaskContext(task.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(same.Affected, qt.DeepEquals,
		[]application.Affected{{Kind: application.KindTask, ID: task.ID().String(), Revision: 1}, ctxRef(1)})
	c.Assert(e.store.snapshot().contexts[memberKey{e.ws, e.actor.Principal}].ResumedAt(), qt.Equals, resumedAt)

	onGroup, err := e.resume(domain.GroupContext(group.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(onGroup.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(groupOf(c, onGroup).Group, qt.Equals, group)
	c.Assert(onGroup.Affected[1], qt.Equals, ctxRef(2))
	card, found = e.card(domain.ContextTarget{})
	c.Assert(found, qt.IsTrue)
	c.Assert(groupOf(c, application.MutationResult{Entity: card.Entity}).Group, qt.Equals, group)
	card, _ = e.card(domain.TaskContext(task.ID()))
	c.Assert(card.Current, qt.IsFalse)
	c.Assert(card.ResumedAt.IsZero(), qt.IsTrue)

	key = e.key()
	groupCmd := application.ResumeContext{Workspace: e.ws, Key: key, Target: domain.GroupContext(e.root("Other").ID())}
	first, err := e.svc.ResumeContext(t.Context(), e.actor, groupCmd)
	c.Assert(err, qt.IsNil)
	replay, err = e.svc.ResumeContext(t.Context(), e.actor, groupCmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Entity, qt.CmpEquals(cmpDomain), first.Entity)
}

func TestResumeContextRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	done := e.create("Done").Task()
	res, err := e.transition(done.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	archived, err := e.transition(done.ID(), 2, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	_, err = e.resume(domain.TaskContext(done.ID()))
	c.Assert(err, qt.IsNil, qt.Commentf("a completed, archived task can be resumed"))
	c.Assert(res.Task().Status(), qt.Equals, domain.StatusCompleted)

	gone := e.deleteTask(archived.Task())
	_, err = e.resume(domain.TaskContext(gone.ID()))
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"task_id"}, qt.Commentf("the member that names the target"))
	_, err = e.resume(domain.TaskContext(e.taskID()))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.resume(domain.GroupContext(e.groupID()))
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	g := e.root("Gone")
	_, err = e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: g.Revision(),
	})
	c.Assert(err, qt.IsNil)
	_, err = e.resume(domain.GroupContext(g.ID()))
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"group_id"}, qt.Commentf("the member that names the target"))
	card, found := e.card(domain.GroupContext(g.ID()))
	c.Assert(found, qt.IsTrue, qt.Commentf("a deleted group still has a card"))
	c.Assert(card.Current, qt.IsFalse)
}

// TestDeletingTheTargetClearsTheContext: completing, archiving and moving
// the current task keep it current; deleting it clears the context of
// every member that had it, in the transaction of the delete, and so does
// deleting the current group.
func TestDeletingTheTargetClearsTheContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Follow up").Task()
	other := e.principal()
	e.store.addMember(e.ws, other)
	_, err := e.resume(domain.TaskContext(task.ID()))
	c.Assert(err, qt.IsNil)
	theirs, _, err := domain.NewCurrentContext(e.ws, other).ResumeTask(task, e.clock.Now())
	c.Assert(err, qt.IsNil)
	e.store.putContext(theirs)

	done, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	archived, err := e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	group := e.root("Elsewhere")
	moved, err := e.move(e.actor, archived.Task(), group.ID(), domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.IsNil)
	for _, r := range []application.MutationResult{done, archived, moved} {
		c.Assert(r.Affected, qt.HasLen, 1, qt.Commentf("%s touches no context", r.CommandType))
	}
	card, found := e.card(domain.ContextTarget{})
	c.Assert(found, qt.IsTrue)
	c.Assert(card.Current, qt.IsTrue)
	c.Assert(cardTask(c, card.Entity).Status(), qt.Equals, domain.StatusCompleted)

	changes := len(e.store.snapshot().changes)
	deleted, err := e.transition(task.ID(), moved.Task().Revision(), domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	c.Assert(deleted.Affected, qt.HasLen, 3)
	c.Assert(deleted.Affected[0].Kind, qt.Equals, application.KindTask)
	contexts := e.store.snapshot().contexts
	for _, p := range []domain.PrincipalID{e.actor.Principal, other} {
		cleared := contexts[memberKey{e.ws, p}]
		c.Assert(cleared.Target().IsZero(), qt.IsTrue)
		c.Assert(cleared.Revision(), qt.Equals, domain.Revision(2))
	}
	c.Assert(e.changesSince(changes), qt.HasLen, 3, qt.Commentf("the task and both contexts"))
	_, found = e.card(domain.ContextTarget{})
	c.Assert(found, qt.IsFalse)

	_, err = e.resume(domain.GroupContext(group.ID()))
	c.Assert(err, qt.IsNil)
	res, err := e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: group.ID(), ExpectedRevision: e.stored(group.ID()).Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Affected[len(res.Affected)-1], qt.Equals,
		application.Affected{Kind: application.KindCurrentContext, ID: e.actor.Principal.String(), Revision: 4})
	_, found = e.card(domain.ContextTarget{})
	c.Assert(found, qt.IsFalse)
	c.Assert(e.store.snapshot().contexts[memberKey{e.ws, other}].Revision(), qt.Equals, domain.Revision(2),
		qt.Commentf("a context on something else stays"))
}

// TestPurgeClearsALeftContext: a context that points at a deleted task,
// as only a store edited outside the application holds, is cleared with
// the purge of the task.
func TestPurgeClearsALeftContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Old").Task()
	left, _, err := domain.NewCurrentContext(e.ws, e.actor.Principal).ResumeTask(task, e.clock.Now())
	c.Assert(err, qt.IsNil)
	e.deleteTask(task)
	e.store.putContext(left)
	e.clock.advance(day)

	c.Assert(e.purge().Tasks, qt.Equals, 1)
	cleared := e.store.snapshot().contexts[memberKey{e.ws, e.actor.Principal}]
	c.Assert(cleared.Target().IsZero(), qt.IsTrue)
	c.Assert(cleared.Revision(), qt.Equals, domain.Revision(2))
	audit := e.lastAudit()
	c.Assert(audit.CommandType, qt.Equals, application.CommandPurgeDeleted)
	c.Assert(audit.Affected[1].Kind, qt.Equals, application.KindCurrentContext)
}

// TestContextCardNextTasks: a task's card lists up to five other active
// tasks of its list and a group's card up to five of the group and its
// subgroups, in the order of Next, without finished, archived or deleted
// ones.
func TestContextCardNextTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	add := func(group domain.GroupID, title string, urgency domain.Urgency, pinned bool) domain.Task {
		c.Helper()
		res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
			Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: title, Urgency: urgency, Pinned: pinned, Group: group,
		})
		c.Assert(err, qt.IsNil)
		return res.Task()
	}
	self := add(domain.GroupID{}, "Self", domain.UrgencyUrgent, true)
	add(domain.GroupID{}, "Low", domain.UrgencyLow, false)
	add(domain.GroupID{}, "Normal", domain.UrgencyNormal, false)
	add(domain.GroupID{}, "Pinned low", domain.UrgencyLow, true)
	add(domain.GroupID{}, "Urgent", domain.UrgencyUrgent, false)
	add(domain.GroupID{}, "High", domain.UrgencyHigh, false)
	add(domain.GroupID{}, "Normal later", domain.UrgencyNormal, false)
	finished := add(domain.GroupID{}, "Finished", domain.UrgencyUrgent, true)
	_, err := e.transition(finished.ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	archived := add(domain.GroupID{}, "Archived", domain.UrgencyUrgent, true)
	_, err = e.transition(archived.ID(), 1, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	root := e.root("Home")
	sub := e.sub(root, "Garden")
	add(root.ID(), "In the group", domain.UrgencyNormal, false)

	card, found := e.card(domain.TaskContext(self.ID()))
	c.Assert(found, qt.IsTrue)
	c.Assert(cardTitles(card), qt.DeepEquals, []string{"Pinned low", "Urgent", "High", "Normal", "Normal later"})

	low := add(domain.GroupID{}, "Lowest", domain.UrgencyLow, false)
	card, _ = e.card(domain.TaskContext(low.ID()))
	c.Assert(cardTitles(card), qt.DeepEquals, []string{"Self", "Pinned low", "Urgent", "High", "Normal"},
		qt.Commentf("a task below the first five is not among them anyway"))

	add(sub.ID(), "Water the roses", domain.UrgencyHigh, false)
	add(sub.ID(), "Prune", domain.UrgencyLow, true)
	card, _ = e.card(domain.GroupContext(root.ID()))
	c.Assert(cardTitles(card), qt.DeepEquals, []string{"Prune", "Water the roses", "In the group"})
	card, _ = e.card(domain.GroupContext(sub.ID()))
	c.Assert(cardTitles(card), qt.DeepEquals, []string{"Prune", "Water the roses"})
	g := groupOf(c, application.MutationResult{Entity: card.Entity})
	c.Assert(g.Group, qt.Equals, sub)
	for range 5 {
		add(sub.ID(), "More", domain.UrgencyNormal, false)
	}
	card, _ = e.card(domain.GroupContext(root.ID()))
	c.Assert(card.NextTasks, qt.HasLen, application.MaxCardTasks)
}

// TestContextCardLinksAndPeople: a task's card lists its first three
// links by their sort order, marks a task reference whose target is
// deleted, and lists every person related to the task in their order. A
// group's card and a task without either list none.
func TestContextCardLinksAndPeople(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task, booked := e.create("Plan").Task(), e.create("Book the room").Task()
	_, _, err := e.addLink(task.ID(), "https://example.test/b", nil)
	c.Assert(err, qt.IsNil)
	zero := 0
	_, _, err = e.addLink(task.ID(), "https://example.test/a", &zero)
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(task.ID(), "https://example.test/c", nil)
	c.Assert(err, qt.IsNil)
	ref := e.linkID()
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: ref, Kind: domain.LinkTaskReference,
		Target: booked.ID().String(), Position: new(1),
	})
	c.Assert(err, qt.IsNil)
	e.deleteTask(booked)
	bob, ann := e.createContact("Bob"), e.createContact("Ann")
	e.relate(task.ID(), bob.ID(), domain.RoleRequester)
	e.relate(task.ID(), ann.ID(), domain.RoleAssignee)

	card, _ := e.card(domain.TaskContext(task.ID()))
	var links []string
	for i := range card.Links {
		links = append(links, card.Links[i].Record().Target)
	}
	c.Assert(links, qt.DeepEquals, []string{"https://example.test/a", booked.ID().String(), "https://example.test/b"})
	c.Assert(slices.Equal(card.DeletedTargets, []domain.TaskLinkID{ref}), qt.IsTrue, qt.Commentf("%v", card.DeletedTargets))
	var people []string
	for i := range card.Contacts {
		r := card.Contacts[i].Relation.Record()
		people = append(people, card.Contacts[i].DisplayName+" "+string(r.Role))
	}
	c.Assert(people, qt.DeepEquals, []string{"Bob requester", "Ann assignee"})

	card, _ = e.card(domain.TaskContext(e.create("Alone").Task().ID()))
	c.Assert([]int{len(card.Links), len(card.DeletedTargets), len(card.Contacts)}, qt.DeepEquals, []int{0, 0, 0})
	card, _ = e.card(domain.GroupContext(e.root("Home").ID()))
	c.Assert([]int{len(card.Links), len(card.DeletedTargets), len(card.Contacts)}, qt.DeepEquals, []int{0, 0, 0})
}

// TestRecentContexts: the recent contexts are the targets the principal
// resumed, the latest resume first, each once, at most five. A resume of
// the current context again does not count, a deleted target is left out
// and a completed one stays, and only the current context is marked so.
func TestRecentContexts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	tasks := map[string]domain.Task{}
	for _, title := range []string{"F", "A", "B", "C", "D", "E"} {
		tasks[title] = e.create(title).Task()
	}
	g := e.root("G")
	recent := func() []string {
		c.Helper()
		list, err := e.svc.RecentContexts(t.Context(), e.actor, e.ws)
		c.Assert(err, qt.IsNil)
		var out []string
		for i := range list {
			var name string
			if task, isTask := list[i].Entity.(application.TaskEntity); isTask {
				name = "task " + task.Task.Record().Title
			} else {
				name = "group " + groupOf(c, application.MutationResult{Entity: list[i].Entity}).Group.Record().Name
			}
			if list[i].Current {
				name += " current"
			}
			if i > 0 {
				c.Assert(list[i].ResumedAt.Before(list[i-1].ResumedAt), qt.IsTrue, qt.Commentf("%s", name))
			}
			out = append(out, name)
		}
		return out
	}
	c.Assert(recent(), qt.HasLen, 0)

	for _, target := range []domain.ContextTarget{
		domain.TaskContext(tasks["F"].ID()), domain.TaskContext(tasks["A"].ID()), domain.TaskContext(tasks["B"].ID()),
		domain.GroupContext(g.ID()), domain.TaskContext(tasks["A"].ID()), domain.TaskContext(tasks["C"].ID()),
		domain.TaskContext(tasks["D"].ID()), domain.TaskContext(tasks["E"].ID()),
	} {
		_, err := e.resume(target)
		c.Assert(err, qt.IsNil)
	}
	c.Assert(recent(), qt.DeepEquals, []string{"task E current", "task D", "task C", "task A", "group G"})

	res, err := e.resume(domain.TaskContext(tasks["D"].ID()))
	c.Assert(err, qt.IsNil)
	_, err = e.resume(domain.TaskContext(tasks["D"].ID()))
	c.Assert(err, qt.IsNil)
	e.deleteTask(res.Task())
	_, err = e.transition(tasks["C"].ID(), 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	c.Assert(recent(), qt.DeepEquals, []string{"task E", "task C", "task A", "group G", "task B"},
		qt.Commentf("the deleted D, the current context until its delete, is left out, and B comes back"))

	_, err = e.resume(domain.GroupContext(g.ID()))
	c.Assert(err, qt.IsNil)
	list, err := e.svc.RecentContexts(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	card, _ := e.card(domain.ContextTarget{})
	c.Assert([]any{list[0].Current, list[0].ResumedAt}, qt.DeepEquals, []any{true, card.ResumedAt})

	_, err = e.svc.RecentContexts(t.Context(), e.actor, domain.WorkspaceID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// TestContextCardActivity: a card lists the latest commands applied to its
// target, the latest first, up to ten; for a group, those on its subgroups
// and its tasks too. Unchanged commands, denials and the system's own
// commands are left out.
func TestContextCardActivity(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.actor.LocalClient = "taskline-cli"
	root := e.root("Work")
	sub := e.sub(root, "Reports")
	task := e.create("Elsewhere").Task()
	moved, err := e.move(e.actor, task, sub.ID(), domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.IsNil)
	parked, err := e.park(domain.GroupContext(root.ID()), root.Revision(), "Next: the Q3 report")
	c.Assert(err, qt.IsNil)
	_, err = e.park(domain.GroupContext(root.ID()), groupOf(c, parked).Group.Revision(), "Next: the Q3 report")
	c.Assert(err, qt.IsNil)
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	_, err = e.svc.ResumeContext(t.Context(), reader, application.ResumeContext{
		Workspace: e.ws, Key: e.key(), Target: domain.TaskContext(task.ID()),
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, tok = e.register("agent", domain.ScopeRead|domain.ScopeWrite)
	agent := e.login("agent", tok)
	_, err = e.svc.ResumeContext(t.Context(), agent, application.ResumeContext{
		Workspace: e.ws, Key: e.key(), Target: domain.TaskContext(task.ID()),
	})
	c.Assert(err, qt.IsNil)

	card, _ := e.card(domain.GroupContext(root.ID()))
	type entry struct {
		Command string
		Kind    application.ClientKind
		Name    string
		Target  application.Affected
	}
	var got []entry
	for _, a := range card.Recent {
		got = append(got, entry{a.CommandType, a.ClientKind, a.ClientName, a.Target})
	}
	taskRef := func(rev domain.Revision) application.Affected {
		return application.Affected{Kind: application.KindTask, ID: task.ID().String(), Revision: rev}
	}
	groupRef := func(g domain.Group, rev domain.Revision) application.Affected {
		return application.Affected{Kind: application.KindGroup, ID: g.ID().String(), Revision: rev}
	}
	const cli = "taskline-cli"
	c.Assert(got, qt.DeepEquals, []entry{
		{application.CommandResumeContext, application.ClientMCP, "agent", taskRef(2)},
		{application.CommandParkContext, application.ClientLocal, cli, groupRef(root, 2)},
		{application.CommandMoveTask, application.ClientLocal, cli, taskRef(2)},
		// The task was created in Inbox; it is in the group now.
		{application.CommandCreateTask, application.ClientLocal, cli, taskRef(1)},
		{application.CommandCreateGroup, application.ClientLocal, cli, groupRef(sub, 1)},
		{application.CommandCreateGroup, application.ClientLocal, cli, groupRef(root, 1)},
	})
	c.Assert(card.Recent[0].At.After(card.Recent[1].At), qt.IsTrue)
	c.Assert(moved.Task().GroupID(), qt.Equals, sub.ID())

	taskCard, _ := e.card(domain.TaskContext(task.ID()))
	c.Assert(taskCard.Recent, qt.HasLen, 3, qt.Commentf("resume, move and create"))
	c.Assert(taskCard.Recent[2].CommandType, qt.Equals, application.CommandCreateTask)

	for i := range 12 {
		_, err = e.park(domain.TaskContext(task.ID()), domain.Revision(2+i), strings.Repeat("n", i+1))
		c.Assert(err, qt.IsNil)
	}
	taskCard, _ = e.card(domain.TaskContext(task.ID()))
	c.Assert(taskCard.Recent, qt.HasLen, application.MaxCardActivity)
	c.Assert(taskCard.Recent[0].Target.Revision, qt.Equals, domain.Revision(14))

	e.deleteTask(e.current(task.ID()))
	e.clock.advance(day)
	e.purge()
	card, _ = e.card(domain.GroupContext(root.ID()))
	c.Assert(card.Recent[0].CommandType, qt.Equals, application.CommandParkContext,
		qt.Commentf("a purged task takes its activity with it"))
}

// TestContextCardShowsAnMCPClientItsOwnName: the names of MCP clients are
// the owner's to list, so the card an MCP client reads names only the
// commands it ran itself, and keeps the client kind of the others. The
// owner sees every name.
func TestContextCardShowsAnMCPClientItsOwnName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.actor.LocalClient = "taskline-cli"
	task := e.create("Shared").Task()
	_, tok := e.register("agent", domain.ScopeRead|domain.ScopeWrite)
	agent := e.login("agent", tok)
	_, tok = e.register("other", domain.ScopeRead|domain.ScopeWrite)
	other := e.login("other", tok)
	target := domain.TaskContext(task.ID())
	// Both clients act for the owner, so each parks a note of its own: a
	// second resume of the same target would change nothing.
	for i, actor := range []application.Actor{agent, other} {
		_, err := e.svc.ParkContext(t.Context(), actor, application.ParkContext{
			Workspace: e.ws, Key: e.key(), Target: target, ExpectedRevision: domain.Revision(1 + i), Note: strconv.Itoa(i),
		})
		c.Assert(err, qt.IsNil)
	}

	type entry struct {
		Kind application.ClientKind
		Name string
	}
	names := func(actor application.Actor) []entry {
		c.Helper()
		card, found, err := e.svc.GetContext(t.Context(), actor, application.GetContext{Workspace: e.ws, Target: target})
		c.Assert(err, qt.IsNil)
		c.Assert(found, qt.IsTrue)
		var out []entry
		for _, a := range card.Recent {
			out = append(out, entry{a.ClientKind, a.ClientName})
		}
		return out
	}
	c.Assert(names(e.actor), qt.DeepEquals, []entry{
		{application.ClientMCP, "other"}, {application.ClientMCP, "agent"}, {application.ClientLocal, "taskline-cli"},
	})
	c.Assert(names(agent), qt.DeepEquals, []entry{
		{application.ClientMCP, ""}, {application.ClientMCP, "agent"}, {application.ClientLocal, ""},
	})
	c.Assert(names(other), qt.DeepEquals, []entry{
		{application.ClientMCP, "other"}, {application.ClientMCP, ""}, {application.ClientLocal, ""},
	})
}

// parkView is what a park may change in a task or a group, and the rest
// of its record, which it may not.
type parkView struct {
	rest     any
	revision domain.Revision
	note     string
}

func taskView(t domain.Task) parkView {
	r := t.Record()
	v := parkView{revision: r.Revision, note: r.Resume.Text}
	r.Revision, r.UpdatedAt, r.UpdatedBy, r.Resume = 0, time.Time{}, domain.PrincipalID{}, domain.ResumeNote{}
	v.rest = r
	return v
}

func groupView(g domain.Group) parkView {
	r := g.Record()
	v := parkView{revision: r.Revision, note: r.Resume.Text}
	r.Revision, r.UpdatedAt, r.UpdatedBy, r.Resume = 0, time.Time{}, domain.PrincipalID{}, domain.ResumeNote{}
	v.rest = r
	return v
}

// TestParkAndResumeChangeNothingElse is a property: whatever note is
// parked on a task, a root group or its subgroup, completed, archived or
// not, the target keeps every field but its note, and its revision grows
// by one exactly when the note changes; the other task and groups stay
// exactly as they were. Resuming any of them changes none of them.
func TestParkAndResumeChangeNothingElse(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		c := qt.New(t)
		e := newEnv(c)
		res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
			Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Property",
			Urgency: rapid.SampledFrom(domain.Urgencies()).Draw(rt, "urgency"), Pinned: rapid.Bool().Draw(rt, "pinned"),
			Excerpt: rapid.SampledFrom([]string{"", "Short."}).Draw(rt, "excerpt"),
		})
		if err != nil {
			rt.Fatalf("create: %v", err)
		}
		task := res.Task()
		if rapid.Bool().Draw(rt, "completed") {
			r, err := e.transition(task.ID(), 1, domain.Transition{Action: domain.ActionComplete})
			if err != nil {
				rt.Fatalf("complete: %v", err)
			}
			task = r.Task()
		}
		group := e.root("Group")
		sub := e.sub(group, "Subgroup")
		if rapid.Bool().Draw(rt, "archived") {
			at := group.Record().CreatedAt.Add(time.Minute)
			group = e.put(group, func(r *domain.GroupRecord) { r.ArchivedAt = at })
			sub = e.put(sub, func(r *domain.GroupRecord) { r.ArchivedAt = at })
		}
		targets := []domain.ContextTarget{
			domain.TaskContext(task.ID()), domain.GroupContext(group.ID()), domain.GroupContext(sub.ID()),
		}
		views := func() []parkView {
			return []parkView{taskView(e.current(task.ID())), groupView(e.stored(group.ID())), groupView(e.stored(sub.ID()))}
		}
		for i := range rapid.IntRange(1, 8).Draw(rt, "steps") {
			before := views()
			which := rapid.IntRange(0, len(targets)-1).Draw(rt, "target")
			parked, note := -1, ""
			if rapid.Bool().Draw(rt, "park") {
				parked, note = which, rapid.SampledFrom([]string{"", "a", "b\nnext", "ё"}).Draw(rt, "note")
				if _, err := e.park(targets[which], before[which].revision, note); err != nil {
					rt.Fatalf("step %d: park the %s: %v", i, targets[which].Kind(), err)
				}
			} else if _, err := e.resume(targets[which]); err != nil {
				rt.Fatalf("step %d: resume the %s: %v", i, targets[which].Kind(), err)
			}
			if err := parkChangedOnlyTheNote(before, views(), parked, note); err != nil {
				rt.Fatalf("step %d: %v", i, err)
			}
		}
	})
}

// parkChangedOnlyTheNote compares the views before and after a step: the
// target of a park, at index parked, has the new note and the next
// revision when the note changed, and the rest of every view is as it was.
func parkChangedOnlyTheNote(before, after []parkView, parked int, note string) error {
	for j := range before {
		if j != parked {
			if after[j] != before[j] {
				return fmt.Errorf("target %d changed:\n%+v\n%+v", j, after[j], before[j])
			}
			continue
		}
		want := before[j].revision
		if note != before[j].note {
			want++
		}
		if after[j].rest != before[j].rest || after[j].revision != want || after[j].note != note {
			return fmt.Errorf("park %q of target %d changed more than the note:\n%+v\n%+v", note, j, after[j], before[j])
		}
	}
	return nil
}

// TestContextCommandsOfAnMCPClient: a client with the write scope parks
// and resumes, and one without it is denied with the target in the audit
// record.
func TestContextCommandsOfAnMCPClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	task := e.create("Shared").Task()
	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	_, err := e.svc.ParkContext(t.Context(), reader, application.ParkContext{
		Workspace: e.ws, Key: e.key(), Target: domain.TaskContext(task.ID()), ExpectedRevision: 1, Note: "x",
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	e.svc.Close()
	denial := e.lastAudit()
	c.Assert(denial.Outcome, qt.Equals, application.OutcomeDenied)
	c.Assert(denial.CommandType, qt.Equals, application.CommandParkContext)
	c.Assert(denial.Affected, qt.DeepEquals, []application.AuditEntry{{Kind: application.KindTask, ID: task.ID().String()}})
	card, found, err := e.svc.GetContext(t.Context(), reader, application.GetContext{Workspace: e.ws, Target: domain.TaskContext(task.ID())})
	c.Assert(err, qt.IsNil)
	c.Assert(found, qt.IsTrue)
	c.Assert(cardTask(c, card.Entity).ID(), qt.Equals, task.ID())
}
