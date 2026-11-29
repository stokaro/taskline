package application_test

import (
	"context"
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) groupID() domain.GroupID {
	e.c.Helper()
	id, err := domain.GroupIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func groupOf(c *qt.C, res application.MutationResult) application.GroupEntity {
	c.Helper()
	g, ok := res.Entity.(application.GroupEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return g
}

// newGroup creates a group as the owner; cmd needs only its own members,
// the workspace, the key and the ID are filled in.
func (e *env) newGroup(cmd application.CreateGroup) application.GroupEntity {
	e.c.Helper()
	res, err := e.addGroup(cmd)
	e.c.Assert(err, qt.IsNil)
	return groupOf(e.c, res)
}

func (e *env) addGroup(cmd application.CreateGroup) (application.MutationResult, error) {
	e.c.Helper()
	cmd.Workspace, cmd.Key = e.ws, e.key()
	if cmd.ID.IsZero() {
		cmd.ID = e.groupID()
	}
	return e.svc.CreateGroup(e.c.Context(), e.actor, cmd)
}

func (e *env) root(name string) domain.Group {
	e.c.Helper()
	return e.newGroup(application.CreateGroup{Name: name}).Group
}

func (e *env) sub(parent domain.Group, name string) domain.Group {
	e.c.Helper()
	return e.newGroup(application.CreateGroup{Name: name, Parent: parent.ID()}).Group
}

// stored returns the group as the store holds it now.
func (e *env) stored(id domain.GroupID) domain.Group {
	e.c.Helper()
	g, ok := e.store.snapshot().groups[id]
	e.c.Assert(ok, qt.IsTrue)
	return g
}

// put stores g after edit changed its record, as another writer could.
func (e *env) put(g domain.Group, edit func(*domain.GroupRecord)) domain.Group {
	e.c.Helper()
	r := g.Record()
	edit(&r)
	out, err := domain.RestoreGroup(r)
	e.c.Assert(err, qt.IsNil)
	e.store.putGroup(out)
	return out
}

// names lists the groups by name, a subgroup as parent/name.
func names(groups []application.GroupEntity) []string {
	byID := map[domain.GroupID]string{}
	var out []string
	for i := range groups {
		g := &groups[i]
		name := g.Group.Name()
		if p, ok := byID[g.Group.ParentID()]; ok {
			name = p + "/" + name
		}
		byID[g.Group.ID()] = name
		out = append(out, name)
	}
	return out
}

func (e *env) list(includeArchived bool) []application.GroupEntity {
	e.c.Helper()
	groups, err := e.svc.ListGroups(e.c.Context(), e.actor, application.ListGroups{Workspace: e.ws, IncludeArchived: includeArchived})
	e.c.Assert(err, qt.IsNil)
	return groups
}

// fieldsOf lists the field errors that err joins as field/reason.
func fieldsOf(c *qt.C, err error) []string {
	c.Helper()
	if joined, ok := errors.AsType[interface {
		error
		Unwrap() []error
	}](err); ok {
		var out []string
		for _, e := range joined.Unwrap() {
			out = append(out, fieldsOf(c, e)...)
		}
		return out
	}
	fe, ok := errors.AsType[*domain.FieldError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v is no field error", err))
	return []string{fe.Field + "/" + fe.Reason}
}

func TestCreateGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	acme := e.createOrg("Acme")
	id := e.groupID()
	cmd := application.CreateGroup{Workspace: e.ws, Key: e.key(), ID: id, Name: " Work ", Organization: acme.ID()}
	res, err := e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "groups.create")
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "group", ID: id.String(), Revision: 1}})
	work := groupOf(c, res)
	c.Assert(work.Organization, qt.Equals, acme.ID())
	c.Assert(work.Group.Name(), qt.Equals, "Work")
	c.Assert(work.Group.SortKey(), qt.Equals, domain.SortKey("V"))
	c.Assert(work.Group.IsRoot(), qt.IsTrue)
	c.Assert(e.stored(id), qt.Equals, work.Group)
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: "group", ID: id.String(), Before: 0, After: 1, Fields: []string{"name", "sort_key", "organization_id"}},
	})
	changes := e.store.snapshot().changes
	c.Assert(changes[len(changes)-1].Kind, qt.Equals, "group")
	c.Assert(changes[len(changes)-1].ID, qt.Equals, id.String())

	sub := e.newGroup(application.CreateGroup{Name: "Clients", Parent: id})
	c.Assert(sub.Group.ParentID(), qt.Equals, id)
	c.Assert(sub.Organization, qt.Equals, acme.ID(), qt.Commentf("a subgroup inherits its parent's organization"))
	c.Assert(sub.Group.OrganizationID().IsZero(), qt.IsTrue)
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"name", "parent_id", "sort_key"})

	again, err := e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(groupOf(c, again), qt.Equals, work, qt.Commentf("a replay returns the group with its organization then"))
	cmd.Name = "Other"
	_, err = e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	cmd.Name, cmd.After = "Work", domain.Clear[domain.GroupID]()
	_, err = e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("the placement is part of the request"))
}

func TestCreateGroupPlacesItAmongItsSiblings(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	first := e.root("First")
	last := e.root("Last")
	c.Assert(last.SortKey(), qt.Equals, domain.SortKey("k"), qt.Commentf("an absent after_id places the group last"))
	top := e.newGroup(application.CreateGroup{Name: "Top", After: domain.Clear[domain.GroupID]()}).Group
	c.Assert(top.SortKey(), qt.Equals, domain.SortKey("F"), qt.Commentf("a null after_id places the group first"))
	middle := e.newGroup(application.CreateGroup{Name: "Middle", After: domain.Set(first.ID())}).Group
	c.Assert(first.SortKey() < middle.SortKey() && middle.SortKey() < last.SortKey(), qt.IsTrue)
	end := e.newGroup(application.CreateGroup{Name: "End", After: domain.Set(last.ID())}).Group
	c.Assert(last.SortKey() < end.SortKey(), qt.IsTrue)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Top", "First", "Middle", "Last", "End"})

	in := e.sub(first, "In")
	_, err := e.addGroup(application.CreateGroup{Name: "Elsewhere", After: domain.Set(in.ID())})
	c.Assert(err, qt.ErrorMatches, "after_id: the group to place after is not under the same parent")
	id := e.groupID()
	_, err = e.addGroup(application.CreateGroup{ID: id, Name: "Self", After: domain.Set(id)})
	c.Assert(err, qt.ErrorMatches, "after_id: a group cannot be placed after itself")
	second := e.newGroup(application.CreateGroup{Name: "In 2", Parent: first.ID(), After: domain.Clear[domain.GroupID]()}).Group
	c.Assert(names(e.list(false))[1:4], qt.DeepEquals, []string{"First", "First/In 2", "First/In"})
	c.Assert(second.SortKey() < in.SortKey(), qt.IsTrue)
}

// TestCreateGroupReportsEveryInvalidMember names a missing parent, a
// missing organization, a placement after a stranger and an invalid name
// in one request.
func TestCreateGroupReportsEveryInvalidMember(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	before := e.store.snapshot()
	_, err := e.addGroup(application.CreateGroup{
		Name: "\u200b", Parent: e.groupID(), Organization: e.orgID(), After: domain.Set(e.groupID()),
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{
		"parent_id/invalid_value", "organization_id/invalid_value", "after_id/invalid_value", "name/required",
	})
	c.Assert(err, qt.ErrorMatches, `(?s)parent_id: the workspace has no group with this ID.*`+
		`organization_id: the workspace has no organization with this ID.*`)
	after := e.store.snapshot()
	c.Assert(after.groups, qt.HasLen, len(before.groups))
	c.Assert(after.receipts, qt.HasLen, len(before.receipts))

	// With the other members valid, the name alone is reported.
	_, err = e.addGroup(application.CreateGroup{Name: "a\nb"})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"name/invalid_text"})
}

func TestCreateGroupRefusesAParentThatCannotHoldIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	work := e.root("Work")
	sub := e.sub(work, "Clients")
	archived := e.root("Old")
	_, err := e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: archived.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	gone := e.put(e.root("Gone"), func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })

	_, err = e.addGroup(application.CreateGroup{Name: "Deep", Parent: sub.ID()})
	c.Assert(err, qt.ErrorMatches, "parent_id: the parent group is a subgroup; groups have two levels at most")
	_, err = e.addGroup(application.CreateGroup{Name: "New", Parent: archived.ID()})
	c.Assert(err, qt.ErrorMatches, "parent_id: the parent group is archived; unarchive it first")
	_, err = e.addGroup(application.CreateGroup{Name: "New", Parent: gone.ID()})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"parent_id/deleted"})

	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err = e.svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{Workspace: other, Key: e.key(), Name: "X", Parent: work.ID()})
	c.Assert(err, qt.ErrorMatches, "parent_id: the workspace has no group with this ID",
		qt.Commentf("a group of another workspace does not exist here"))
	_, err = e.svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{
		Workspace: other, Key: e.key(), Name: "X", Organization: e.createOrg("Acme").ID(),
	})
	c.Assert(err, qt.ErrorMatches, "organization_id: the workspace has no organization with this ID")
}

func TestGroupNamesAreUniqueAmongSiblings(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	tree := e.root("Ёлка")
	e.sub(tree, "Ёлка")
	e.root("Dvořák")
	e.root("Dvořák")
	gone := e.put(e.root("Old"), func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })
	e.root("old")
	c.Assert(e.stored(gone.ID()).Deleted(), qt.IsTrue)

	_, err := e.addGroup(application.CreateGroup{Name: "ёлка"})
	c.Assert(err, qt.ErrorMatches, "name: another group with the same parent has this name")
	_, err = e.addGroup(application.CreateGroup{Name: "ЁЛКА", Parent: tree.ID()})
	c.Assert(err, qt.ErrorMatches, "name: another group with the same parent has this name")
}

func TestCreateGroupRefusesATakenID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	work := e.root("Work")
	_, err := e.addGroup(application.CreateGroup{ID: work.ID(), Name: "Home"})
	c.Assert(err, qt.ErrorMatches, "id: the group ID is already in use")

	_, err = e.svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{Key: e.key(), Name: "x"})
	c.Assert(err, qt.ErrorMatches, "workspace_id: .*")
	res, err := e.svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{Workspace: e.ws, Key: e.key(), Name: "Generated"})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Group.ID().IsZero(), qt.IsFalse)
	boom := errors.New("entropy exhausted")
	svc := application.New(application.Config{Store: e.store, Clock: e.clock, IDs: failingIDs{boom}, Lineage: lineage})
	_, err = svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{Workspace: e.ws, Key: e.key(), Name: "x"})
	c.Assert(err, qt.ErrorMatches, "generate a group ID: entropy exhausted")
}

func TestGroupsPerWorkspaceAreCapped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	template := e.root("template")
	keys := domain.SpreadKeys(domain.MaxGroups)
	for i := range domain.MaxGroups - 2 {
		e.put(template, func(r *domain.GroupRecord) {
			r.ID, r.Name, r.SortKey = e.groupID(), "g"+string(keys[i]), keys[i]
			r.NameKey = domain.NameKey(r.Name)
		})
	}
	gone := e.put(template, func(r *domain.GroupRecord) {
		r.ID, r.Name, r.NameKey, r.DeletedAt = e.groupID(), "gone", "gone", r.CreatedAt
	})
	c.Assert(gone.Deleted(), qt.IsTrue)
	e.root("the last one")
	_, err := e.addGroup(application.CreateGroup{Name: "one more"})
	c.Assert(err, qt.ErrorMatches, "workspace_id: the workspace has 500 groups, the most it can hold",
		qt.Commentf("a deleted group does not count"))
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"workspace_id/too_many"})
}

// TestCreateGroupRespreadsAFullGap places a group between two siblings
// that leave no key between them, so the siblings get new keys: each one
// whose key changes gets a revision, an audit entry and a change record.
func TestCreateGroupRespreadsAFullGap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	// Equal keys, as another writer could leave, leave no gap.
	a := e.put(e.root("A"), func(r *domain.GroupRecord) { r.SortKey = "F" })
	b := e.put(e.root("B"), func(r *domain.GroupRecord) { r.SortKey = "F" })
	low, high := a, b
	if b.ID().String() < a.ID().String() {
		low, high = b, a
	}
	seen := len(e.store.snapshot().changes)
	res, err := e.addGroup(application.CreateGroup{Name: "Between", After: domain.Set(low.ID())})
	c.Assert(err, qt.IsNil)
	spread := domain.SpreadKeys(3)
	created := groupOf(c, res).Group
	c.Assert(created.SortKey(), qt.Equals, spread[1])
	c.Assert(e.stored(low.ID()), qt.Equals, low, qt.Commentf("a sibling whose key the respread keeps is not written"))
	moved := e.stored(high.ID())
	c.Assert(moved.SortKey(), qt.Equals, spread[2])
	c.Assert(moved.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{
		{Kind: "group", ID: created.ID().String(), Revision: 1},
		{Kind: "group", ID: high.ID().String(), Revision: 2},
	})
	c.Assert(e.lastAudit().Affected[1], qt.DeepEquals,
		application.AuditEntry{Kind: "group", ID: high.ID().String(), Before: 1, After: 2, Fields: []string{"sort_key"}})
	c.Assert(e.changesSince(seen), qt.HasLen, 2)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{low.Name(), "Between", high.Name()})
}

func TestUpdateGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	acme := e.createOrg("Acme")
	globex := e.createOrg("Globex")
	work := e.root("Work")
	inherits := e.sub(work, "Clients")
	own := e.newGroup(application.CreateGroup{Name: "Partner", Parent: work.ID(), Organization: globex.ID()}).Group
	e.root("Home")

	update := func(g domain.Group, p domain.GroupPatch) (application.MutationResult, error) {
		return e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
			Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(), Patch: p,
		})
	}

	// The organization of a root reaches every subgroup without one of
	// its own: each gets a derived change record at its revision.
	seen := len(e.store.snapshot().changes)
	res, err := update(work, domain.GroupPatch{Organization: domain.Set(acme.ID())})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Organization, qt.Equals, acme.ID())
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{
		{Kind: "group", ID: work.ID().String(), Before: 1, After: 2, Fields: []string{"organization_id"}},
	})
	c.Assert(e.changesSince(seen), qt.CmpEquals(cmpDomain), []application.ChangeRecord{
		{
			Workspace: e.ws, Seq: res.CommitSeq, Kind: "group", ID: work.ID().String(), Revision: 2, Op: application.ChangeChanged,
			CommittedAt: e.stored(work.ID()).Record().UpdatedAt,
		},
		{
			Workspace: e.ws, Seq: res.CommitSeq, Ordinal: 1, Kind: "group", ID: inherits.ID().String(), Revision: 1,
			Op: application.ChangeDerived, CommittedAt: e.stored(work.ID()).Record().UpdatedAt,
		},
	})
	byName := map[string]application.GroupEntity{}
	for _, g := range e.list(false) {
		byName[g.Group.Name()] = g
	}
	c.Assert(byName["Clients"].Organization, qt.Equals, acme.ID())
	c.Assert(byName["Partner"].Organization, qt.Equals, globex.ID())
	c.Assert(byName["Home"].Organization.IsZero(), qt.IsTrue)

	// A rename keeps the organization and derives nothing.
	seen = len(e.store.snapshot().changes)
	res, err = update(work, domain.GroupPatch{Name: domain.Set(" Job ")})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Group.Name(), qt.Equals, "Job")
	c.Assert(e.changesSince(seen), qt.HasLen, 1)

	// A subgroup's own organization derives nothing.
	seen = len(e.store.snapshot().changes)
	res, err = update(inherits, domain.GroupPatch{Organization: domain.Set(globex.ID())})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Organization, qt.Equals, globex.ID())
	c.Assert(e.changesSince(seen), qt.HasLen, 1)
	res, err = update(inherits, domain.GroupPatch{Organization: domain.Clear[domain.OrganizationID]()})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Organization, qt.Equals, acme.ID(), qt.Commentf("clearing its own inherits again"))

	// Clearing the root's makes the inheriting subgroups personal.
	seen = len(e.store.snapshot().changes)
	_, err = update(work, domain.GroupPatch{Organization: domain.Clear[domain.OrganizationID]()})
	c.Assert(err, qt.IsNil)
	changes := e.changesSince(seen)
	c.Assert(changes, qt.HasLen, 2)
	c.Assert(changes[1].Op, qt.Equals, application.ChangeDerived)
	c.Assert(changes[1].ID, qt.Equals, inherits.ID().String())

	// The same values change nothing.
	seen = len(e.store.snapshot().changes)
	res, err = update(work, domain.GroupPatch{Name: domain.Set("Job"), Organization: domain.Clear[domain.OrganizationID]()})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.changesSince(seen), qt.HasLen, 0)

	_, err = update(own, domain.GroupPatch{Name: domain.Set("clients")})
	c.Assert(err, qt.ErrorMatches, "name: another group with the same parent has this name")
	_, err = update(own, domain.GroupPatch{Name: domain.Set("PARTNER")})
	c.Assert(err, qt.IsNil, qt.Commentf("a group does not collide with itself"))
	_, err = update(own, domain.GroupPatch{Name: domain.Set("Home")})
	c.Assert(err, qt.IsNil, qt.Commentf("a root is no sibling of a subgroup"))
}

func TestUpdateGroupRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	work := e.root("Work")
	missing := domain.Set(e.orgID())
	update := func(id domain.GroupID, rev domain.Revision, p domain.GroupPatch) error {
		_, err := e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
			Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: rev, Patch: p,
		})
		return err
	}
	err := update(work.ID(), 1, domain.GroupPatch{Name: domain.Set("a\u2029b"), Organization: missing})
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"name/invalid_text", "organization_id/invalid_value"})
	err = update(work.ID(), 1, domain.GroupPatch{Name: domain.Clear[string]()})
	c.Assert(err, qt.ErrorMatches, "name: the name cannot be cleared")

	err = update(work.ID(), 2, domain.GroupPatch{Name: domain.Set("Job")})
	rc, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(rc.Current, qt.Equals, application.Entity(application.GroupEntity{Group: work}))
	c.Assert(err, qt.ErrorMatches, "expected revision 2, but the group is at revision 1")

	err = update(e.groupID(), 1, domain.GroupPatch{Name: domain.Set("Job")})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	gone := e.put(e.root("Gone"), func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })
	err = update(gone.ID(), 1, domain.GroupPatch{Name: domain.Set("Job"), Organization: missing})
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"id/deleted"}, qt.Commentf("a deleted group refuses before the patch is checked"))

	for field, cmd := range map[string]application.UpdateGroup{
		"workspace_id":      {Key: e.key(), ID: work.ID(), ExpectedRevision: 1},
		"idempotency_key":   {Workspace: e.ws, ID: work.ID(), ExpectedRevision: 1},
		"id":                {Workspace: e.ws, Key: e.key(), ExpectedRevision: 1},
		"expected_revision": {Workspace: e.ws, Key: e.key(), ID: work.ID()},
	} {
		_, err := e.svc.UpdateGroup(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorMatches, field+": .*")
	}
}

// TestAConflictCarriesTheEffectiveOrganization reads the parent of a
// subgroup whose change conflicts, so the group in the error has the
// organization it inherits.
func TestAConflictCarriesTheEffectiveOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	sub := e.sub(work, "Clients")
	_, err := e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: sub.ID(), ExpectedRevision: 7,
	})
	rc, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(rc.Current, qt.Equals, application.Entity(application.GroupEntity{Group: sub, Organization: acme.ID()}))

	boom := errors.New("disk on fire")
	e.store.lookup = boom
	_, err = e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: sub.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, boom)
}

// TestAMissingParentIsCorrupt reads a subgroup whose parent the store
// does not have, which the foreign key rules out: the record is corrupt,
// not a group the request named wrongly.
func TestAMissingParentIsCorrupt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	sub := e.put(e.root("Orphan"), func(r *domain.GroupRecord) { r.ParentID = e.groupID() })
	_, err := e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: sub.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.Not(qt.ErrorIs), application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, `(?s).*the group `+sub.ID().String()+` has the parent [0-9a-f-]+, which the workspace does not have`)
}

// TestAMoveToItsOwnPlaceKeepsItsKey moves a group whose neighbors changed
// since it was placed to the place it has. The key it would get there now
// differs from the one it has, so only keeping the key makes the move
// unchanged.
func TestAMoveToItsOwnPlaceKeepsItsKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	a := e.root("A")
	_ = e.root("B")
	g := e.newGroup(application.CreateGroup{Name: "G", After: domain.Set(a.ID())}).Group
	_ = e.newGroup(application.CreateGroup{Name: "C", After: domain.Set(g.ID())}).Group
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"A", "G", "C", "B"})
	res, err := e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(), After: domain.Set(a.ID()),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.stored(g.ID()).SortKey(), qt.Equals, g.SortKey())
}

func TestMoveGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	home := e.root("Home")
	clients := e.sub(work, "Clients")
	move := func(g domain.Group, parent domain.GroupID, after domain.Patch[domain.GroupID]) (application.MutationResult, error) {
		return e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
			Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(), Parent: parent, After: after,
		})
	}

	res, err := move(clients, home.ID(), domain.Patch[domain.GroupID]{})
	c.Assert(err, qt.IsNil)
	moved := groupOf(c, res)
	c.Assert(moved.Group.ParentID(), qt.Equals, home.ID())
	c.Assert(moved.Organization.IsZero(), qt.IsTrue, qt.Commentf("under a personal root the subgroup is personal"))
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"parent_id"},
		qt.Commentf("the only child of its new parent gets the first key, the key it had"))

	res, err = move(clients, domain.GroupID{}, domain.Clear[domain.GroupID]())
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Group.IsRoot(), qt.IsTrue)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Clients", "Work", "Home"})

	// A root without subgroups can become a subgroup and inherit.
	res, err = move(home, work.ID(), domain.Patch[domain.GroupID]{})
	c.Assert(err, qt.IsNil)
	c.Assert(groupOf(c, res).Organization, qt.Equals, acme.ID())
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Clients", "Work", "Work/Home"})

	// The same place changes nothing, even with an explicit placement.
	seen := len(e.store.snapshot().changes)
	res, err = move(home, work.ID(), domain.Patch[domain.GroupID]{})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	res, err = move(home, work.ID(), domain.Clear[domain.GroupID]())
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	res, err = move(clients, domain.GroupID{}, domain.Clear[domain.GroupID]())
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.changesSince(seen), qt.HasLen, 0)

	// A reorder under the same parent changes the key only.
	_, err = move(clients, domain.GroupID{}, domain.Set(work.ID()))
	c.Assert(err, qt.IsNil)
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"sort_key"})
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Work", "Work/Home", "Clients"})
	res, err = move(clients, domain.GroupID{}, domain.Clear[domain.GroupID]())
	c.Assert(err, qt.IsNil)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Clients", "Work", "Work/Home"})
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
}

func TestMoveGroupRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	work := e.root("Work")
	home := e.root("Home")
	clients := e.sub(work, "Clients")
	homeClients := e.sub(home, "clients")
	archived := e.root("Archived")
	_, err := e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: archived.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	move := func(g domain.Group, parent domain.GroupID, after domain.Patch[domain.GroupID]) error {
		_, moveErr := e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
			Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(), Parent: parent, After: after,
		})
		return moveErr
	}
	none := domain.Patch[domain.GroupID]{}

	c.Assert(move(work, home.ID(), none), qt.ErrorMatches, "parent_id: the group has subgroups, so it cannot become a subgroup")
	c.Assert(move(home, clients.ID(), none), qt.ErrorMatches,
		"parent_id: the parent group is a subgroup; groups have two levels at most")
	c.Assert(move(clients, archived.ID(), none), qt.ErrorMatches, "parent_id: the parent group is archived; unarchive it first")
	c.Assert(move(clients, clients.ID(), none), qt.ErrorMatches, "parent_id: a group cannot be its own parent")
	c.Assert(move(clients, e.groupID(), none), qt.ErrorMatches, "parent_id: the workspace has no group with this ID")
	c.Assert(move(homeClients, work.ID(), none), qt.ErrorMatches, "name: another group with the same parent has this name")
	c.Assert(move(clients, home.ID(), domain.Set(clients.ID())), qt.ErrorMatches, "after_id: a group cannot be placed after itself")
	c.Assert(move(clients, home.ID(), domain.Set(work.ID())), qt.ErrorMatches,
		"after_id: the group to place after is not under the same parent")
	err = move(clients, e.groupID(), domain.Set(work.ID()))
	c.Assert(fieldsOf(c, err), qt.DeepEquals, []string{"parent_id/invalid_value", "after_id/invalid_value"})

	// Under the parent it has, a group can be reordered even when the
	// parent is archived.
	old := e.root("Old")
	first := e.sub(old, "First")
	second := e.sub(old, "Second")
	_, err = e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: old.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(move(second, old.ID(), domain.Clear[domain.GroupID]()), qt.IsNil)
	c.Assert(e.stored(second.ID()).SortKey() < e.stored(first.ID()).SortKey(), qt.IsTrue)

	_, err = e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 9,
	})
	_, conflict := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(conflict, qt.IsTrue)
	_, err = e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1})
	c.Assert(err, qt.ErrorMatches, "id: .*")
}

// TestMoveGroupRespreadsAFullGap moves a group between two siblings with
// equal keys, as in [TestCreateGroupRespreadsAFullGap].
func TestMoveGroupRespreadsAFullGap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	a := e.put(e.root("A"), func(r *domain.GroupRecord) { r.SortKey = "F" })
	b := e.put(e.root("B"), func(r *domain.GroupRecord) { r.SortKey = "F" })
	mover := e.root("Mover")
	low, high := a, b
	if b.ID().String() < a.ID().String() {
		low, high = b, a
	}
	res, err := e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: mover.ID(), ExpectedRevision: 1, After: domain.Set(low.ID()),
	})
	c.Assert(err, qt.IsNil)
	spread := domain.SpreadKeys(3)
	c.Assert(groupOf(c, res).Group.SortKey(), qt.Equals, spread[1])
	c.Assert(e.stored(low.ID()), qt.Equals, low)
	c.Assert(e.stored(high.ID()).SortKey(), qt.Equals, spread[2])
	c.Assert(res.Affected, qt.HasLen, 2)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{low.Name(), "Mover", high.Name()})
}

func TestArchiveGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	work := e.root("Work")
	clients := e.sub(work, "Clients")
	e.sub(work, "Partners")
	home := e.root("Home")
	garden := e.sub(home, "Garden")
	change := func(run func(ctx context.Context, a application.Actor, cmd application.ChangeGroup) (application.MutationResult, error),
		g domain.Group,
	) application.MutationResult {
		res, err := run(t.Context(), e.actor, application.ChangeGroup{
			Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: e.stored(g.ID()).Revision(),
		})
		c.Assert(err, qt.IsNil)
		return res
	}

	res := change(e.svc.ArchiveGroup, work)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "groups.archive")
	c.Assert(groupOf(c, res).Group.Archived(), qt.IsTrue)
	c.Assert(e.lastAudit().Affected[0].Fields, qt.DeepEquals, []string{"archived_at"})
	change(e.svc.ArchiveGroup, garden)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Home"},
		qt.Commentf("an archived root hides its subgroups, and an archived subgroup itself"))
	c.Assert(names(e.list(true)), qt.DeepEquals, []string{"Work", "Work/Clients", "Work/Partners", "Home", "Home/Garden"})

	seen := len(e.store.snapshot().changes)
	res = change(e.svc.ArchiveGroup, work)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(e.changesSince(seen), qt.HasLen, 0)

	_, err := e.addGroup(application.CreateGroup{Name: "New", Parent: work.ID()})
	c.Assert(err, qt.ErrorMatches, "parent_id: the parent group is archived; unarchive it first")

	// A subgroup of an archived root can be archived and unarchived; it
	// shows again once its root does.
	res = change(e.svc.ArchiveGroup, clients)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	res = change(e.svc.UnarchiveGroup, clients)
	c.Assert(res.CommandType, qt.Equals, "groups.unarchive")
	c.Assert(groupOf(c, res).Group.Archived(), qt.IsFalse)
	res = change(e.svc.UnarchiveGroup, work)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	res = change(e.svc.UnarchiveGroup, work)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(names(e.list(false)), qt.DeepEquals, []string{"Work", "Work/Clients", "Work/Partners", "Home"})
	e.newGroup(application.CreateGroup{Name: "New", Parent: work.ID()})

	gone := e.put(e.root("Gone"), func(r *domain.GroupRecord) { r.DeletedAt = r.CreatedAt })
	_, err = e.svc.ArchiveGroup(t.Context(), e.actor, application.ChangeGroup{
		Workspace: e.ws, Key: e.key(), ID: gone.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
	_, err = e.svc.UnarchiveGroup(t.Context(), e.actor, application.ChangeGroup{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1})
	c.Assert(err, qt.ErrorMatches, "id: .*")
}

func TestListGroups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	c.Assert(e.list(false), qt.DeepEquals, []application.GroupEntity{}, qt.Commentf("no groups is an empty list"))
	b := e.root("B")
	a := e.newGroup(application.CreateGroup{Name: "A", After: domain.Clear[domain.GroupID]()}).Group
	b2 := e.sub(b, "B2")
	e.newGroup(application.CreateGroup{Name: "B1", Parent: b.ID(), After: domain.Clear[domain.GroupID]()})
	e.sub(a, "A1")
	// Equal keys are ordered by ID.
	tie := e.put(e.sub(b, "B3"), func(r *domain.GroupRecord) { r.SortKey = b2.SortKey() })
	want := []string{"A", "A/A1", "B", "B/B1", "B/B2", "B/B3"}
	if tie.ID().String() < b2.ID().String() {
		want[4], want[5] = "B/B3", "B/B2"
	}
	c.Assert(names(e.list(false)), qt.DeepEquals, want)

	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err := e.svc.CreateGroup(t.Context(), e.actor, application.CreateGroup{Workspace: other, Key: e.key(), Name: "Elsewhere"})
	c.Assert(err, qt.IsNil)
	c.Assert(e.list(true), qt.HasLen, 6)

	_, err = e.svc.ListGroups(t.Context(), e.actor, application.ListGroups{})
	c.Assert(err, qt.ErrorMatches, "workspace_id: the workspace ID is missing")
	_, err = e.svc.ListGroups(t.Context(), application.Actor{Principal: e.principal()}, application.ListGroups{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}
