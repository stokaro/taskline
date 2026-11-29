package domain

import (
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// Workspace limits on groups and organizations. A list of either is one
// answer of the local protocol, and these counts keep the longest one well
// inside a frame.
const (
	MaxGroups        = 500
	MaxOrganizations = 500
)

// ReasonTooMany refuses a new entity in a workspace that holds the most of
// its kind that it can.
const ReasonTooMany = "too_many"

// GroupRecord is the full state of a group as plain fields, used to store
// it and to restore it. A zero ParentID, OrganizationID, ArchivedAt or
// DeletedAt means unset.
type GroupRecord struct {
	ID          GroupID
	WorkspaceID WorkspaceID
	Revision    Revision
	// ParentID is the root group of a subgroup, and zero for a root group.
	ParentID GroupID
	Name     string
	// NameKey is the key the name is unique by among the siblings,
	// computed when the name was set ([NameKey]).
	NameKey string
	// SortKey orders the group among the groups with the same parent.
	SortKey SortKey
	// OrganizationID is the group's own organization, the default of its
	// tasks and of its subgroups ([Group.EffectiveOrganization]).
	OrganizationID OrganizationID
	CreatedAt      time.Time
	CreatedBy      PrincipalID
	UpdatedAt      time.Time
	UpdatedBy      PrincipalID
	// ArchivedAt is set while the group is archived, DeletedAt while it
	// is deleted.
	ArchivedAt time.Time
	DeletedAt  time.Time
	// Resume is the group's resume note, set only by [Group.Park].
	Resume ResumeNote
}

// Group is a root group or a subgroup of one (docs/data-model.md §5). The
// hierarchy has two levels: a subgroup's parent is a root group, and a
// subgroup has no subgroups. Names are unique among the non-deleted groups
// with the same parent ([CheckGroupName]). It is a value: methods that
// change it return a new Group.
type Group struct{ r GroupRecord }

// NewGroup is the input of [CreateGroup].
type NewGroup struct {
	ID          GroupID
	WorkspaceID WorkspaceID
	// Parent is the root group the new group goes under, or the zero Group
	// for a new root group.
	Parent         Group
	Name           string
	SortKey        SortKey
	OrganizationID OrganizationID
	At             time.Time
	By             PrincipalID
}

// CreateGroup returns a new group at revision 1 under its parent, with its
// name normalized ([NormalizeName]). The parent must be able to hold it
// ([CheckParent]); every invalid member is reported, joined.
func CreateGroup(in NewGroup) (Group, error) {
	if err := requireNew(in.ID, "group", in.WorkspaceID, in.By); err != nil {
		return Group{}, err
	}
	var parentErr error
	if !in.Parent.IsZero() {
		parentErr = CheckParent(in.ID, in.WorkspaceID, in.Parent, nil)
	}
	name, nameErr := NormalizeName(in.Name)
	if err := JoinInvalid(parentErr, nameErr); err != nil {
		return Group{}, err
	}
	if _, err := ParseSortKey(string(in.SortKey)); err != nil {
		return Group{}, err
	}
	at := Instant(in.At)
	return Group{r: GroupRecord{
		ID: in.ID, WorkspaceID: in.WorkspaceID, Revision: 1, ParentID: in.Parent.ID(), Name: name, NameKey: NameKey(name),
		SortKey: in.SortKey, OrganizationID: in.OrganizationID, CreatedAt: at, CreatedBy: in.By, UpdatedAt: at, UpdatedBy: in.By,
	}}, nil
}

// CheckParent reports whether parent can hold the group id of workspace ws
// as a subgroup: it must be another group of the same workspace, a root
// group, neither deleted nor archived, and the group must have no
// subgroups of its own, the argument subgroups. Deleted subgroups count:
// a deleted subgroup still names the group as its parent, and a group
// under a subgroup would be a third level. Each refusal names the field
// parent_id.
func CheckParent(id GroupID, ws WorkspaceID, parent Group, subgroups []Group) error {
	const field = "parent_id"
	if parent.ID() == id {
		return Invalid(field, ReasonInvalidValue, "a group cannot be its own parent")
	}
	if parent.WorkspaceID() != ws {
		return Invalid(field, ReasonInvalidValue, "the parent group is in another workspace")
	}
	if parent.Deleted() {
		return Invalid(field, ReasonDeleted, "the parent group is deleted")
	}
	if !parent.IsRoot() {
		return Invalid(field, ReasonInvalidValue, "the parent group is a subgroup; groups have two levels at most")
	}
	if parent.Archived() {
		return Invalid(field, ReasonInvalidValue, "the parent group is archived; unarchive it first")
	}
	if slices.ContainsFunc(subgroups, func(s Group) bool { return !s.Deleted() }) {
		return Invalid(field, ReasonInvalidValue, "the group has subgroups, so it cannot become a subgroup")
	}
	if len(subgroups) > 0 {
		return Invalid(field, ReasonInvalidValue, "the group has deleted subgroups, so it cannot become a subgroup")
	}
	return nil
}

// CheckGroupName reports whether the group g, as a command leaves it, can
// have its name among siblings, the groups with the parent it has or will
// have: no non-deleted sibling other than g may have a name that collides
// with it. Two names collide when, at each position, their code points or
// the code points of their stored keys ([Group.NameKey]) are equal. Root
// groups are siblings of each other. Under one set of Unicode tables this
// is equality of the keys; when one key came from older tables, the names
// still collide wherever the tables agree, so ACME and Acme stay apart
// from each other next to a letter the older tables did not map.
func CheckGroupName(g Group, siblings []Group) error {
	for i := range siblings {
		if s := &siblings[i]; s.ID() != g.ID() && !s.Deleted() && sameName(s.Name(), s.NameKey(), g.Name(), g.NameKey()) {
			return Invalid(nameField, ReasonDuplicate, "another group with the same parent has this name")
		}
	}
	return nil
}

// CheckOrganizationName reports whether the organization o, as a command
// leaves it, can have its name in a workspace with the organizations orgs:
// no other one may have a name that collides with it, as for groups
// ([CheckGroupName]).
func CheckOrganizationName(o Organization, orgs []Organization) error {
	for i := range orgs {
		if other := &orgs[i]; other.ID() != o.ID() && sameName(other.Name(), other.NameKey(), o.Name(), o.NameKey()) {
			return Invalid(nameField, ReasonDuplicate, "another organization has this name")
		}
	}
	return nil
}

// RestoreGroup rebuilds a group from a stored record and checks every rule
// that the record alone shows. The name and its key are checked as stored
// text ([checkStoredName]), and the stored key is kept.
func RestoreGroup(r GroupRecord) (Group, error) {
	if err := checkGroupRecord(r); err != nil {
		return Group{}, errx.ClassifyNew("restore group "+r.ID.String()+": "+err.Error(), ErrCorruptRecord)
	}
	r.CreatedAt, r.UpdatedAt = Instant(r.CreatedAt), Instant(r.UpdatedAt)
	r.ArchivedAt, r.DeletedAt = optionalInstant(r.ArchivedAt), optionalInstant(r.DeletedAt)
	r.Resume = r.Resume.restored()
	return Group{r: r}, nil
}

func checkGroupRecord(r GroupRecord) error {
	if err := checkStamps(r.Revision, r.CreatedAt, r.UpdatedAt, r.UpdatedBy); err != nil {
		return err
	}
	if err := requireNew(r.ID, "group", r.WorkspaceID, r.CreatedBy); err != nil {
		return err
	}
	if r.ParentID == r.ID {
		return errors.New("the group is its own parent")
	}
	if err := checkStoredName(r.Name, r.NameKey); err != nil {
		return err
	}
	if err := r.Resume.check(); err != nil {
		return err
	}
	_, err := ParseSortKey(string(r.SortKey))
	return err
}

// ErrDeletedGroup classifies a change to a deleted group. It is a
// validation failure whose field error has the reason [ReasonDeleted].
var ErrDeletedGroup = errx.NewSentinel("deleted group", ErrValidation)

func refuseDeletedGroup() error {
	return errx.Classify(&FieldError{Field: "id", Reason: ReasonDeleted, Message: "the group is deleted"}, ErrDeletedGroup)
}

// change returns next as the next revision of g, changed at the given time
// by the given principal, with the wire names of the fields that changed;
// when none changed it returns g as it is. A deleted group refuses every
// change.
func (g Group) change(next Group, at time.Time, by PrincipalID) (Group, []string, error) {
	if by.IsZero() {
		return Group{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if g.Deleted() {
		return Group{}, nil, refuseDeletedGroup()
	}
	changed := g.ChangedFields(next)
	if len(changed) == 0 {
		return g, nil, nil
	}
	next.r.Revision = g.r.Revision + 1
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, changed, nil
}

// GroupPatch is an edit of the fields of a group that a person names:
// [Group.Update]. The parent and the order change through [Group.Move].
type GroupPatch struct {
	// Name cannot be cleared.
	Name Patch[string]
	// Organization sets the group's own organization, or clears it.
	Organization Patch[OrganizationID]
}

// Update returns the group with the fields of the patch set or cleared,
// the name normalized ([NormalizeNamePatch]), and the wire names of the fields
// that changed. An invalid name changes nothing. The name key is computed
// again only for a name that differs from the one the group has. A patch
// that changes nothing returns the group as it is with no fields. The caller checks a
// new name against the siblings ([CheckGroupName]) and that a new
// organization exists. The tasks and subgroups that inherit the
// organization follow it ([Group.EffectiveOrganization]); no confirmation
// is asked.
func (g Group) Update(p GroupPatch, at time.Time, by PrincipalID) (Group, []string, error) {
	// A deleted group refuses the edit before its fields are checked, as a
	// deleted task does.
	if g.Deleted() {
		return Group{}, nil, refuseDeletedGroup()
	}
	next := g
	name, err := NormalizeNamePatch(p.Name)
	if err != nil {
		return Group{}, nil, err
	}
	if v, ok := name.Value(); ok && v != g.r.Name {
		next.r.Name, next.r.NameKey = v, NameKey(v)
	}
	if p.Organization.Cleared() {
		next.r.OrganizationID = OrganizationID{}
	}
	if v, ok := p.Organization.Value(); ok {
		next.r.OrganizationID = v
	}
	return g.change(next, at, by)
}

// Move returns the group under parent, or as a root group when parent is
// the zero Group, at the sort key among its new siblings, and the fields
// that changed. A new parent must be able to hold the group
// ([CheckParent]); the argument subgroups holds the group's subgroups,
// deleted ones included. A move under the parent the group already has only reorders
// it, as [Group.Reorder] does, even under an archived parent.
func (g Group) Move(parent Group, subgroups []Group, key SortKey, at time.Time, by PrincipalID) (Group, []string, error) {
	if g.Deleted() {
		return Group{}, nil, refuseDeletedGroup()
	}
	if !parent.IsZero() && parent.ID() != g.r.ParentID {
		if err := CheckParent(g.r.ID, g.r.WorkspaceID, parent, subgroups); err != nil {
			return Group{}, nil, err
		}
	}
	next, err := g.withKey(key)
	if err != nil {
		return Group{}, nil, err
	}
	next.r.ParentID = parent.ID()
	return g.change(next, at, by)
}

// Reorder returns the group at a new sort key among the siblings it has,
// and the fields that changed.
func (g Group) Reorder(key SortKey, at time.Time, by PrincipalID) (Group, []string, error) {
	next, err := g.withKey(key)
	if err != nil {
		return Group{}, nil, err
	}
	return g.change(next, at, by)
}

func (g Group) withKey(key SortKey) (Group, error) {
	if _, err := ParseSortKey(string(key)); err != nil {
		return Group{}, err
	}
	g.r.SortKey = key
	return g, nil
}

// Archive returns the group archived at the given time, and the fields
// that changed: none when it already is. Archiving hides the group, and
// the subgroups of a root group, from ordinary navigation and leaves its
// tasks as they are.
func (g Group) Archive(at time.Time, by PrincipalID) (Group, []string, error) {
	next := g
	if !g.Archived() {
		next.r.ArchivedAt = Instant(at)
	}
	return g.change(next, at, by)
}

// Unarchive returns the group unarchived, and the fields that changed:
// none when it is not archived.
func (g Group) Unarchive(at time.Time, by PrincipalID) (Group, []string, error) {
	next := g
	next.r.ArchivedAt = time.Time{}
	return g.change(next, at, by)
}

// Delete returns the group deleted at the given time, and the fields that
// changed (docs/data-model.md §5). The argument subgroups holds the
// group's subgroups, deleted ones included: a group with a subgroup that
// is not deleted refuses, since its subgroups must be moved or deleted
// first. The caller moves every task of the group to another group or to
// Inbox before it stores the deleted group; a deleted group takes no task
// and refuses every change ([ErrDeletedGroup]).
func (g Group) Delete(subgroups []Group, at time.Time, by PrincipalID) (Group, []string, error) {
	if g.Deleted() {
		return Group{}, nil, refuseDeletedGroup()
	}
	if slices.ContainsFunc(subgroups, func(s Group) bool { return !s.Deleted() }) {
		return Group{}, nil, Invalid("id", ReasonInvalidValue, "the group has subgroups; move or delete them first")
	}
	next := g
	next.r.DeletedAt = Instant(at)
	return g.change(next, at, by)
}

// EffectiveOrganization returns the organization of the tasks in g: its
// own, else its parent's, else none, the zero ID, which means personal
// (docs/data-model.md §5). The argument parent is the group's parent;
// it is not consulted for a root group or for a group with an
// organization of its own, and one that is not g's parent is an error.
func (g Group) EffectiveOrganization(parent Group) (OrganizationID, error) {
	if !g.r.OrganizationID.IsZero() || g.IsRoot() {
		return g.r.OrganizationID, nil
	}
	if parent.ID() != g.r.ParentID {
		return OrganizationID{}, errors.New("the group " + g.r.ID.String() + " has the parent " + g.r.ParentID.String() +
			", not " + strconv.Quote(parent.ID().String()))
	}
	return parent.r.OrganizationID, nil
}

// ChangedFields returns the wire names of the fields whose values differ
// between g and next, in a fixed order. The identity, the revision and the
// stamps are left out; compared with the zero Group, a new group gives the
// fields it sets.
func (g Group) ChangedFields(next Group) []string {
	a, b := g.r, next.r
	fields := [...]struct {
		name    string
		changed bool
	}{
		{nameField, a.Name != b.Name},
		{"parent_id", a.ParentID != b.ParentID},
		{"sort_key", a.SortKey != b.SortKey},
		{"organization_id", a.OrganizationID != b.OrganizationID},
		{"archived_at", !a.ArchivedAt.Equal(b.ArchivedAt)},
		{"deleted_at", !a.DeletedAt.Equal(b.DeletedAt)},
		{FieldResumeNote, a.Resume.Text != b.Resume.Text},
		{FieldResumeUpdatedAt, !a.Resume.UpdatedAt.Equal(b.Resume.UpdatedAt)},
	}
	var out []string
	for _, f := range fields {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

// Record returns the group's state as plain fields.
func (g Group) Record() GroupRecord { return g.r }

// IsZero reports whether g is the zero Group, which stands for no group.
func (g Group) IsZero() bool { return g.r.ID.IsZero() }

// ID returns the group's identifier.
func (g Group) ID() GroupID { return g.r.ID }

// WorkspaceID returns the workspace the group belongs to.
func (g Group) WorkspaceID() WorkspaceID { return g.r.WorkspaceID }

// ParentID returns the group's root group, or zero for a root group.
func (g Group) ParentID() GroupID { return g.r.ParentID }

// IsRoot reports whether g is a root group.
func (g Group) IsRoot() bool { return g.r.ParentID.IsZero() }

// Revision returns the group's current revision.
func (g Group) Revision() Revision { return g.r.Revision }

// Name returns the group's name.
func (g Group) Name() string { return g.r.Name }

// NameKey returns the key its name is unique by: the stored one, or for a
// new name the one [NameKey] computed.
func (g Group) NameKey() string { return g.r.NameKey }

// SortKey returns the key that orders the group among its siblings.
func (g Group) SortKey() SortKey { return g.r.SortKey }

// OrganizationID returns the group's own organization, or zero for none.
func (g Group) OrganizationID() OrganizationID { return g.r.OrganizationID }

// Archived reports whether the group is archived.
func (g Group) Archived() bool { return !g.r.ArchivedAt.IsZero() }

// Deleted reports whether the group is deleted.
func (g Group) Deleted() bool { return !g.r.DeletedAt.IsZero() }

// sameName reports whether two names collide: at each position the code
// points are equal or their stored keys are. A key has as many code points
// as its name (simple lowercase maps one to one), so the positions line
// up. Two keys from the same tables collide exactly when they are equal; a
// key from older tables still collides wherever the tables agree, so a
// case variant elsewhere in the name is caught.
func sameName(a, aKey, b, bKey string) bool {
	if aKey == bKey || a == b {
		return true
	}
	an, ak, bn, bk := []rune(a), []rune(aKey), []rune(b), []rune(bKey)
	if len(an) != len(bn) || len(ak) != len(an) || len(bk) != len(bn) {
		return false
	}
	for i := range an {
		if an[i] != bn[i] && ak[i] != bk[i] {
			return false
		}
	}
	return true
}
