package domain_test

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

func groupID(c *qt.C, n byte) domain.GroupID {
	c.Helper()
	id, err := domain.ParseGroupID("0b000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

// newGroup creates group n under parent with the name and the sort key.
func newGroup(c *qt.C, n byte, parent domain.Group, name string, key domain.SortKey) domain.Group {
	c.Helper()
	f := fixed(c)
	g, err := domain.CreateGroup(domain.NewGroup{
		ID: groupID(c, n), WorkspaceID: f.workspace, Parent: parent, Name: name, SortKey: key, At: created, By: f.owner,
	})
	c.Assert(err, qt.IsNil)
	return g
}

// storedGroup restores a group record after edit changes it, as a store
// returns one in a state no command of b1 reaches, such as deleted.
func storedGroup(c *qt.C, g domain.Group, edit func(*domain.GroupRecord)) domain.Group {
	c.Helper()
	r := g.Record()
	edit(&r)
	out, err := domain.RestoreGroup(r)
	c.Assert(err, qt.IsNil)
	return out
}

func TestCreateGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	root, err := domain.CreateGroup(domain.NewGroup{
		ID: groupID(c, 1), WorkspaceID: f.workspace, Name: " Work ", SortKey: "V", OrganizationID: orgID(c, 1),
		At: created, By: f.owner,
	})
	c.Assert(err, qt.IsNil)
	at := domain.Instant(created)
	c.Assert(root.Record(), qt.Equals, domain.GroupRecord{
		ID: groupID(c, 1), WorkspaceID: f.workspace, Revision: 1, Name: "Work", NameKey: "work", SortKey: "V",
		OrganizationID: orgID(c, 1), CreatedAt: at, CreatedBy: f.owner, UpdatedAt: at, UpdatedBy: f.owner,
	})
	c.Assert(root.IsRoot(), qt.IsTrue)
	c.Assert(root.IsZero(), qt.IsFalse)
	c.Assert(domain.Group{}.IsZero(), qt.IsTrue)
	c.Assert(root.ParentID().IsZero(), qt.IsTrue)
	c.Assert(root.Name(), qt.Equals, "Work")
	c.Assert(root.NameKey(), qt.Equals, "work")
	c.Assert(root.SortKey(), qt.Equals, domain.SortKey("V"))
	c.Assert(root.OrganizationID(), qt.Equals, orgID(c, 1))
	c.Assert(root.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(root.WorkspaceID(), qt.Equals, f.workspace)
	c.Assert(root.Archived(), qt.IsFalse)
	c.Assert(root.Deleted(), qt.IsFalse)
	c.Assert(domain.Group{}.ChangedFields(root), qt.DeepEquals, []string{"name", "sort_key", "organization_id"})

	sub := newGroup(c, 2, root, "Clients", "V")
	c.Assert(sub.ParentID(), qt.Equals, root.ID())
	c.Assert(sub.IsRoot(), qt.IsFalse)
	c.Assert(sub.OrganizationID().IsZero(), qt.IsTrue)
	c.Assert(domain.Group{}.ChangedFields(sub), qt.DeepEquals, []string{"name", "parent_id", "sort_key"})
}

func TestCreateGroupRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	root := newGroup(c, 1, domain.Group{}, "Work", "V")
	sub := newGroup(c, 2, root, "Clients", "V")
	ok := domain.NewGroup{ID: groupID(c, 3), WorkspaceID: f.workspace, Name: "New", SortKey: "k", At: created, By: f.owner}

	in := ok
	in.ID = domain.GroupID{}
	_, err := domain.CreateGroup(in)
	c.Assert(err, qt.ErrorMatches, "id: the group ID is missing")
	in = ok
	in.By = domain.PrincipalID{}
	_, err = domain.CreateGroup(in)
	assertFieldError(c, err, "actor", domain.ReasonRequired)

	// The parent and the name are both reported.
	in = ok
	in.Parent, in.Name = sub, "\u2060"
	_, err = domain.CreateGroup(in)
	fields := fieldErrors(err)
	c.Assert(fields, qt.HasLen, 2)
	c.Assert(fields[0].Field, qt.Equals, "parent_id")
	c.Assert(fields[0].Message, qt.Equals, "the parent group is a subgroup; groups have two levels at most")
	c.Assert(fields[1].Field, qt.Equals, "name")

	in = ok
	in.SortKey = "k0"
	_, err = domain.CreateGroup(in)
	c.Assert(err, qt.ErrorMatches, `the sort key "k0" ends in 0`)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation, qt.Commentf("the command layer computes keys"))
}

func TestCheckParent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	root := newGroup(c, 1, domain.Group{}, "Work", "V")
	sub := newGroup(c, 2, root, "Clients", "V")
	archived := storedGroup(c, root, func(r *domain.GroupRecord) { r.ArchivedAt = created })
	deleted := storedGroup(c, root, func(r *domain.GroupRecord) { r.DeletedAt = created; r.ArchivedAt = created })
	deletedSub := storedGroup(c, sub, func(r *domain.GroupRecord) { r.DeletedAt = created })
	other, err := domain.ParseWorkspaceID("9a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d")
	c.Assert(err, qt.IsNil)

	c.Assert(domain.CheckParent(groupID(c, 3), f.workspace, root, nil), qt.IsNil)
	tests := []struct {
		name      string
		id        domain.GroupID
		ws        domain.WorkspaceID
		parent    domain.Group
		subgroups []domain.Group
		reason    string
		msg       string
	}{
		{"itself", root.ID(), f.workspace, root, nil, domain.ReasonInvalidValue, "a group cannot be its own parent"},
		{"another workspace", groupID(c, 3), other, root, nil, domain.ReasonInvalidValue, "the parent group is in another workspace"},
		{"deleted", groupID(c, 3), f.workspace, deleted, nil, domain.ReasonDeleted, "the parent group is deleted"},
		{
			"a subgroup", groupID(c, 3), f.workspace, sub, nil, domain.ReasonInvalidValue,
			"the parent group is a subgroup; groups have two levels at most",
		},
		{
			"archived", groupID(c, 3), f.workspace, archived, nil, domain.ReasonInvalidValue,
			"the parent group is archived; unarchive it first",
		},
		{
			"the group has subgroups", groupID(c, 3), f.workspace, root,
			[]domain.Group{deletedSub, sub},
			domain.ReasonInvalidValue,
			"the group has subgroups, so it cannot become a subgroup",
		},
		{
			"the group has deleted subgroups", groupID(c, 3), f.workspace, root,
			[]domain.Group{deletedSub},
			domain.ReasonInvalidValue,
			"the group has deleted subgroups, so it cannot become a subgroup",
		},
	}
	for _, tc := range tests {
		err := domain.CheckParent(tc.id, tc.ws, tc.parent, tc.subgroups)
		assertFieldError(c, err, "parent_id", tc.reason)
		c.Assert(err, qt.ErrorMatches, "parent_id: "+regexp.QuoteMeta(tc.msg), qt.Commentf("%s", tc.name))
	}
}

func TestCheckGroupName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := newGroup(c, 1, domain.Group{}, "Ёлка", "V")
	composed := newGroup(c, 2, domain.Group{}, "Dvořák", "k")
	gone := storedGroup(c, newGroup(c, 3, domain.Group{}, "Old", "s"), func(r *domain.GroupRecord) { r.DeletedAt = created })
	siblings := []domain.Group{root, composed, gone}
	named := func(name string) domain.Group { return newGroup(c, 9, domain.Group{}, name, "z") }
	rename := func(g domain.Group, name string) domain.Group {
		next, _, err := g.Update(domain.GroupPatch{Name: domain.Set(name)}, created, fixed(c).owner)
		c.Assert(err, qt.IsNil)
		return next
	}

	assertFieldError(c, domain.CheckGroupName(named("ёлка"), siblings), "name", domain.ReasonDuplicate)
	assertFieldError(c, domain.CheckGroupName(named("ЁЛКА"), siblings), "name", domain.ReasonDuplicate)
	c.Assert(domain.CheckGroupName(rename(root, "ёлка"), siblings), qt.IsNil, qt.Commentf("a group does not collide with itself"))
	c.Assert(domain.CheckGroupName(named("Елка"), siblings), qt.IsNil, qt.Commentf("Е is not Ё"))
	c.Assert(domain.CheckGroupName(named("Dvořák"), siblings), qt.IsNil,
		qt.Commentf("a decomposed name differs from the composed one"))
	c.Assert(domain.CheckGroupName(named("old"), siblings), qt.IsNil, qt.Commentf("a deleted group frees its name"))
	c.Assert(domain.CheckGroupName(named("Anything"), nil), qt.IsNil)

	// A build on Unicode 15 stored U+1C89, then unassigned, as its own key;
	// this one maps it to U+1C8A. The stored key is compared as it is, and
	// the exact name still keeps a second "Ᲊ" out.
	c.Assert(domain.NameKey("\u1c89"), qt.Equals, "\u1c8a", qt.Commentf("Unicode %s", unicode.Version))
	drifted := storedGroup(c, newGroup(c, 4, domain.Group{}, "\u1c89", "t"), func(r *domain.GroupRecord) { r.NameKey = "\u1c89" })
	assertFieldError(c, domain.CheckGroupName(named("\u1c89"), []domain.Group{drifted}), "name", domain.ReasonDuplicate)
	c.Assert(domain.CheckGroupName(named("\u1c8a"), []domain.Group{drifted}), qt.IsNil,
		qt.Commentf("the sibling's stored key, not the one this build computes"))
	assertFieldError(c, domain.CheckGroupName(rename(named("x"), "\u1c8a"), []domain.Group{newGroup(c, 5, domain.Group{}, "\u1c89", "u")}),
		"name", domain.ReasonDuplicate)

	// Next to a stale key, a case variant still collides wherever the
	// tables agree: at each position the code points or the keys are
	// equal. Acme and ACME collide, as they do under either tables.
	stale := storedGroup(c, newGroup(c, 6, domain.Group{}, "\u1c89 Acme", "w"), func(r *domain.GroupRecord) { r.NameKey = "\u1c89 acme" })
	for _, name := range []string{"\u1c89 ACME", "\u1c89 acme", "\u1c89 Acme"} {
		assertFieldError(c, domain.CheckGroupName(named(name), []domain.Group{stale}), "name", domain.ReasonDuplicate)
	}
	for _, name := range []string{"\u1c89 Acmf", "\u1c89 Acm", "\u1c89 Acme Ltd", "\u1c8a Acme"} {
		c.Assert(domain.CheckGroupName(named(name), []domain.Group{stale}), qt.IsNil, qt.Commentf("%q", name))
	}
}

func TestCheckOrganizationName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	acme := newOrganization(c)
	orgs := []domain.Organization{acme}
	named := func(name string) domain.Organization {
		o, err := domain.CreateOrganization(domain.NewOrganization{
			ID: orgID(c, 9), WorkspaceID: f.workspace, Name: name, At: created, By: f.owner,
		})
		c.Assert(err, qt.IsNil)
		return o
	}
	err := domain.CheckOrganizationName(named("ACME synthetic"), orgs)
	assertFieldError(c, err, "name", domain.ReasonDuplicate)
	c.Assert(err, qt.ErrorMatches, "name: another organization has this name")
	recased, _, err := acme.Rename("acme synthetic", created, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(domain.CheckOrganizationName(recased, orgs), qt.IsNil)
	c.Assert(domain.CheckOrganizationName(named("Acme"), orgs), qt.IsNil)

	// The stored key is compared as it is, and the exact name keeps a
	// second organization of that name out (TestCheckGroupName).
	r := named("\u1c89").Record()
	r.ID, r.NameKey = orgID(c, 4), "\u1c89"
	drifted, err := domain.RestoreOrganization(r)
	c.Assert(err, qt.IsNil)
	assertFieldError(c, domain.CheckOrganizationName(named("\u1c89"), []domain.Organization{drifted}), "name", domain.ReasonDuplicate)
	c.Assert(domain.CheckOrganizationName(named("\u1c8a"), []domain.Organization{drifted}), qt.IsNil)

	// A case variant collides next to a stale key wherever the tables
	// agree (TestCheckGroupName).
	r = named("\u1c89 Org").Record()
	r.ID, r.NameKey = orgID(c, 5), "\u1c89 org"
	stale, err := domain.RestoreOrganization(r)
	c.Assert(err, qt.IsNil)
	assertFieldError(c, domain.CheckOrganizationName(named("\u1c89 ORG"), []domain.Organization{stale}), "name", domain.ReasonDuplicate)
	c.Assert(domain.CheckOrganizationName(named("\u1c89 Orh"), []domain.Organization{stale}), qt.IsNil)
}

func TestRestoreGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := newGroup(c, 1, domain.Group{}, "Work", "V")
	good := storedGroup(c, root, func(r *domain.GroupRecord) {
		r.ArchivedAt = created.Add(time.Hour)
		r.DeletedAt = created.Add(2 * time.Hour)
	}).Record()
	c.Assert(good.ArchivedAt, qt.Equals, domain.Instant(created.Add(time.Hour)))
	local := good
	local.ArchivedAt = good.ArchivedAt.Add(1).In(time.FixedZone("X", 3600))
	local.DeletedAt = good.DeletedAt.In(time.FixedZone("Y", 3600))
	local.CreatedAt = good.CreatedAt.In(time.FixedZone("Z", 3600))
	local.UpdatedAt = good.UpdatedAt.Add(999).In(time.FixedZone("Z", 3600))
	g, err := domain.RestoreGroup(local)
	c.Assert(err, qt.IsNil)
	c.Assert(g.Record(), qt.Equals, good)

	// A stored name is not normalized again and its stored key is kept,
	// whatever this build's Unicode tables say about either.
	for _, name := range []string{" Work", "\u200b", "\u0378", "Wo\u2028k"} {
		r := good
		r.Name, r.NameKey = name, strings.Repeat("k", utf8.RuneCountInString(name))
		kept, err := domain.RestoreGroup(r)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", name))
		c.Assert(kept.Name(), qt.Equals, name)
		c.Assert(kept.NameKey(), qt.Equals, r.NameKey)
	}

	tests := []struct {
		name string
		edit func(*domain.GroupRecord)
		msg  string
	}{
		{"revision 0", func(r *domain.GroupRecord) { r.Revision = 0 }, "the revision 0 is below 1"},
		{"no creation time", func(r *domain.GroupRecord) { r.CreatedAt = time.Time{} }, "a creation or update time is missing"},
		{"no ID", func(r *domain.GroupRecord) { r.ID = domain.GroupID{} }, "id: the group ID is missing"},
		{"no workspace", func(r *domain.GroupRecord) { r.WorkspaceID = domain.WorkspaceID{} }, "workspace_id: the workspace ID is missing"},
		{"no creator", func(r *domain.GroupRecord) { r.CreatedBy = domain.PrincipalID{} }, "actor: the acting principal is missing"},
		{"its own parent", func(r *domain.GroupRecord) { r.ParentID = r.ID }, "the group is its own parent"},
		{"no name", func(r *domain.GroupRecord) { r.Name, r.NameKey = "", "" }, "name: the name is empty"},
		{
			"a control character", func(r *domain.GroupRecord) { r.Name, r.NameKey = "Wo\x7fk", "wo\x7fk" },
			"name: the name contains a control character",
		},
		{
			// A stored name is not trimmed again, so a control can lead it.
			"a leading control character", func(r *domain.GroupRecord) { r.Name, r.NameKey = "\x1bWork", "\x1bwork" },
			"name: the name contains a control character",
		},
		{
			"a name key of another length", func(r *domain.GroupRecord) { r.NameKey = "wor" },
			`the name key "wor" does not have as many characters as the name`,
		},
		{"no name key", func(r *domain.GroupRecord) { r.NameKey = "" }, `the name key "" does not have as many characters as the name`},
		{"bad sort key", func(r *domain.GroupRecord) { r.SortKey = "" }, "the sort key has 0 characters; it needs 1 to 128"},
	}
	for _, tc := range tests {
		r := good
		tc.edit(&r)
		_, err := domain.RestoreGroup(r)
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, `restore group [0-9a-f-]*: `+regexp.QuoteMeta(tc.msg), qt.Commentf("%s", tc.name))
	}
}

func TestUpdateGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	g := newGroup(c, 1, domain.Group{}, "Work", "V")
	later := created.Add(time.Minute)

	renamed, changed, err := g.Update(domain.GroupPatch{Name: domain.Set(" Job ")}, later, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"name"})
	c.Assert(renamed.Name(), qt.Equals, "Job")
	c.Assert(renamed.NameKey(), qt.Equals, "job")
	c.Assert(renamed.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(renamed.Record().UpdatedAt, qt.Equals, domain.Instant(later))
	c.Assert(renamed.Record().UpdatedBy, qt.Equals, f.other)

	withOrg, changed, err := renamed.Update(domain.GroupPatch{Organization: domain.Set(orgID(c, 1))}, later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"organization_id"})
	c.Assert(withOrg.OrganizationID(), qt.Equals, orgID(c, 1))

	both, changed, err := withOrg.Update(domain.GroupPatch{Name: domain.Set("Work"), Organization: domain.Clear[domain.OrganizationID]()},
		later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"name", "organization_id"})
	c.Assert(both.OrganizationID().IsZero(), qt.IsTrue)
	c.Assert(both.Revision(), qt.Equals, domain.Revision(4))

	same, changed, err := both.Update(domain.GroupPatch{Name: domain.Set(" Work"), Organization: domain.Clear[domain.OrganizationID]()},
		later.Add(time.Hour), f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, both, qt.Commentf("a patch that changes nothing keeps the revision and the stamps"))

	// A stored key is computed again only for a new name.
	drifted := storedGroup(c, g, func(r *domain.GroupRecord) { r.NameKey = "WORK" })
	kept, changed, err := drifted.Update(domain.GroupPatch{Name: domain.Set("Work"), Organization: domain.Set(orgID(c, 1))}, later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"organization_id"})
	c.Assert(kept.NameKey(), qt.Equals, "WORK")
	recased, _, err := drifted.Update(domain.GroupPatch{Name: domain.Set("WORK")}, later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(recased.NameKey(), qt.Equals, "work")

	_, _, err = g.Update(domain.GroupPatch{Name: domain.Clear[string]()}, later, f.owner)
	assertFieldError(c, err, "name", domain.ReasonRequired)
	c.Assert(err, qt.ErrorMatches, "name: the name cannot be cleared")
	_, _, err = g.Update(domain.GroupPatch{Name: domain.Set("a\nb")}, later, f.owner)
	assertFieldError(c, err, "name", domain.ReasonInvalidText)
	_, _, err = g.Update(domain.GroupPatch{Name: domain.Set("Job")}, later, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)

	deleted := storedGroup(c, g, func(r *domain.GroupRecord) { r.DeletedAt = created })
	_, _, err = deleted.Update(domain.GroupPatch{Name: domain.Clear[string]()}, later, f.owner)
	assertFieldError(c, err, "id", domain.ReasonDeleted)
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup, qt.Commentf("a deleted group refuses before the patch is checked"))
}

func TestMoveGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	work := newGroup(c, 1, domain.Group{}, "Work", "V")
	home := newGroup(c, 2, domain.Group{}, "Home", "k")
	sub := newGroup(c, 3, work, "Clients", "V")
	later := created.Add(time.Minute)

	moved, changed, err := sub.Move(home, nil, "a", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"parent_id", "sort_key"})
	c.Assert(moved.ParentID(), qt.Equals, home.ID())
	c.Assert(moved.Revision(), qt.Equals, domain.Revision(2))

	promoted, changed, err := moved.Move(domain.Group{}, nil, "z", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"parent_id", "sort_key"})
	c.Assert(promoted.IsRoot(), qt.IsTrue)

	kept, changed, err := moved.Move(home, nil, "a", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(kept, qt.Equals, moved)

	// Under the parent it has, a move only reorders, even when the parent
	// is archived.
	archivedWork := storedGroup(c, work, func(r *domain.GroupRecord) { r.ArchivedAt = created })
	reordered, changed, err := sub.Move(archivedWork, nil, "b", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"sort_key"})
	c.Assert(reordered.SortKey(), qt.Equals, domain.SortKey("b"))

	_, _, err = work.Move(home, []domain.Group{sub}, "a", later, f.owner)
	assertFieldError(c, err, "parent_id", domain.ReasonInvalidValue)
	c.Assert(err, qt.ErrorMatches, "parent_id: the group has subgroups, so it cannot become a subgroup")
	gone := storedGroup(c, sub, func(r *domain.GroupRecord) { r.DeletedAt = created })
	_, _, err = work.Move(home, []domain.Group{gone}, "a", later, f.owner)
	assertFieldError(c, err, "parent_id", domain.ReasonInvalidValue)
	c.Assert(err, qt.ErrorMatches, "parent_id: the group has deleted subgroups, so it cannot become a subgroup")
	_, _, err = home.Move(sub, nil, "a", later, f.owner)
	c.Assert(err, qt.ErrorMatches, "parent_id: the parent group is a subgroup; groups have two levels at most")
	_, _, err = sub.Move(home, nil, "a0", later, f.owner)
	c.Assert(err, qt.ErrorMatches, `the sort key "a0" ends in 0`)
	_, _, err = sub.Move(home, nil, "a", later, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	deleted := storedGroup(c, sub, func(r *domain.GroupRecord) { r.DeletedAt = created })
	_, _, err = deleted.Move(sub, nil, "a0", later, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
}

func TestReorderArchiveAndUnarchive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	g := newGroup(c, 1, domain.Group{}, "Work", "V")
	later := created.Add(time.Minute)

	reordered, changed, err := g.Reorder("a", later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"sort_key"})
	c.Assert(reordered.SortKey(), qt.Equals, domain.SortKey("a"))
	_, _, err = g.Reorder("", later, f.owner)
	c.Assert(err, qt.ErrorMatches, `the sort key has 0 characters; it needs 1 to 128`)

	archived, changed, err := g.Archive(later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"archived_at"})
	c.Assert(archived.Archived(), qt.IsTrue)
	c.Assert(archived.Record().ArchivedAt, qt.Equals, domain.Instant(later))

	again, changed, err := archived.Archive(later.Add(time.Hour), f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(again, qt.Equals, archived, qt.Commentf("archiving keeps the first archive time"))

	active, changed, err := archived.Unarchive(later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{"archived_at"})
	c.Assert(active.Archived(), qt.IsFalse)
	c.Assert(active.Revision(), qt.Equals, domain.Revision(3))

	still, changed, err := active.Unarchive(later, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(still, qt.Equals, active)

	deleted := storedGroup(c, g, func(r *domain.GroupRecord) { r.DeletedAt = created })
	for _, change := range []func(time.Time, domain.PrincipalID) (domain.Group, []string, error){deleted.Archive, deleted.Unarchive} {
		_, _, err = change(later, f.owner)
		c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
	}
	_, _, err = g.Archive(later, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
}

func TestEffectiveOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	personal := newGroup(c, 1, domain.Group{}, "Home", "V")
	acme := storedGroup(c, newGroup(c, 2, domain.Group{}, "Work", "k"),
		func(r *domain.GroupRecord) { r.OrganizationID = orgID(c, 1) })
	inherits := newGroup(c, 3, acme, "Clients", "V")
	own := storedGroup(c, newGroup(c, 4, acme, "Partner", "k"), func(r *domain.GroupRecord) { r.OrganizationID = orgID(c, 2) })
	underPersonal := newGroup(c, 5, personal, "Garden", "V")

	tests := []struct {
		name   string
		g      domain.Group
		parent domain.Group
		want   domain.OrganizationID
	}{
		{"a personal root", personal, domain.Group{}, domain.OrganizationID{}},
		{"a root with its own", acme, domain.Group{}, orgID(c, 1)},
		{"a root ignores the parent passed", acme, personal, orgID(c, 1)},
		{"a subgroup inherits", inherits, acme, orgID(c, 1)},
		{"a subgroup's own wins", own, acme, orgID(c, 2)},
		{"a subgroup's own needs no parent", own, domain.Group{}, orgID(c, 2)},
		{"a subgroup of a personal root is personal", underPersonal, personal, domain.OrganizationID{}},
	}
	for _, tc := range tests {
		got, err := tc.g.EffectiveOrganization(tc.parent)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
		c.Assert(got, qt.Equals, tc.want, qt.Commentf("%s", tc.name))
	}
	_, err := inherits.EffectiveOrganization(personal)
	c.Assert(err, qt.ErrorMatches, `the group 0b000000-0000-4000-8000-000000000003 has the parent `+
		`0b000000-0000-4000-8000-000000000002, not "0b000000-0000-4000-8000-000000000001"`)
	_, err = inherits.EffectiveOrganization(domain.Group{})
	c.Assert(err, qt.ErrorMatches, `the group .* has the parent .*, not ""`)
}

// TestEffectiveOrganizationMatchesTheRule draws a root and a subgroup
// with and without organizations, archived or not, and checks the rule of
// docs/data-model.md §5 written independently: own, else the parent's,
// else personal. Archiving never changes it.
func TestEffectiveOrganizationMatchesTheRule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	orgs := []domain.OrganizationID{{}, orgID(c, 1), orgID(c, 2)}
	rapid.Check(t, func(t *rapid.T) {
		rootOrg := rapid.SampledFrom(orgs).Draw(t, "root organization")
		subOrg := rapid.SampledFrom(orgs).Draw(t, "subgroup organization")
		archive := rapid.Bool().Draw(t, "archive")
		root := storedGroup(c, newGroup(c, 1, domain.Group{}, "Root", "V"), func(r *domain.GroupRecord) {
			r.OrganizationID = rootOrg
			if archive {
				r.ArchivedAt = created
			}
		})
		sub := storedGroup(c, newGroup(c, 2, newGroup(c, 1, domain.Group{}, "Root", "V"), "Sub", "V"),
			func(r *domain.GroupRecord) { r.OrganizationID = subOrg })
		want := subOrg
		if want.IsZero() {
			want = rootOrg
		}
		got, err := sub.EffectiveOrganization(root)
		if err != nil || got != want {
			t.Fatalf("subgroup of %v with %v: %v, %v; want %v", rootOrg, subOrg, got, err, want)
		}
		if got, err := root.EffectiveOrganization(domain.Group{}); err != nil || got != rootOrg {
			t.Fatalf("root with %v: %v, %v", rootOrg, got, err)
		}
	})
}

func TestGroupChangedFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	g := newGroup(c, 1, domain.Group{}, "Work", "V")
	c.Assert(g.ChangedFields(g), qt.IsNil)
	edits := map[string]func(*domain.GroupRecord){
		"name":            func(r *domain.GroupRecord) { r.Name, r.NameKey = "Job", "job" },
		"parent_id":       func(r *domain.GroupRecord) { r.ParentID = groupID(c, 9) },
		"sort_key":        func(r *domain.GroupRecord) { r.SortKey = "a" },
		"organization_id": func(r *domain.GroupRecord) { r.OrganizationID = orgID(c, 1) },
		"archived_at":     func(r *domain.GroupRecord) { r.ArchivedAt = created },
		"deleted_at":      func(r *domain.GroupRecord) { r.DeletedAt = created },
	}
	for field, edit := range edits {
		next := storedGroup(c, g, edit)
		c.Assert(g.ChangedFields(next), qt.DeepEquals, []string{field})
	}
	stamps := storedGroup(c, g, func(r *domain.GroupRecord) {
		r.Revision = 9
		r.UpdatedAt = created.Add(time.Hour)
	})
	c.Assert(g.ChangedFields(stamps), qt.IsNil, qt.Commentf("the revision and the stamps are not fields"))
}
