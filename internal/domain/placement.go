package domain

import (
	"errors"
	"strconv"
	"time"
)

// OrganizationAssignment says where the organization of a task's typed
// content comes from (docs/data-model.md §4).
type OrganizationAssignment string

// Organization assignments; [AssignmentInherited] is the default.
const (
	// AssignmentInherited gives the task the effective organization of
	// its group, or none (personal) in Inbox, and follows the group
	// through moves and organization changes.
	AssignmentInherited OrganizationAssignment = "inherited"
	// AssignmentExplicit gives the task an organization of its own, or
	// makes it explicitly personal, whatever group it is in.
	AssignmentExplicit OrganizationAssignment = "explicit"
)

// OrganizationAssignments returns every assignment, the default first.
func OrganizationAssignments() []OrganizationAssignment {
	return []OrganizationAssignment{AssignmentInherited, AssignmentExplicit}
}

// Valid reports whether a is one of the defined assignments.
func (a OrganizationAssignment) Valid() bool {
	return a == AssignmentInherited || a == AssignmentExplicit
}

// TaskOrganization is the organization assignment of a task.
type TaskOrganization struct {
	Assignment OrganizationAssignment
	// ID is the explicit organization. It is zero for an inherited task,
	// and zero for an explicit one means explicitly personal.
	ID OrganizationID
}

// Inherited is the default assignment: the organization of the task's
// group.
func Inherited() TaskOrganization { return TaskOrganization{Assignment: AssignmentInherited} }

// Check reports an assignment no task can have: an unknown assignment,
// or an inherited one that names an organization.
func (o TaskOrganization) Check() error {
	if !o.Assignment.Valid() {
		return Invalid("organization_assignment", ReasonInvalidValue,
			"the organization assignment must be inherited or explicit, not "+strconv.Quote(string(o.Assignment)))
	}
	if o.Assignment == AssignmentInherited && !o.ID.IsZero() {
		return Invalid("organization_id", ReasonInvalidValue, "an inherited assignment names no organization")
	}
	return nil
}

// checkPlace reports a stored record whose place or organization no
// task can have. The key is checked unless it is empty, which only a
// receipt result stored before tasks had a manual order holds; the
// store's own constraint keeps every stored task placed.
func checkPlace(r TaskRecord) error {
	if r.SortKey != "" {
		if _, err := ParseSortKey(string(r.SortKey)); err != nil {
			return err
		}
	}
	return r.Organization.Check()
}

// CheckTaskGroup reports whether group can take a task that is not in it
// yet, as a new task or one moved there (docs/data-model.md §5). The zero
// Group is Inbox, which takes every task. A deleted group, an archived
// one and a subgroup of an archived root group take none; parent is the
// group's root group when the group is a subgroup. The field names the
// member of the request that named the group.
func CheckTaskGroup(field string, group, parent Group) error {
	if group.IsZero() {
		return nil
	}
	if group.Deleted() {
		return Invalid(field, ReasonDeleted, "the group is deleted")
	}
	if group.Archived() {
		return Invalid(field, ReasonInvalidValue, "the group is archived; unarchive it first")
	}
	if group.IsRoot() {
		return nil
	}
	if parent.ID() != group.ParentID() {
		return errors.New("the group " + group.ID().String() + " has the parent " + group.ParentID().String() +
			", not " + strconv.Quote(parent.ID().String()))
	}
	if parent.Archived() {
		return Invalid(field, ReasonInvalidValue, "the group's root group is archived; unarchive it first")
	}
	return nil
}

// GroupID returns the task's group; the zero ID means Inbox.
func (t Task) GroupID() GroupID { return t.r.GroupID }

// SortKey returns the task's place in the manual order of its group or
// of Inbox. It is empty only for a task restored from a receipt result
// that an earlier build stored.
func (t Task) SortKey() SortKey { return t.r.SortKey }

// Organization returns the task's organization assignment.
func (t Task) Organization() TaskOrganization { return t.r.Organization }

// EffectiveOrganization returns the organization of the task's typed
// content (docs/data-model.md §4, §5): the explicit one, which may be
// none, or for an inherited task the effective organization of its group
// ([Group.EffectiveOrganization]), or none in Inbox. The zero ID means
// personal. The arguments are the task's group and that group's parent:
// the zero Group for a task in Inbox, and the zero Group as the parent of
// a root group. Groups that are not the task's are an error. It is
// computed when the task is read and is not part of its revision.
func (t Task) EffectiveOrganization(group, parent Group) (OrganizationID, error) {
	if group.ID() != t.r.GroupID {
		return OrganizationID{}, errors.New("the task " + t.r.ID.String() + " is in the group " +
			strconv.Quote(t.r.GroupID.String()) + ", not " + strconv.Quote(group.ID().String()))
	}
	if t.r.Organization.Assignment == AssignmentExplicit {
		return t.r.Organization.ID, nil
	}
	if group.IsZero() {
		return OrganizationID{}, nil
	}
	return group.EffectiveOrganization(parent)
}

// Move returns the task in group at the sort key among the tasks there,
// and the fields that changed: the group and the key. The zero Group is
// Inbox. A group the task is not in yet must take it ([CheckTaskGroup]);
// a move inside the group the task is in only reorders it, even in an
// archived group. A move keeps everything else, the explicit organization
// included; an inherited one follows the new group. A deleted task
// refuses every move ([ErrDeleted]). The caller computes the key among
// the tasks of the group ([OrderKey]).
func (t Task) Move(group, parent Group, key SortKey, at time.Time, by PrincipalID) (Task, []string, error) {
	if err := t.CheckChange(); err != nil {
		return Task{}, nil, err
	}
	return t.Place(group, parent, key, at, by)
}

// Place is [Task.Move] for the core's own moves, which reach deleted
// tasks too: the tasks of a deleted group, which all move before the
// group is marked deleted so that a restore never lands in it
// (docs/data-model.md §5), and the respread of the keys of a list whose
// keys ran out.
func (t Task) Place(group, parent Group, key SortKey, at time.Time, by PrincipalID) (Task, []string, error) {
	if by.IsZero() {
		return Task{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if !group.IsZero() && group.WorkspaceID() != t.r.WorkspaceID {
		return Task{}, nil, errors.New("the group " + group.ID().String() + " is in another workspace")
	}
	if group.ID() != t.r.GroupID {
		if err := CheckTaskGroup("group_id", group, parent); err != nil {
			return Task{}, nil, err
		}
	}
	if _, err := ParseSortKey(string(key)); err != nil {
		return Task{}, nil, err
	}
	next := t
	next.r.GroupID, next.r.SortKey = group.ID(), key
	return t.changed(next, at, by)
}

// AssignOrganization returns the task with the organization assignment
// set, and the fields that changed. It applies at once: no client needs
// an approval for it (docs/security-and-policy.md, rule 6). An explicit
// assignment with the zero ID makes the task explicitly personal, and
// [Inherited] resets it to the organization of its group. The caller
// checks that an explicit organization exists in the workspace. A
// deleted task refuses it ([ErrDeleted]).
func (t Task) AssignOrganization(o TaskOrganization, at time.Time, by PrincipalID) (Task, []string, error) {
	if err := t.CheckChange(); err != nil {
		return Task{}, nil, err
	}
	if err := o.Check(); err != nil {
		return Task{}, nil, err
	}
	if by.IsZero() {
		return Task{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	next := t
	next.r.Organization = o
	return t.changed(next, at, by)
}

// CheckChange reports whether the task can change at all: a deleted task
// refuses every change but delete and restore ([ErrDeleted]). A command
// checks it before the rest of its request, so a change of a deleted
// task reports that first, as [Task.Update] does.
func (t Task) CheckChange() error {
	if t.Deleted() {
		return refuseDeleted()
	}
	return nil
}

// changed returns next as the next revision of t, changed at the given
// time by the given principal, with the wire names of the fields that
// changed; when none changed it returns t as it is.
func (t Task) changed(next Task, at time.Time, by PrincipalID) (Task, []string, error) {
	changed := t.ChangedFields(next)
	if len(changed) == 0 {
		return t, nil, nil
	}
	next.r.Revision++
	next.r.UpdatedAt = Instant(at)
	next.r.UpdatedBy = by
	return next, changed, nil
}
