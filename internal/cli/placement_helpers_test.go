package cli_test

import (
	"cmp"
	"context"
	"slices"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The fake core places tasks as the command layer does, with the groups
// of its fake group service: a group must take new tasks, a task goes last
// in its list unless the command says otherwise, and its effective
// organization follows its group. Keys never run out in these tests.

// groupsOf returns the fake group service behind the core, or nil.
func (f *fakeCore) groupsOf() *fakeGroups {
	if g, ok := f.GroupService.(*fakeGroups); ok {
		return g
	}
	if g, ok := f.GroupService.(prunedGroups); ok {
		return g.fakeGroups
	}
	return nil
}

// group returns the group with id and its root group: the zero Groups for
// Inbox, and an invalid field for a group the fake service lacks.
func (f *fakeCore) group(field string, id domain.GroupID) (group, parent domain.Group, err error) {
	if id.IsZero() {
		return domain.Group{}, domain.Group{}, nil
	}
	g := f.groupsOf()
	if g == nil {
		return domain.Group{}, domain.Group{}, noSuch(field, "group")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.find(id)
	if i < 0 {
		return domain.Group{}, domain.Group{}, noSuch(field, "group")
	}
	if j := g.find(g.groups[i].ParentID()); j >= 0 {
		parent = g.groups[j]
	}
	return g.groups[i], parent, nil
}

// entity returns t with its effective organization. The caller holds the
// lock.
func (f *fakeCore) entity(t domain.Task) application.TaskEntity {
	group, parent, err := f.group("group_id", t.GroupID())
	f.c.Assert(err, qt.IsNil)
	org, err := t.EffectiveOrganization(group, parent)
	f.c.Assert(err, qt.IsNil)
	return application.TaskEntity{Task: t, Organization: org, Reminders: slices.Clone(f.reminders[t.ID()])}
}

// list returns the tasks of a group, or of Inbox, other than self, in
// manual order. The caller holds the lock.
func (f *fakeCore) list(group domain.GroupID, self domain.TaskID) []domain.Task {
	var out []domain.Task
	for i := range f.tasks {
		if t := &f.tasks[i]; t.GroupID() == group && t.ID() != self {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b domain.Task) int {
		return cmp.Or(cmp.Compare(a.SortKey(), b.SortKey()), cmp.Compare(a.ID().String(), b.ID().String()))
	})
	return out
}

// place returns the key of task self in a list where after says: last for
// the zero patch, first for a clear, right after a task of the list it
// names. The caller holds the lock.
func (f *fakeCore) place(group domain.GroupID, after domain.Patch[domain.TaskID], self domain.TaskID) (domain.SortKey, error) {
	tasks := f.list(group, self)
	at := len(tasks)
	if after.Cleared() {
		at = 0
	}
	if id, ok := after.Value(); ok {
		j := slices.IndexFunc(tasks, func(t domain.Task) bool { return t.ID() == id })
		if j < 0 {
			return "", domain.Invalid("after_id", domain.ReasonInvalidValue, "the task to place after is in another list")
		}
		at = j + 1
	}
	var lo, hi domain.SortKey
	if at > 0 {
		lo = tasks[at-1].SortKey()
	}
	if at < len(tasks) {
		hi = tasks[at].SortKey()
	}
	return domain.OrderKey(lo, hi)
}

func (f *fakeCore) MoveTask(_ context.Context, _ application.Actor, cmd application.MoveTask) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moves = append(f.moves, cmd)
	req := request{method: ipc.MethodTasksMove, id: cmd.ID, rev: cmd.ExpectedRevision, group: cmd.Group, after: cmd.After}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		return f.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodTasksMove, func(t domain.Task) (domain.Task, bool, error) {
			group, parent, err := f.group("group_id", cmd.Group)
			if err != nil {
				return domain.Task{}, false, err
			}
			key, err := f.place(cmd.Group, cmd.After, t.ID())
			if err != nil {
				return domain.Task{}, false, err
			}
			next, changed, err := t.Move(group, parent, key, epoch.Add(time.Hour), f.owner())
			return next, len(changed) > 0, err
		})
	})
}

// AssignTaskOrganization sets the task's organization at once, refusing
// an organization the fake group service lacks, as the command layer does.
func (f *fakeCore) AssignTaskOrganization(
	_ context.Context, _ application.Actor, cmd application.AssignTaskOrganization,
) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assigns = append(f.assigns, cmd)
	req := request{method: ipc.MethodTasksAssignOrganization, id: cmd.ID, rev: cmd.ExpectedRevision, org: cmd.Organization}
	return f.keyed(cmd.Key, req, func() (application.MutationResult, error) {
		if err := f.requireOrganization(cmd.Organization.ID); err != nil {
			return application.MutationResult{}, err
		}
		return f.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodTasksAssignOrganization, func(t domain.Task) (domain.Task, bool, error) {
			next, changed, err := t.AssignOrganization(cmd.Organization, epoch.Add(time.Hour), f.owner())
			return next, len(changed) > 0, err
		})
	})
}

// requireOrganization refuses an organization the fake group service
// lacks; the zero ID is none. The caller holds the lock.
func (f *fakeCore) requireOrganization(id domain.OrganizationID) error {
	if id.IsZero() {
		return nil
	}
	g := f.groupsOf()
	if g == nil {
		return noSuch("organization_id", "organization")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requireOrganization(id)
}

// DeleteGroup deletes the group through the fake group service, then
// moves the group's tasks to the end of the destination, as the command
// layer does in one transaction.
func (f *fakeCore) DeleteGroup(
	ctx context.Context, actor application.Actor, cmd application.DeleteGroup,
) (application.MutationResult, error) {
	dest, parent, err := f.group("move_tasks_to", cmd.MoveTasksTo)
	if err != nil {
		return application.MutationResult{}, err
	}
	res, err := f.GroupService.DeleteGroup(ctx, actor, cmd)
	if err != nil {
		return application.MutationResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	moved := f.list(cmd.ID, domain.TaskID{})
	for i := range moved {
		t := &moved[i]
		key, err := f.place(dest.ID(), domain.Patch[domain.TaskID]{}, t.ID())
		f.c.Assert(err, qt.IsNil)
		next, _, err := t.Place(dest, parent, key, epoch.Add(time.Hour), f.owner())
		f.c.Assert(err, qt.IsNil)
		f.tasks[slices.IndexFunc(f.tasks, func(x domain.Task) bool { return x.ID() == t.ID() })] = next
		res.Affected = append(res.Affected, application.Affected{
			Kind: application.KindTask, ID: next.ID().String(), Revision: next.Revision(),
		})
	}
	return res, nil
}

func (g *fakeGroups) DeleteGroup(_ context.Context, _ application.Actor, cmd application.DeleteGroup) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.deletes = append(g.deletes, cmd)
	return g.change(cmd.ID, cmd.ExpectedRevision, ipc.MethodGroupsDelete, func(cur domain.Group) (domain.Group, []string, error) {
		return cur.Delete(g.siblings(domain.GroupID{}, cur.ID()), g.now(), g.by)
	})
}

// listed reports whether the list query q keeps t. The caller holds the
// lock.
func (f *fakeCore) listed(q application.ListTasks, t domain.Task) bool {
	visibility := cmp.Or(q.Visibility, domain.VisibilityWorking)
	if t.Visibility() != visibility || len(q.Statuses) > 0 && !slices.Contains(q.Statuses, t.Status()) {
		return false
	}
	if q.Inbox {
		return t.GroupID().IsZero()
	}
	if q.Group.IsZero() || t.GroupID() == q.Group {
		return true
	}
	if !q.Subgroups || t.GroupID().IsZero() {
		return false
	}
	group, _, err := f.group("group_id", t.GroupID())
	return err == nil && group.ParentID() == q.Group
}
