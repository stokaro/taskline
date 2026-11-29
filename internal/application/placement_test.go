package application_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func taskOf(c *qt.C, res application.MutationResult) application.TaskEntity {
	c.Helper()
	e, ok := res.Entity.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return e
}

// createIn creates a task in group, the zero ID for Inbox, at the place
// after asks for.
func (e *env) createIn(group domain.GroupID, after domain.Patch[domain.TaskID], title string) (application.MutationResult, error) {
	e.c.Helper()
	return e.svc.CreateTask(e.c.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: title, Group: group, After: after,
	})
}

// addIn is createIn for a creation that must succeed.
func (e *env) addIn(group domain.GroupID, after domain.Patch[domain.TaskID], title string) domain.Task {
	e.c.Helper()
	res, err := e.createIn(group, after, title)
	e.c.Assert(err, qt.IsNil)
	return res.Task()
}

func (e *env) move(actor application.Actor, t domain.Task, group domain.GroupID, after domain.Patch[domain.TaskID],
) (application.MutationResult, error) {
	e.c.Helper()
	return e.svc.MoveTask(e.c.Context(), actor, application.MoveTask{
		Workspace: e.ws, Key: e.key(), ID: t.ID(), ExpectedRevision: t.Revision(), Group: group, After: after,
	})
}

// assign stores the task with the organization assignment, as the
// assignment command of b3 will (Task.AssignOrganization).
func (e *env) assign(t domain.Task, o domain.TaskOrganization) domain.Task {
	e.c.Helper()
	next, _, err := e.current(t.ID()).AssignOrganization(o, e.clock.Now(), e.actor.Principal)
	e.c.Assert(err, qt.IsNil)
	e.store.put(next)
	return next
}

// current returns the task as the store holds it now.
func (e *env) current(id domain.TaskID) domain.Task {
	e.c.Helper()
	t, ok := e.store.snapshot().tasks[id]
	e.c.Assert(ok, qt.IsTrue)
	return t
}

// order lists the titles of the tasks of group, the zero ID for Inbox,
// deleted and archived ones included, in manual order, and checks that
// their keys are distinct.
func (e *env) order(group domain.GroupID) []string {
	e.c.Helper()
	var tasks []domain.Task
	all := e.store.snapshot().tasks
	for id := range all {
		if all[id].GroupID() == group {
			tasks = append(tasks, all[id])
		}
	}
	slices.SortFunc(tasks, func(a, b domain.Task) int { return strings.Compare(string(a.SortKey()), string(b.SortKey())) })
	out := make([]string, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		if i > 0 && tasks[i-1].SortKey() == t.SortKey() {
			e.c.Fatalf("%q and %q share the key %q", tasks[i-1].Record().Title, t.Record().Title, t.SortKey())
		}
		out[i] = t.Record().Title
	}
	return out
}

func TestCreateTaskPlacesIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	passports := e.sub(work, "Passports")

	one := e.addIn(domain.GroupID{}, domain.Patch[domain.TaskID]{}, "one")
	two := e.addIn(domain.GroupID{}, domain.Patch[domain.TaskID]{}, "two")
	c.Assert([]domain.SortKey{one.SortKey(), two.SortKey()}, qt.DeepEquals, []domain.SortKey{"V", "V001"},
		qt.Commentf("a new task goes last, one step after the last task"))
	e.addIn(domain.GroupID{}, domain.Clear[domain.TaskID](), "first")
	e.addIn(domain.GroupID{}, domain.Set(one.ID()), "after one")
	e.addIn(domain.GroupID{}, domain.Set(two.ID()), "after two")
	c.Assert(e.order(domain.GroupID{}), qt.DeepEquals, []string{"first", "one", "after one", "two", "after two"})
	alone := e.addIn(work.ID(), domain.Clear[domain.TaskID](), "first in an empty list")
	c.Assert(alone.SortKey(), qt.Equals, domain.SortKey("V"))

	res, err := e.createIn(passports.ID(), domain.Patch[domain.TaskID]{}, "renew")
	c.Assert(err, qt.IsNil)
	got := taskOf(c, res)
	c.Assert(got.Task.GroupID(), qt.Equals, passports.ID())
	c.Assert(got.Task.Organization(), qt.Equals, domain.Inherited())
	c.Assert(got.Organization, qt.Equals, acme.ID(), qt.Commentf("the subgroup's effective organization is its root's"))
	c.Assert(e.lastAudit().Affected[0].Fields, qt.Contains, "group_id")

	deleted := e.put(e.root("Old"), func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })
	archived := e.put(e.root("Done"), func(r *domain.GroupRecord) { r.ArchivedAt = r.CreatedAt })
	refusals := []struct {
		name  string
		group domain.GroupID
		after domain.Patch[domain.TaskID]
		want  []string
	}{
		{"deleted group", deleted.ID(), domain.Patch[domain.TaskID]{}, []string{"group_id/deleted"}},
		{"archived group", archived.ID(), domain.Patch[domain.TaskID]{}, []string{"group_id/invalid_value"}},
		{"unknown group", e.groupID(), domain.Patch[domain.TaskID]{}, []string{"group_id/invalid_value"}},
		{"after a task of another list", passports.ID(), domain.Set(one.ID()), []string{"after_id/invalid_value"}},
		{"after a missing task", domain.GroupID{}, domain.Set(e.taskID()), []string{"after_id/invalid_value"}},
	}
	for _, tc := range refusals {
		_, refusal := e.createIn(tc.group, tc.after, "refused")
		c.Assert(refusal, qt.ErrorIs, domain.ErrValidation, qt.Commentf("%s", tc.name))
		c.Assert(fieldsOf(c, refusal), qt.DeepEquals, tc.want, qt.Commentf("%s", tc.name))
	}
	// A bad title and a bad place are reported together.
	_, err = e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: " ", Group: e.groupID(), After: domain.Set(e.taskID()),
	})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"title/required", "group_id/invalid_value"})
}

func TestMoveTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	inbox := domain.GroupID{}
	last := domain.Patch[domain.TaskID]{}
	a := e.addIn(inbox, last, "a")
	e.addIn(inbox, last, "b")
	w := e.addIn(work.ID(), last, "w")

	res, err := e.move(e.actor, a, work.ID(), last)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	moved := taskOf(c, res)
	c.Assert(moved.Organization, qt.Equals, acme.ID(), qt.Commentf("an inherited organization follows the move"))
	c.Assert(moved.Task.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: a.ID().String(), Revision: 2}})
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"group_id", "sort_key"})
	c.Assert(e.order(work.ID()), qt.DeepEquals, []string{"w", "a"})
	c.Assert(e.order(inbox), qt.DeepEquals, []string{"b"})

	again, err := e.move(e.actor, moved.Task, work.ID(), last)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeUnchanged, qt.Commentf("the last task moved last stays"))
	again, err = e.move(e.actor, moved.Task, work.ID(), domain.Set(w.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeUnchanged, qt.Commentf("right after its predecessor"))

	first, err := e.move(e.actor, moved.Task, work.ID(), domain.Clear[domain.TaskID]())
	c.Assert(err, qt.IsNil)
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"sort_key"})
	c.Assert(e.order(work.ID()), qt.DeepEquals, []string{"a", "w"})

	// An MCP client moves tasks with no approval step.
	_, tok := e.register("codex-personal", 0)
	agent := e.login("codex-personal", tok)
	res, err = e.move(agent, first.Task(), inbox, domain.Clear[domain.TaskID]())
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(taskOf(c, res).Organization.IsZero(), qt.IsTrue, qt.Commentf("in Inbox the task is personal"))
	c.Assert(e.order(inbox), qt.DeepEquals, []string{"a", "b"})

	stale, err := e.move(e.actor, w, inbox, last)
	c.Assert(err, qt.IsNil)
	_, err = e.move(e.actor, w, work.ID(), last)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(conflict.Current, qt.CmpEquals(cmpDomain), application.Entity(taskOf(c, stale)),
		qt.Commentf("the conflict carries the task as stored"))
}

func TestMoveTaskRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	inbox, last := domain.GroupID{}, domain.Patch[domain.TaskID]{}
	work := e.root("Work")
	a := e.addIn(inbox, last, "a")
	w := e.addIn(work.ID(), last, "w")
	archived := e.put(e.root("Done"), func(r *domain.GroupRecord) { r.ArchivedAt = r.CreatedAt })

	refusals := []struct {
		name  string
		group domain.GroupID
		after domain.Patch[domain.TaskID]
		want  []string
	}{
		{"after itself", inbox, domain.Set(a.ID()), []string{"after_id/invalid_value"}},
		{"after a task of another list", inbox, domain.Set(w.ID()), []string{"after_id/invalid_value"}},
		{"into an archived group", archived.ID(), last, []string{"group_id/invalid_value"}},
		{"into an unknown group", e.groupID(), last, []string{"group_id/invalid_value"}},
		{
			"into an archived group after a missing task", archived.ID(), domain.Set(e.taskID()),
			[]string{"group_id/invalid_value", "after_id/invalid_value"},
		},
	}
	for _, tc := range refusals {
		_, err := e.move(e.actor, a, tc.group, tc.after)
		c.Assert(fieldsOf(c, err), qt.DeepEquals, tc.want, qt.Commentf("%s", tc.name))
	}

	// A task already in an archived group can be reordered there.
	inArchived := e.addIn(inbox, last, "x")
	e.store.put(placed(c, inArchived, archived.ID(), "V"))
	other := e.addIn(inbox, last, "y")
	e.store.put(placed(c, other, archived.ID(), "W"))
	_, err := e.move(e.actor, e.current(other.ID()), archived.ID(), domain.Clear[domain.TaskID]())
	c.Assert(err, qt.IsNil)
	c.Assert(e.order(archived.ID()), qt.DeepEquals, []string{"y", "x"})

	// A deleted task refuses the move before its request is checked.
	deleted, err := e.transition(a.ID(), a.Revision(), domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	_, err = e.move(e.actor, deleted.Task(), e.groupID(), domain.Set(e.taskID()))
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
}

// placed returns t in group at the key, as a store holds a task that a
// command placed there.
func placed(c *qt.C, t domain.Task, group domain.GroupID, key domain.SortKey) domain.Task {
	c.Helper()
	r := t.Record()
	r.GroupID, r.SortKey = group, key
	out, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	return out
}

// TestMoveTaskRespreadsAFullGap moves a task between two tasks whose keys
// leave no room: the keys of the whole list are spread again in one
// commit, the moved task first among what the result names.
func TestMoveTaskRespreadsAFullGap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	inbox, last := domain.GroupID{}, domain.Patch[domain.TaskID]{}
	lo := e.addIn(inbox, last, "lo")
	hi := e.addIn(inbox, last, "hi")
	e.store.put(placed(c, lo, inbox, domain.SortKey(strings.Repeat("a", domain.MaxSortKeyLength))))
	e.store.put(placed(c, hi, inbox, domain.SortKey(strings.Repeat("a", domain.MaxSortKeyLength-1)+"b")))
	mid := e.addIn(inbox, last, "mid")
	before := len(e.store.snapshot().changes)

	res, err := e.move(e.actor, mid, inbox, domain.Set(lo.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(e.order(inbox), qt.DeepEquals, []string{"lo", "mid", "hi"})
	spread := domain.SpreadKeys(3)
	c.Assert([]domain.SortKey{e.current(lo.ID()).SortKey(), e.current(mid.ID()).SortKey(), e.current(hi.ID()).SortKey()},
		qt.DeepEquals, spread)
	ids := make([]string, len(res.Affected))
	for i, a := range res.Affected {
		ids[i] = a.ID
	}
	c.Assert(ids, qt.DeepEquals, []string{mid.ID().String(), lo.ID().String(), hi.ID().String()})
	changes := e.store.snapshot().changes[before:]
	c.Assert(changes, qt.HasLen, 3)
	for _, ch := range changes {
		c.Assert(ch.Seq, qt.Equals, res.CommitSeq, qt.Commentf("one commit"))
	}
}

func TestDeleteGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	acme := e.createOrg("Acme")
	other := e.createOrg("Globex")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	home := e.root("Home")
	inbox, last := domain.GroupID{}, domain.Patch[domain.TaskID]{}
	e.addIn(home.ID(), last, "h")
	w1 := e.addIn(work.ID(), last, "w1")
	w2 := e.addIn(work.ID(), last, "w2")
	w3 := e.addIn(work.ID(), last, "w3")
	e.assign(w2, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: other.ID()})
	_, err := e.transition(w3.ID(), w3.Revision(), domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	del := func(actor application.Actor, g domain.Group, to domain.GroupID) (application.MutationResult, error) {
		return e.svc.DeleteGroup(t.Context(), actor, application.DeleteGroup{
			Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(), MoveTasksTo: to,
		})
	}

	_, tok := e.register("codex-personal", 0)
	agent := e.login("codex-personal", tok)
	_, err = del(agent, work, home.ID())
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(err, qt.ErrorMatches, "only the owner deletes groups, from the taskline command line")

	sub := e.sub(work, "Passports")
	_, err = del(e.actor, work, home.ID())
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"id/invalid_value"}, qt.Commentf("a subgroup holds the delete"))
	_, err = del(e.actor, sub, sub.ID())
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"move_tasks_to/invalid_value"})
	done := e.put(e.root("Done"), func(r *domain.GroupRecord) { r.ArchivedAt = r.CreatedAt })
	_, err = del(e.actor, sub, done.ID())
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"move_tasks_to/invalid_value"})
	_, err = del(e.actor, sub, e.groupID())
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"move_tasks_to/invalid_value"})
	_, err = del(e.actor, sub, inbox)
	c.Assert(err, qt.IsNil)

	start := e.store.snapshot()
	res, err := del(e.actor, work, home.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Group.Deleted(), qt.IsTrue)
	c.Assert(res.AffectedTruncated, qt.IsFalse)
	kinds := make([]string, len(res.Affected))
	for i, a := range res.Affected {
		kinds[i] = a.Kind + ":" + a.ID
	}
	c.Assert(kinds, qt.DeepEquals, []string{
		"group:" + work.ID().String(), "task:" + w1.ID().String(), "task:" + w2.ID().String(), "task:" + w3.ID().String(),
	}, qt.Commentf("the group first, then its tasks in their order"))
	c.Assert(e.order(home.ID()), qt.DeepEquals, []string{"h", "w1", "w2", "w3"}, qt.Commentf("the deleted task moves too"))
	c.Assert(e.order(work.ID()), qt.HasLen, 0)
	changes := e.store.snapshot().changes[len(start.changes):]
	c.Assert(changes, qt.HasLen, 4)

	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{
		Workspace: e.ws, Group: home.ID(), Order: application.OrderManual,
	})
	c.Assert(err, qt.IsNil)
	orgs := map[string]domain.OrganizationID{}
	for _, te := range page.Tasks {
		orgs[te.Task.Record().Title] = te.Organization
	}
	c.Assert(orgs, qt.CmpEquals(cmpDomain), map[string]domain.OrganizationID{"h": {}, "w1": {}, "w2": other.ID()},
		qt.Commentf("inherited tasks take the destination's organization; an explicit one stays"))

	_, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Group: work.ID()})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"group_id/deleted"})
	_, err = e.move(e.actor, e.current(w1.ID()), work.ID(), last)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"group_id/deleted"})
}

// TestDeleteALargeGroup deletes a group with more tasks than a result
// names, archived and deleted ones among them: one commit moves every
// task and records a change for each, the result names the group and the
// first tasks and says the list is cut, the audit record names them all,
// and a replay returns the same cut result.
func TestDeleteALargeGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	big := e.root("Big")
	inbox := domain.GroupID{}
	kept := e.addIn(inbox, domain.Patch[domain.TaskID]{}, "already in Inbox")

	n := application.MaxAffected + 1
	keys := domain.SpreadKeys(n + 2)
	for i := range n + 2 {
		task, err := domain.CreateTask(domain.NewTask{
			ID: e.taskID(), WorkspaceID: e.ws, Title: "task", At: e.clock.Now(), By: e.actor.Principal,
			Group: big, SortKey: keys[i],
		})
		c.Assert(err, qt.IsNil)
		if i == n {
			task, _, err = task.Apply(domain.Transition{Action: domain.ActionArchive}, e.clock.Now(), e.actor.Principal)
		}
		if i == n+1 {
			task, _, err = task.Apply(domain.Transition{Action: domain.ActionDelete}, e.clock.Now(), e.actor.Principal)
		}
		c.Assert(err, qt.IsNil)
		e.store.put(task)
	}
	start := e.store.snapshot()
	runs, commits := e.store.transactions()

	cmd := application.DeleteGroup{Workspace: e.ws, Key: e.key(), ID: big.ID(), ExpectedRevision: 1}
	res, err := e.svc.DeleteGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	_, afterCommits := e.store.transactions()
	c.Assert(afterCommits-commits, qt.Equals, 1, qt.Commentf("one commit (%d transactions before)", runs))
	c.Assert(res.Affected, qt.HasLen, application.MaxAffected)
	c.Assert(res.Affected[0], qt.Equals, application.Affected{Kind: "group", ID: big.ID().String(), Revision: 2})
	c.Assert(res.AffectedTruncated, qt.IsTrue)

	state := e.store.snapshot()
	for _, task := range state.tasks {
		c.Assert(task.GroupID().IsZero(), qt.IsTrue, qt.Commentf("%s is still in the group", task.ID()))
	}
	titles := e.order(inbox)
	c.Assert(titles[0], qt.Equals, kept.Record().Title, qt.Commentf("the moved tasks go after the tasks already there"))
	c.Assert(titles, qt.HasLen, n+3)
	changes := state.changes[len(start.changes):]
	c.Assert(changes, qt.HasLen, n+3, qt.Commentf("a change record for the group and for every task"))
	audit := state.audits[len(state.audits)-1]
	c.Assert(audit.Affected, qt.HasLen, n+3, qt.Commentf("the audit record names every task"))

	again, err := e.svc.DeleteGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Affected, qt.DeepEquals, res.Affected)
	c.Assert(again.AffectedTruncated, qt.IsTrue)
}

// TestGroupChangesDeriveTaskChanges checks that a task whose effective
// organization comes from its group gets a derived change record when the
// group's organization changes, by an edit or a move of the group, and a
// task with an explicit organization does not.
// TestDeleteAGroupAtTheCap deletes a group whose tasks and the group
// itself make exactly MaxAffected entities: the result names them all and
// is not cut.
func TestDeleteAGroupAtTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	full := e.root("Full")
	n := application.MaxAffected - 1
	keys := domain.SpreadKeys(n)
	for i := range n {
		task, err := domain.CreateTask(domain.NewTask{
			ID: e.taskID(), WorkspaceID: e.ws, Title: "task", At: e.clock.Now(), By: e.actor.Principal,
			Group: full, SortKey: keys[i],
		})
		c.Assert(err, qt.IsNil)
		e.store.put(task)
	}
	res, err := e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: full.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Affected, qt.HasLen, application.MaxAffected)
	c.Assert(res.AffectedTruncated, qt.IsFalse)
}

// TestDeleteGroupRespreadsAFullDestination moves the tasks of a deleted
// group after a last task whose key has no room after it: the keys of the
// destination are spread again in the same commit, its own task first and
// the moved tasks after it in their order.
func TestDeleteGroupRespreadsAFullDestination(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	dest, old := e.root("Dest"), e.root("Old")
	last := domain.Patch[domain.TaskID]{}
	kept := e.addIn(dest.ID(), last, "kept")
	e.store.put(placed(c, kept, dest.ID(), domain.SortKey(strings.Repeat("z", domain.MaxSortKeyLength))))
	e.addIn(old.ID(), last, "one")
	e.addIn(old.ID(), last, "two")

	res, err := e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: old.ID(), ExpectedRevision: 1, MoveTasksTo: dest.ID(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.order(dest.ID()), qt.DeepEquals, []string{"kept", "one", "two"})
	now := e.current(kept.ID())
	c.Assert(now.SortKey(), qt.Equals, domain.SpreadKeys(3)[0])
	c.Assert(now.Revision(), qt.Equals, kept.Revision()+1, qt.Commentf("the respread changed its key"))
	c.Assert(res.Affected, qt.HasLen, 4, qt.Commentf("the group, the moved tasks and the respread task"))
}

// TestAMissingGroupIsCorrupt reads a task whose group the store does not
// have, and moves a task into a subgroup whose root group it does not
// have; the foreign keys rule out both, so each is a corrupt record.
func TestAMissingGroupIsCorrupt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	stray := e.addIn(domain.GroupID{}, domain.Patch[domain.TaskID]{}, "stray")
	e.store.put(placed(c, stray, e.groupID(), stray.SortKey()))
	_, err := e.svc.GetTask(t.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: stray.ID()})
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)

	orphan := e.put(e.root("Orphan"), func(r *domain.GroupRecord) { r.ParentID = e.groupID() })
	task := e.addIn(domain.GroupID{}, domain.Patch[domain.TaskID]{}, "task")
	_, err = e.move(e.actor, task, orphan.ID(), domain.Patch[domain.TaskID]{})
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
}

func TestGroupChangesDeriveTaskChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, globex := e.createOrg("Acme"), e.createOrg("Globex")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	home := e.root("Home")
	sub := e.sub(work, "Passports")
	last := domain.Patch[domain.TaskID]{}
	inherited := e.addIn(work.ID(), last, "inherited")
	inSub := e.addIn(sub.ID(), last, "in sub")
	explicit := e.addIn(work.ID(), last, "explicit")
	e.assign(explicit, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: globex.ID()})

	derived := func(since int) []string {
		var out []string
		for _, ch := range e.changesSince(since) {
			if ch.Op == application.ChangeDerived {
				out = append(out, ch.Kind+":"+ch.ID)
			}
		}
		slices.Sort(out)
		return out
	}
	want := func(ids ...string) []string {
		slices.Sort(ids)
		return ids
	}

	n := len(e.store.snapshot().changes)
	_, err := e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 1,
		Patch: domain.GroupPatch{Organization: domain.Set(globex.ID())},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(derived(n), qt.DeepEquals, want(
		"group:"+sub.ID().String(), "task:"+inherited.ID().String(), "task:"+inSub.ID().String(),
	))

	n = len(e.store.snapshot().changes)
	_, err = e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 2, Patch: domain.GroupPatch{Name: domain.Set("Office")},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(derived(n), qt.IsNil, qt.Commentf("a rename changes no task's organization"))

	n = len(e.store.snapshot().changes)
	_, err = e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: sub.ID(), ExpectedRevision: e.stored(sub.ID()).Revision(), Parent: home.ID(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(derived(n), qt.DeepEquals, want("task:"+inSub.ID().String()))
}

// TestAManualCursorRefusesAChangedOrder pages Inbox in manual order. A
// move that leaves the cursor's task where it is keeps the position; a new
// key for that task, as a respread of the list gives it, ends it; and so
// does a task that left the list, or that the workspace lacks, since the
// list may have been respread after it left.
func TestAManualCursorRefusesAChangedOrder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	work := e.root("Work")
	inbox, last := domain.GroupID{}, domain.Patch[domain.TaskID]{}
	a := e.addIn(inbox, last, "a")
	b := e.addIn(inbox, last, "b")
	e.addIn(inbox, last, "c")
	d := e.addIn(inbox, last, "d")
	next := func(after domain.Task) ([]string, error) {
		c.Helper()
		q := application.ListTasks{Workspace: e.ws, Inbox: true, Order: application.OrderManual, Limit: 2}
		q.After = q.CursorAfter(after)
		page, err := e.svc.ListTasks(t.Context(), e.actor, q)
		var out []string
		for _, te := range page.Tasks {
			out = append(out, te.Task.Record().Title)
		}
		return out, err
	}

	_, err := e.move(e.actor, d, inbox, domain.Set(a.ID()))
	c.Assert(err, qt.IsNil)
	got, err := next(b)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []string{"c"})

	e.store.put(placed(c, e.current(b.ID()), inbox, "U"))
	_, err = next(b)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"cursor/invalid_value"})
	c.Assert(err, qt.ErrorMatches, `.*the order of this list changed; start again.*`)

	e.store.put(placed(c, e.current(b.ID()), work.ID(), b.SortKey()))
	_, err = next(b)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"cursor/invalid_value"}, qt.Commentf("the task left the list, with its key"))
	e.store.put(placed(c, e.current(b.ID()), inbox, b.SortKey()))
	got, err = next(b)
	c.Assert(err, qt.IsNil, qt.Commentf("the task is back under its key"))
	c.Assert(got, qt.DeepEquals, []string{"c"})

	stray, err := domain.CreateTask(domain.NewTask{
		ID: e.taskID(), WorkspaceID: e.ws, Title: "stray", At: e.clock.Now(), By: e.actor.Principal, SortKey: b.SortKey(),
	})
	c.Assert(err, qt.IsNil)
	_, err = next(stray)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"cursor/invalid_value"}, qt.Commentf("the workspace lacks the task"))
}

func TestListTasksByPlace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	work := e.root("Work")
	sub := e.sub(work, "Passports")
	inbox, last := domain.GroupID{}, domain.Patch[domain.TaskID]{}
	i1 := e.addIn(inbox, last, "i1")
	e.addIn(inbox, domain.Clear[domain.TaskID](), "i0")
	e.addIn(work.ID(), last, "w1")
	e.addIn(sub.ID(), last, "s1")
	e.addIn(work.ID(), domain.Clear[domain.TaskID](), "w0")

	titles := func(q application.ListTasks) []string {
		c.Helper()
		q.Workspace = e.ws
		var out []string
		for {
			page, err := e.svc.ListTasks(t.Context(), e.actor, q)
			c.Assert(err, qt.IsNil)
			for _, te := range page.Tasks {
				out = append(out, te.Task.Record().Title)
			}
			// The workspace holds 5 tasks, so a cursor that does not advance
			// fails here instead of paging forever.
			c.Assert(len(out) <= 5, qt.IsTrue, qt.Commentf("%q", out))
			if !page.More {
				return out
			}
			q.After = q.CursorAfter(page.Tasks[len(page.Tasks)-1].Task)
		}
	}
	c.Assert(titles(application.ListTasks{}), qt.DeepEquals, []string{"i1", "i0", "w1", "s1", "w0"})
	c.Assert(titles(application.ListTasks{Inbox: true}), qt.DeepEquals, []string{"i1", "i0"})
	c.Assert(titles(application.ListTasks{Inbox: true, Order: application.OrderManual, Limit: 1}), qt.DeepEquals, []string{"i0", "i1"})
	c.Assert(titles(application.ListTasks{Group: work.ID(), Order: application.OrderManual, Limit: 1}), qt.DeepEquals,
		[]string{"w0", "w1"})
	c.Assert(titles(application.ListTasks{Group: work.ID(), Subgroups: true}), qt.DeepEquals, []string{"w1", "s1", "w0"})
	c.Assert(titles(application.ListTasks{Group: sub.ID()}), qt.DeepEquals, []string{"s1"})

	refusals := []struct {
		name string
		q    application.ListTasks
		want []string
	}{
		{"manual without a place", application.ListTasks{Order: application.OrderManual}, []string{"order/invalid_value"}},
		{
			"manual with subgroups",
			application.ListTasks{Group: work.ID(), Subgroups: true, Order: application.OrderManual},
			[]string{"order/invalid_value"},
		},
		{"Inbox and a group", application.ListTasks{Inbox: true, Group: work.ID()}, []string{"group_id/invalid_value"}},
		{"subgroups without a group", application.ListTasks{Subgroups: true}, []string{"include_subgroups/invalid_value"}},
		{"unknown order", application.ListTasks{Order: "priority"}, []string{"order/invalid_value"}},
		{"unknown group", application.ListTasks{Group: e.groupID()}, []string{"group_id/invalid_value"}},
		{
			"a cursor of another list",
			application.ListTasks{Inbox: true, After: application.ListTasks{}.CursorAfter(i1)},
			[]string{"cursor/invalid_value"},
		},
	}
	for _, tc := range refusals {
		tc.q.Workspace = e.ws
		_, err := e.svc.ListTasks(t.Context(), e.actor, tc.q)
		c.Assert(fieldsOf(c, err), qt.DeepEquals, tc.want, qt.Commentf("%s", tc.name))
	}
}
