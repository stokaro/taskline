package domain_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// fields returns the field errors in err as values, for DeepEquals.
func fields(err error) []domain.FieldError {
	var out []domain.FieldError
	for _, fe := range fieldErrors(err) {
		out = append(out, *fe)
	}
	return out
}

// mustWorkspace returns a workspace other than the fixture's.
func mustWorkspace(c *qt.C) domain.WorkspaceID {
	c.Helper()
	ws, err := domain.ParseWorkspaceID("9a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d")
	c.Assert(err, qt.IsNil)
	return ws
}

// placeSet is a root group with an organization, a subgroup of it
// without one, a root group without one, and the organization.
type placeSet struct {
	root, sub, plain domain.Group
	org              domain.OrganizationID
}

func places(c *qt.C) placeSet {
	c.Helper()
	org := orgID(c, 1)
	root := storedGroup(c, newGroup(c, 1, domain.Group{}, "Acme", "V"), func(r *domain.GroupRecord) { r.OrganizationID = org })
	return placeSet{
		root: root, sub: newGroup(c, 2, root, "Passports", "V"), plain: newGroup(c, 3, domain.Group{}, "Home", "k"), org: org,
	}
}

// taskIn returns the task of newTask in group, with the organization
// assignment.
func taskIn(c *qt.C, group, parent domain.Group, o domain.TaskOrganization) domain.Task {
	c.Helper()
	in := newTask(c)
	in.Group, in.Parent = group, parent
	task, err := domain.CreateTask(in)
	c.Assert(err, qt.IsNil)
	if o == domain.Inherited() {
		return task
	}
	task, _, err = task.AssignOrganization(o, created, fixed(c).owner)
	c.Assert(err, qt.IsNil)
	return task
}

func TestCheckTaskGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, sub := p.root, p.sub
	archivedRoot := storedGroup(c, root, func(r *domain.GroupRecord) { r.ArchivedAt = created })
	deleted := storedGroup(c, root, func(r *domain.GroupRecord) { r.DeletedAt = created })

	c.Assert(domain.CheckTaskGroup("group_id", domain.Group{}, domain.Group{}), qt.IsNil, qt.Commentf("Inbox takes every task"))
	c.Assert(domain.CheckTaskGroup("group_id", root, domain.Group{}), qt.IsNil)
	c.Assert(domain.CheckTaskGroup("group_id", sub, root), qt.IsNil)

	err := domain.CheckTaskGroup("group_id", deleted, domain.Group{})
	c.Assert(fields(err), qt.DeepEquals, []domain.FieldError{
		{Field: "group_id", Reason: domain.ReasonDeleted, Message: "the group is deleted"},
	})
	err = domain.CheckTaskGroup("move_tasks_to", archivedRoot, domain.Group{})
	c.Assert(fields(err), qt.DeepEquals, []domain.FieldError{
		{Field: "move_tasks_to", Reason: domain.ReasonInvalidValue, Message: "the group is archived; unarchive it first"},
	})
	err = domain.CheckTaskGroup("group_id", sub, archivedRoot)
	c.Assert(fields(err), qt.DeepEquals, []domain.FieldError{{
		Field: "group_id", Reason: domain.ReasonInvalidValue,
		Message: "the group's root group is archived; unarchive it first",
	}})
	err = domain.CheckTaskGroup("group_id", sub, domain.Group{})
	c.Assert(err, qt.ErrorMatches, `the group .* has the parent .*, not ""`)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation, qt.Commentf("a wrong parent is the caller's bug"))
}

// TestTaskEffectiveOrganization checks the owner's rule for every kind of
// place: explicit, else the group's effective organization, else
// personal.
func TestTaskEffectiveOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, sub, plain, org := p.root, p.sub, p.plain, p.org
	other := orgID(c, 2)
	explicit := domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: other}
	personal := domain.TaskOrganization{Assignment: domain.AssignmentExplicit}
	tests := []struct {
		name          string
		group, parent domain.Group
		o             domain.TaskOrganization
		want          domain.OrganizationID
	}{
		{"inherited in Inbox is personal", domain.Group{}, domain.Group{}, domain.Inherited(), domain.OrganizationID{}},
		{"inherited in a group of an organization", root, domain.Group{}, domain.Inherited(), org},
		{"inherited in a subgroup takes its root group's", sub, root, domain.Inherited(), org},
		{"inherited in a personal group", plain, domain.Group{}, domain.Inherited(), domain.OrganizationID{}},
		{"explicit in Inbox", domain.Group{}, domain.Group{}, explicit, other},
		{"explicit in a group of another organization", sub, root, explicit, other},
		{"explicitly personal in a group of an organization", root, domain.Group{}, personal, domain.OrganizationID{}},
	}
	for _, tc := range tests {
		task := taskIn(c, tc.group, tc.parent, tc.o)
		got, err := task.EffectiveOrganization(tc.group, tc.parent)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
		c.Assert(got, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
		c.Assert(task.Organization(), qt.Equals, tc.o, qt.Commentf("%s", tc.name))
	}

	task := taskIn(c, root, domain.Group{}, domain.Inherited())
	_, err := task.EffectiveOrganization(plain, domain.Group{})
	c.Assert(err, qt.ErrorMatches, `the task .* is in the group ".*", not ".*"`)
	_, err = taskIn(c, sub, root, domain.Inherited()).EffectiveOrganization(sub, plain)
	c.Assert(err, qt.ErrorMatches, `the group .* has the parent .*`)
}

func TestMoveTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, sub, plain, org := p.root, p.sub, p.plain, p.org
	owner, at := fixed(c).owner, created.Add(time.Hour)
	explicit := domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: orgID(c, 2)}

	inbox := taskIn(c, domain.Group{}, domain.Group{}, domain.Inherited())
	moved, changed, err := inbox.Move(sub, root, "a1", at, owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"group_id", "sort_key"})
	c.Assert([...]any{moved.GroupID(), moved.SortKey(), moved.Revision()}, qt.Equals,
		[...]any{sub.ID(), domain.SortKey("a1"), domain.Revision(2)})
	c.Assert(moved.Record().UpdatedAt, qt.Equals, domain.Instant(at))
	effective, err := moved.EffectiveOrganization(sub, root)
	c.Assert(err, qt.IsNil)
	c.Assert(effective, qt.Equals, org, qt.Commentf("an inherited organization follows the task"))

	same, changed, err := moved.Move(sub, root, "a1", at.Add(time.Hour), owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, moved, qt.Commentf("a move to the same place changes nothing"))

	reordered, changed, err := moved.Move(sub, root, "b", at, owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"sort_key"})
	c.Assert(reordered.Revision(), qt.Equals, domain.Revision(3))

	// An explicit organization survives every move.
	own := taskIn(c, domain.Group{}, domain.Group{}, explicit)
	for _, g := range [][2]domain.Group{{root, {}}, {sub, root}, {plain, {}}, {}} {
		next, _, moveErr := own.Move(g[0], g[1], "V", at, owner)
		c.Assert(moveErr, qt.IsNil)
		c.Assert(next.Organization(), qt.Equals, explicit)
		got, orgErr := next.EffectiveOrganization(g[0], g[1])
		c.Assert(orgErr, qt.IsNil)
		c.Assert(got, qt.Equals, explicit.ID)
		own = next
	}

	// An archived group takes no new task, but a task in it can be
	// reordered.
	archived := storedGroup(c, plain, func(r *domain.GroupRecord) { r.ArchivedAt = created })
	_, _, err = inbox.Move(archived, domain.Group{}, "V", at, owner)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	inArchived := taskIn(c, plain, domain.Group{}, domain.Inherited())
	_, changed, err = inArchived.Move(archived, domain.Group{}, "x", at, owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"sort_key"})

	_, _, err = inbox.Move(root, domain.Group{}, "V0", at, owner)
	c.Assert(err, qt.ErrorMatches, `the sort key "V0" ends in 0`)
	_, _, err = inbox.Move(root, domain.Group{}, "V", at, domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	elsewhere := storedGroup(c, root, func(r *domain.GroupRecord) { r.WorkspaceID = mustWorkspace(c) })
	_, _, err = inbox.Move(elsewhere, domain.Group{}, "V", at, owner)
	c.Assert(err, qt.ErrorMatches, `the group .* is in another workspace`)
}

// TestPlaceReachesDeletedTasks checks that the core's own moves reach a
// deleted task, which refuses a move by a client.
func TestPlaceReachesDeletedTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root := p.root
	owner, at := fixed(c).owner, created.Add(time.Hour)
	task := taskIn(c, root, domain.Group{}, domain.Inherited())
	deleted, _, err := task.Apply(domain.Transition{Action: domain.ActionDelete}, at, owner)
	c.Assert(err, qt.IsNil)

	_, _, err = deleted.Move(domain.Group{}, domain.Group{}, "V", at, owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	placed, changed, err := deleted.Place(domain.Group{}, domain.Group{}, "V", at, owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"group_id"})
	c.Assert(placed.Deleted(), qt.IsTrue)
	c.Assert(placed.GroupID().IsZero(), qt.IsTrue)
}

// TestAssignOrganization checks the command path that b3 builds on: an
// assignment applies at once, with no approval step, for any principal.
func TestAssignOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, org := p.root, p.org
	f := fixed(c)
	at := created.Add(time.Hour)
	task := taskIn(c, root, domain.Group{}, domain.Inherited())
	other := orgID(c, 2)

	for _, by := range []domain.PrincipalID{f.owner, f.other} {
		explicit, changed, err := task.AssignOrganization(
			domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: other}, at, by)
		c.Assert(err, qt.IsNil)
		c.Assert(changed, qt.DeepEquals, []string{"organization_assignment", "organization_id"})
		c.Assert([...]any{explicit.Revision(), explicit.Record().UpdatedBy}, qt.Equals, [...]any{domain.Revision(2), by})
		got, err := explicit.EffectiveOrganization(root, domain.Group{})
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.Equals, other)

		reset, changed, err := explicit.AssignOrganization(domain.Inherited(), at, by)
		c.Assert(err, qt.IsNil)
		c.Assert(changed, qt.DeepEquals, []string{"organization_assignment", "organization_id"})
		got, err = reset.EffectiveOrganization(root, domain.Group{})
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.Equals, org)
	}

	personal, changed, err := task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit}, at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"organization_assignment"})
	got, err := personal.EffectiveOrganization(root, domain.Group{})
	c.Assert(err, qt.IsNil)
	c.Assert(got.IsZero(), qt.IsTrue, qt.Commentf("explicitly personal in a group of an organization"))

	same, changed, err := task.AssignOrganization(domain.Inherited(), at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, task)

	_, _, err = task.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentInherited, ID: other}, at, f.owner)
	c.Assert(fields(err), qt.DeepEquals, []domain.FieldError{
		{Field: "organization_id", Reason: domain.ReasonInvalidValue, Message: "an inherited assignment names no organization"},
	})
	_, _, err = task.AssignOrganization(domain.TaskOrganization{Assignment: "shared"}, at, f.owner)
	c.Assert(fields(err), qt.HasLen, 1)
	_, _, err = task.AssignOrganization(domain.Inherited(), at, domain.PrincipalID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	deleted, _, err := task.Apply(domain.Transition{Action: domain.ActionDelete}, at, f.owner)
	c.Assert(err, qt.IsNil)
	_, _, err = deleted.AssignOrganization(domain.Inherited(), at, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
}

func TestCreateTaskInAGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, sub := p.root, p.sub

	in := newTask(c)
	in.Group, in.Parent, in.SortKey = sub, root, "a1"
	task, err := domain.CreateTask(in)
	c.Assert(err, qt.IsNil)
	c.Assert([...]any{task.GroupID(), task.SortKey(), task.Organization()}, qt.Equals,
		[...]any{sub.ID(), domain.SortKey("a1"), domain.Inherited()})

	in.Group = storedGroup(c, sub, func(r *domain.GroupRecord) { r.DeletedAt = created })
	_, err = domain.CreateTask(in)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	in.Group, in.SortKey = sub, "a0"
	_, err = domain.CreateTask(in)
	c.Assert(err, qt.ErrorMatches, `the sort key "a0" ends in 0`)
}

func TestDeleteGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := places(c)
	root, sub, plain := p.root, p.sub, p.plain
	owner, at := fixed(c).owner, created.Add(time.Hour)

	_, _, err := root.Delete([]domain.Group{sub}, at, owner)
	c.Assert(fields(err), qt.DeepEquals, []domain.FieldError{
		{Field: "id", Reason: domain.ReasonInvalidValue, Message: "the group has subgroups; move or delete them first"},
	})
	deletedSub, changed, err := sub.Delete(nil, at, owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"deleted_at"})
	c.Assert([...]any{deletedSub.Deleted(), deletedSub.Revision()}, qt.Equals, [...]any{true, domain.Revision(2)})

	deletedRoot, _, err := root.Delete([]domain.Group{deletedSub}, at, owner)
	c.Assert(err, qt.IsNil, qt.Commentf("a deleted subgroup does not hold the delete"))
	c.Assert(deletedRoot.Deleted(), qt.IsTrue)

	archived := storedGroup(c, plain, func(r *domain.GroupRecord) { r.ArchivedAt = created })
	_, _, err = archived.Delete(nil, at, owner)
	c.Assert(err, qt.IsNil, qt.Commentf("an archived group can be deleted"))

	_, _, err = deletedRoot.Delete(nil, at, owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
}
