package sqlite_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"unicode"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (f *fixture) orgID() domain.OrganizationID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.OrganizationIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

func (f *fixture) groupID() domain.GroupID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.GroupIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

func (f *fixture) newOrg(s *sqlite.Store, name string) domain.Organization {
	f.c.Helper()
	o, err := domain.CreateOrganization(domain.NewOrganization{
		ID: f.orgID(), WorkspaceID: s.Info().Workspace, Name: name, At: f.clock.Now(), By: s.Info().Owner,
	})
	f.c.Assert(err, qt.IsNil)
	return o
}

func (f *fixture) newGroup(s *sqlite.Store, parent domain.Group, name string, key domain.SortKey) domain.Group {
	f.c.Helper()
	g, err := domain.CreateGroup(domain.NewGroup{
		ID: f.groupID(), WorkspaceID: s.Info().Workspace, Parent: parent, Name: name, SortKey: key, At: f.clock.Now(), By: s.Info().Owner,
	})
	f.c.Assert(err, qt.IsNil)
	return g
}

func TestOrganizationRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace

	acme := f.newOrg(s, "Acme")
	globex := f.newOrg(s, "Globex")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertOrganization(ctx, acme) }), qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertOrganization(ctx, globex) }), qt.IsNil)

	got := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Organization, error) {
		return tx.Organization(ctx, ws, acme.ID())
	})
	c.Assert(got, qt.Equals, acme)
	all := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Organization, error) {
		return tx.Organizations(ctx, ws)
	})
	c.Assert(all, qt.HasLen, 2)

	renamed, _, err := acme.Rename("Acme Synthetic", f.clock.Now(), s.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateOrganization(ctx, renamed, 1) }), qt.IsNil)
	got = view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Organization, error) {
		return tx.Organization(ctx, ws, acme.ID())
	})
	c.Assert(got, qt.Equals, renamed)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateOrganization(ctx, renamed, 1) })
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(err, qt.ErrorMatches, `organization .* is not at revision 1`)

	// The ID and the name key are unique.
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertOrganization(ctx, acme) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
	recased, err := domain.CreateOrganization(domain.NewOrganization{
		ID: f.orgID(), WorkspaceID: ws, Name: "GLOBEX", At: f.clock.Now(), By: s.Info().Owner,
	})
	c.Assert(err, qt.IsNil)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertOrganization(ctx, recased) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)

	err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
		_, err = tx.Organization(ctx, ws, f.orgID())
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, `the organization .* does not exist`)
}

func TestGroupRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace
	by := s.Info().Owner

	acme := f.newOrg(s, "Acme")
	work := f.newGroup(s, domain.Group{}, "Work", "V")
	sub := f.newGroup(s, work, "Clients", "V")
	err := write(c, s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertOrganization(ctx, acme); err != nil {
			return err
		}
		if err := tx.InsertGroup(ctx, work); err != nil {
			return err
		}
		return tx.InsertGroup(ctx, sub)
	})
	c.Assert(err, qt.IsNil)
	read := func(id domain.GroupID) domain.Group {
		c.Helper()
		return view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Group, error) { return tx.Group(ctx, ws, id) })
	}
	c.Assert(read(work.ID()), qt.Equals, work)
	c.Assert(read(sub.ID()), qt.Equals, sub)

	// Every field round-trips, the optional ones included.
	next, _, err := sub.Update(domain.GroupPatch{Name: domain.Set("Partners"), Organization: domain.Set(acme.ID())}, f.clock.Now(), by)
	c.Assert(err, qt.IsNil)
	next, _, err = next.Archive(f.clock.Now(), by)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateGroup(ctx, next, 1) }), qt.IsNil)
	c.Assert(read(sub.ID()), qt.Equals, next)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateGroup(ctx, next, 1) })
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	// A subgroup that becomes a root group changes its depth.
	promoted, _, err := next.Move(domain.Group{}, nil, "k", f.clock.Now(), by)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.UpdateGroup(ctx, promoted, next.Revision())
	}),
		qt.IsNil)
	c.Assert(read(sub.ID()).IsRoot(), qt.IsTrue)
	c.Assert(column[int](c, f.raw(), `SELECT depth FROM groups WHERE id = ?`, sub.ID().String()), qt.DeepEquals, []int{1})
	demoted, _, err := promoted.Move(work, nil, "V", f.clock.Now(), by)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.UpdateGroup(ctx, demoted, promoted.Revision())
	}),
		qt.IsNil)
	c.Assert(column[int](c, f.raw(), `SELECT depth FROM groups WHERE id = ?`, sub.ID().String()), qt.DeepEquals, []int{2})

	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, work) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
	twin := f.newGroup(s, domain.Group{}, "WORK", "k")
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, twin) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate, qt.Commentf("root names are unique by key"))
	same := f.newGroup(s, work, "work", "k")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, same) }), qt.IsNil,
		qt.Commentf("a subgroup may have the name of a root"))

	err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
		_, err = tx.Group(ctx, ws, f.groupID())
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, `the group .* does not exist`)
}

// TestGroupsLeavesOutDeletedGroups deletes a group behind the store's
// back, as no b1 command does: Group still reads it, Groups leaves it out,
// and its name is free again.
func TestGroupsLeavesOutDeletedGroups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws := s.Info().Workspace

	work := f.newGroup(s, domain.Group{}, "Work", "V")
	home := f.newGroup(s, domain.Group{}, "Home", "k")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertGroup(ctx, work); err != nil {
			return err
		}
		return tx.InsertGroup(ctx, home)
	}), qt.IsNil)
	f.exec(`UPDATE groups SET deleted_at = '2026-11-26T09:00:00.000000Z' WHERE id = '` + work.ID().String() + `'`)

	groups := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Group, error) { return tx.Groups(ctx, ws) })
	c.Assert(groups, qt.CmpEquals(cmpDomain), []domain.Group{home})
	gone := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Group, error) {
		return tx.Group(ctx, ws, work.ID())
	})
	c.Assert(gone.Deleted(), qt.IsTrue)
	again := f.newGroup(s, domain.Group{}, "work", "a")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, again) }), qt.IsNil)
}

// foreignKeys returns a connection to the store's file with foreign keys
// on, as the store has them, to write rows behind its back.
func foreignKeys(c *qt.C, f *fixture) *sql.Conn {
	c.Helper()
	conn, err := f.raw().Conn(bounded(c))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })
	if f.pg == nil {
		_, err = conn.ExecContext(bounded(c), `PRAGMA foreign_keys = ON`)
		c.Assert(err, qt.IsNil)
	}
	return conn
}

// TestRawSQLCannotBreakTheForest writes groups and organizations with
// plain SQL, as another tool could, and checks that the schema refuses
// each row that breaks a rule of docs/data-model.md §5, without the core.
func TestRawSQLCannotBreakTheForest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	ws, by := info.Workspace.String(), info.Owner.String()

	acme := f.newOrg(s, "Acme")
	root := f.newGroup(s, domain.Group{}, "Root", "V")
	sub := f.newGroup(s, root, "Sub", "V")
	lone := f.newGroup(s, domain.Group{}, "Lone", "k")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		for _, g := range []domain.Group{root, sub, lone} {
			if err := tx.InsertGroup(ctx, g); err != nil {
				return err
			}
		}
		return tx.InsertOrganization(ctx, acme)
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	conn := foreignKeys(c, f)
	other := f.orgID().String()
	_, err := conn.ExecContext(bounded(c), `INSERT INTO workspaces (id, kind, name, created_at) VALUES (?, 'local', 'Other', ?)`,
		other, "2026-11-26T08:00:00.000000Z")
	c.Assert(err, qt.IsNil)
	_, err = conn.ExecContext(bounded(c), `INSERT INTO groups (workspace_id, id, revision, depth, name, name_key, sort_key,
		created_at, created_by, updated_at, updated_by) VALUES (?, ?, 1, 1, 'Foreign', 'foreign', 'V', '', ?, '', ?)`,
		other, f.groupID().String(), by, by)
	c.Assert(err, qt.IsNil)
	foreign := column[string](c, f.raw(), `SELECT id FROM groups WHERE workspace_id = ?`, other)[0]

	insert := func(id, parent string, depth int, parentDepth any, name, key, sortKey string, org any) (err error) {
		_, err = conn.ExecContext(bounded(c), `INSERT INTO groups (workspace_id, id, revision, parent_id, depth, parent_depth,
			name, name_key, sort_key, organization_id, created_at, created_by, updated_at, updated_by)
			VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, '', ?, '', ?)`,
			ws, id, nullString(parent), depth, parentDepth, name, key, sortKey, org, by, by)
		return err
	}
	fresh := func() string { return f.groupID().String() }
	fk := `(?s).*FOREIGN KEY constraint failed.*`
	check := func(rule string) string { return `(?s).*CHECK constraint failed: ` + rule + `.*` }
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"a third level", insert(fresh(), sub.ID().String(), 2, 1, "Deep", "deep", "V", nil), fk},
		{"a depth of 3", insert(fresh(), sub.ID().String(), 3, 2, "Deep", "deep", "V", nil), check(`depth IN \(1, 2\)`)},
		{"a parent in another workspace", insert(fresh(), foreign, 2, 1, "X", "x", "V", nil), fk},
		{"a parent that does not exist", insert(fresh(), fresh(), 2, 1, "X", "x", "V", nil), fk},
		{"a root with a parent", insert(fresh(), root.ID().String(), 1, nil, "X", "x", "V", nil), check(`\(parent_id IS NULL\) = \(depth = 1\)`)},
		{
			"a subgroup without a parent depth", insert(fresh(), root.ID().String(), 2, nil, "X", "x", "V", nil),
			check(`\(parent_id IS NULL\) = \(parent_depth IS NULL\)`),
		},
		{"its own parent", func() error {
			id := fresh()
			return insert(id, id, 2, 1, "X", "x", "V", nil)
		}(), check(`parent_id IS NULL OR parent_id <> id`)},
		{"a sibling name key", insert(fresh(), "", 1, nil, "ROOT", "root", "a", nil), `(?s).*UNIQUE constraint failed.*`},
		{"a name key of another length", insert(fresh(), "", 1, nil, "X", "xx", "a", nil), check(`length\(name_key\) = length\(name\)`)},
		{"an empty name", insert(fresh(), "", 1, nil, "", "", "a", nil), check(`length\(name\) BETWEEN 1 AND 200`)},
		{
			"201 characters", insert(fresh(), "", 1, nil, strings.Repeat("ж", 201), strings.Repeat("ж", 201), "a", nil),
			check(`length\(name\) BETWEEN 1 AND 200`),
		},
		{"a sort key ending in 0", insert(fresh(), "", 1, nil, "Y", "y", "a0", nil), check(`length\(sort_key\)`)},
		{"a sort key with a hyphen", insert(fresh(), "", 1, nil, "Y", "y", "a-b", nil), check(`length\(sort_key\)`)},
		{"a sort key of 129", insert(fresh(), "", 1, nil, "Y", "y", strings.Repeat("a", 129), nil), check(`length\(sort_key\)`)},
		{"an organization that does not exist", insert(fresh(), "", 1, nil, "Y", "y", "a", f.orgID().String()), fk},
		{"a malformed ID", insert("not-a-uuid", "", 1, nil, "Y", "y", "a", nil), check(`id GLOB`)},
	}
	for _, tc := range tests {
		c.Assert(tc.err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(insert(fresh(), "", 1, nil, strings.Repeat("ж", 200), strings.Repeat("ж", 200), "a", acme.ID().String()), qt.IsNil,
		qt.Commentf("200 characters and an existing organization pass"))

	// A root group with subgroups cannot become a subgroup.
	_, err = conn.ExecContext(bounded(c), `UPDATE groups SET parent_id = ?, depth = 2, parent_depth = 1 WHERE id = ?`,
		lone.ID().String(), root.ID().String())
	c.Assert(err, qt.ErrorMatches, fk)
	// A subgroup cannot become the parent of a subgroup.
	_, err = conn.ExecContext(bounded(c), `UPDATE groups SET parent_id = ? WHERE id = ?`, sub.ID().String(), lone.ID().String())
	c.Assert(err, qt.ErrorMatches, check(`\(parent_id IS NULL\) = \(depth = 1\)`))
	_, err = conn.ExecContext(bounded(c), `UPDATE groups SET parent_id = ?, depth = 2, parent_depth = 1 WHERE id = ?`,
		sub.ID().String(), lone.ID().String())
	c.Assert(err, qt.ErrorMatches, fk)
	// A root group without subgroups can.
	_, err = conn.ExecContext(bounded(c), `UPDATE groups SET parent_id = ?, depth = 2, parent_depth = 1 WHERE id = ?`,
		root.ID().String(), lone.ID().String())
	c.Assert(err, qt.IsNil)

	// Organization names are unique by key in a workspace.
	_, err = conn.ExecContext(bounded(c), `INSERT INTO organizations (workspace_id, id, revision, name, name_key, created_at,
		created_by, updated_at, updated_by) VALUES (?, ?, 1, 'ACME', 'acme', '', ?, '', ?)`, ws, f.orgID().String(), by, by)
	c.Assert(err, qt.ErrorMatches, `(?s).*UNIQUE constraint failed: organizations.workspace_id, organizations.name_key.*`)
	_, err = conn.ExecContext(bounded(c), `INSERT INTO organizations (workspace_id, id, revision, name, name_key, created_at,
		created_by, updated_at, updated_by) VALUES (?, ?, 1, 'ACME', 'acme', '', ?, '', ?)`, other, acme.ID().String(), by, by)
	c.Assert(err, qt.ErrorMatches, `(?s).*UNIQUE constraint failed: organizations.id.*`, qt.Commentf("an ID is never reused elsewhere"))
	_, err = conn.ExecContext(bounded(c), `UPDATE groups SET organization_id = ? WHERE id = ?`, acme.ID().String(), foreign)
	c.Assert(err, qt.ErrorMatches, fk, qt.Commentf("an organization of another workspace"))
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TestCorruptGroupsAndOrganizationsAreRefused tampers with stored rows
// behind the store's back; each read reports corrupt data.
func TestCorruptGroupsAndOrganizationsAreRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		table  string
		update string
		msg    string
	}{
		{
			"an organization name key of another length", "organizations", `name_key = 'acm'`,
			`read an organization: restore organization .*: the name key "acm" does not have as many characters as the name`,
		},
		{
			"a control character in an organization name", "organizations", `name = 'Ac' || char(1) || 'me', name_key = 'ac' || char(1) || 'me'`,
			`read an organization: restore organization .*: name: the name contains a control character`,
		},
		{"an organization time", "organizations", `updated_at = 'yesterday'`, `read organization .*`},
		{"an organization creator", "organizations", `created_by = 'x'`, `read organization .*`},
		{
			"a group name key of another length", "groups", `name_key = 'wor'`,
			`read a group: restore group .*: the name key "wor" does not have as many characters as the name`,
		},
		{"a group archive time", "groups", `archived_at = 'yesterday'`, `read group .*`},
		{"a group delete time", "groups", `deleted_at = 'yesterday'`, `read group .*`},
		{"a group creation time", "groups", `created_at = 'yesterday'`, `read group .*`},
		{"a group updater", "groups", `updated_by = 'x'`, `read group .*`},
		{"a group revision", "groups", `revision = 0`, `.*`},
		{
			"a control character in a group name", "groups", `name = 'Wo' || char(127) || 'k', name_key = 'wo' || char(127) || 'k'`,
			`read a group: restore group .*: name: the name contains a control character`,
		},
		{"a group organization", "groups", `organization_id = 'x'`, `read group .*`},
		{"a group parent", "groups", `parent_id = 'x', depth = 2, parent_depth = 1`, `read group .*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			ws := s.Info().Workspace
			acme := f.newOrg(s, "Acme")
			work := f.newGroup(s, domain.Group{}, "Work", "V")
			c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
				if err := tx.InsertOrganization(ctx, acme); err != nil {
					return err
				}
				return tx.InsertGroup(ctx, work)
			}), qt.IsNil)
			// The CHECK constraints would refuse most of these rows, so
			// the tampering connection ignores them, as another tool
			// could.
			_, err := f.raw().ExecContext(bounded(c), `PRAGMA ignore_check_constraints = 1; UPDATE `+tc.table+` SET `+tc.update)
			c.Assert(err, qt.IsNil)

			err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
				if tc.table == "organizations" {
					_, err = tx.Organization(ctx, ws, acme.ID())
					return err
				}
				_, err = tx.Group(ctx, ws, work.ID())
				return err
			})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			if strings.HasPrefix(tc.update, "deleted_at") {
				// A deleted group is not listed.
				return
			}
			err = s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
				if tc.table == "organizations" {
					_, err = tx.Organizations(ctx, ws)
					return err
				}
				_, err = tx.Groups(ctx, ws)
				return err
			})
			assertCorrupt(c, err)
		})
	}
}

// groupOf returns the group a group command left.
func groupOf(c *qt.C, res application.MutationResult) domain.Group {
	c.Helper()
	e, ok := res.Entity.(application.GroupEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return e.Group
}

// TestAStoredNameKeyIsKept stores a group named U+1C89, a Cyrillic capital
// letter new in Unicode 16, with the key a build on Unicode 15 tables
// computed: the name itself, since U+1C89 was unassigned there. This build
// maps it to U+1C8A. The stored key stays the group's key, so the
// workspace keeps working, the key changes only with the name, and the
// exact name still keeps a second "\u1c89" out.
func TestAStoredNameKeyIsKept(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	c.Assert(domain.NameKey("\u1c89"), qt.Equals, "\u1c8a", qt.Commentf("Unicode %s", unicode.Version))
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	create := func(name string) (application.MutationResult, error) {
		return svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: ws, Key: f.key(), Name: name})
	}
	res, err := create("Work")
	c.Assert(err, qt.IsNil)
	work := groupOf(c, res)
	res, err = create("\u1c89")
	c.Assert(err, qt.IsNil)
	drifted := groupOf(c, res)
	_, err = f.raw().ExecContext(bounded(t), `UPDATE groups SET name_key = ? WHERE id = ?`, "\u1c89", drifted.ID().String())
	c.Assert(err, qt.IsNil)

	list, err := svc.ListGroups(bounded(t), owner, application.ListGroups{Workspace: ws})
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 2)
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		g, readErr := tx.Group(ctx, ws, drifted.ID())
		c.Check(g.NameKey(), qt.Equals, "\u1c89")
		return readErr
	})
	c.Assert(err, qt.IsNil)

	_, err = svc.UpdateGroup(bounded(t), owner, application.UpdateGroup{
		Workspace: ws, Key: f.key(), ID: work.ID(), ExpectedRevision: work.Revision(), Patch: domain.GroupPatch{Name: domain.Set("Office")},
	})
	c.Assert(err, qt.IsNil, qt.Commentf("rename another group"))
	_, err = create("Home")
	c.Assert(err, qt.IsNil)
	_, err = create("\u1c89")
	c.Assert(err, qt.ErrorMatches, "name: another group with the same parent has this name")
	_, err = svc.UpdateGroup(bounded(t), owner, application.UpdateGroup{
		Workspace: ws, Key: f.key(), ID: drifted.ID(), ExpectedRevision: drifted.Revision(),
		Patch: domain.GroupPatch{Organization: domain.Set(f.newOrgIn(c, s, svc))},
	})
	c.Assert(err, qt.IsNil, qt.Commentf("a change that keeps the name"))
	c.Assert(column[string](c, f.raw(), `SELECT name_key FROM groups WHERE id = ?`, drifted.ID().String()), qt.DeepEquals, []string{"\u1c89"})
	_, err = svc.UpdateGroup(bounded(t), owner, application.UpdateGroup{
		Workspace: ws, Key: f.key(), ID: drifted.ID(), ExpectedRevision: drifted.Revision() + 1,
		Patch: domain.GroupPatch{Name: domain.Set("Fixed")},
	})
	c.Assert(err, qt.IsNil, qt.Commentf("rename the group itself"))
	c.Assert(column[string](c, f.raw(), `SELECT name_key FROM groups WHERE id = ?`, drifted.ID().String()), qt.DeepEquals, []string{"fixed"})
}

// TestACaseVariantCollidesWithAStaleKey stores a group and an organization
// whose names begin with U+1C89 with the keys a build on Unicode 15 tables
// computed, which leave U+1C89 as it is. A name that differs only in ASCII
// case collides under either tables, and the stored keys still refuse it:
// at each position the code points or the keys are equal.
func TestACaseVariantCollidesWithAStaleKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	res, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: ws, Key: f.key(), Name: "\u1c89 Acme"})
	c.Assert(err, qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `UPDATE groups SET name_key = ? WHERE id = ?`, "\u1c89 acme", groupOf(c, res).ID().String())
	c.Assert(err, qt.IsNil)
	c.Assert(domain.NameKey("\u1c89 ACME"), qt.Equals, "\u1c8a acme", qt.Commentf("Unicode %s", unicode.Version))
	_, err = svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: ws, Key: f.key(), Name: "\u1c89 ACME"})
	c.Assert(err, qt.ErrorMatches, "name: another group with the same parent has this name")

	org := f.newOrgIn(c, s, svc)
	_, err = f.raw().ExecContext(bounded(t), `UPDATE organizations SET name = ?, name_key = ? WHERE id = ?`,
		"\u1c89 Org", "\u1c89 org", org.String())
	c.Assert(err, qt.IsNil)
	_, err = svc.CreateOrganization(bounded(t), owner, application.CreateOrganization{Workspace: ws, Key: f.key(), Name: "\u1c89 ORG"})
	c.Assert(err, qt.ErrorMatches, "name: another organization has this name")
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM groups`), qt.DeepEquals, []int{1})
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM organizations`), qt.DeepEquals, []int{1})
}

// newOrgIn creates an organization through the service and returns its
// ID.
func (f *fixture) newOrgIn(c *qt.C, s *sqlite.Store, svc *application.Service) domain.OrganizationID {
	c.Helper()
	res, err := svc.CreateOrganization(bounded(c), application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		application.CreateOrganization{Workspace: s.Info().Workspace, Key: f.key(), Name: "Acme"})
	c.Assert(err, qt.IsNil)
	e, ok := res.Entity.(application.OrganizationEntity)
	c.Assert(ok, qt.IsTrue)
	return e.Organization.ID()
}

// TestLookupsStayInTheirWorkspace plants a group and an organization in
// another workspace: neither is found through this one.
func TestLookupsStayInTheirWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	by := s.Info().Owner.String()
	other, group, org := f.orgID().String(), f.groupID(), f.orgID()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO workspaces (id, kind, name, created_at) VALUES (?, 'local', 'Other', '2026-11-26T08:00:00.000000Z')`, []any{other}},
		{
			`INSERT INTO organizations (workspace_id, id, revision, name, name_key, created_at, created_by, updated_at, updated_by)
		  VALUES (?, ?, 1, 'Acme', 'acme', '2026-11-26T08:00:00.000000Z', ?, '2026-11-26T08:00:00.000000Z', ?)`,
			[]any{other, org.String(), by, by},
		},
		{
			`INSERT INTO groups (workspace_id, id, revision, depth, name, name_key, sort_key, created_at, created_by, updated_at, updated_by)
		  VALUES (?, ?, 1, 1, 'Work', 'work', 'V', '2026-11-26T08:00:00.000000Z', ?, '2026-11-26T08:00:00.000000Z', ?)`,
			[]any{other, group.String(), by, by},
		},
	} {
		_, err := f.raw().ExecContext(bounded(t), q.sql, q.args...)
		c.Assert(err, qt.IsNil)
	}
	ws := s.Info().Workspace
	err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		_, gErr := tx.Group(ctx, ws, group)
		c.Check(gErr, qt.ErrorIs, application.ErrNotFound)
		_, oErr := tx.Organization(ctx, ws, org)
		c.Check(oErr, qt.ErrorIs, application.ErrNotFound)
		subgroups, sErr := tx.Subgroups(ctx, ws, group)
		c.Check(sErr, qt.IsNil)
		c.Check(subgroups, qt.HasLen, 0)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

// TestADeletedSubgroupKeepsItsRootARoot moves a root group whose only
// subgroup is deleted under another root group. The deleted subgroup
// still names it as its parent, and the foreign key counts every row, so
// the move is refused as invalid input before it reaches the store.
func TestADeletedSubgroupKeepsItsRootARoot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	mk := func(name string, parent domain.GroupID) domain.Group {
		res, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: ws, Key: f.key(), Name: name, Parent: parent})
		c.Assert(err, qt.IsNil)
		return groupOf(c, res)
	}
	work := mk("Work", domain.GroupID{})
	home := mk("Home", domain.GroupID{})
	sub := mk("Old", work.ID())
	_, err := svc.DeleteGroup(bounded(t), owner, application.DeleteGroup{
		Workspace: ws, Key: f.key(), ID: sub.ID(), ExpectedRevision: sub.Revision(),
	})
	c.Assert(err, qt.IsNil)
	err = s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		subgroups, readErr := tx.Subgroups(ctx, ws, work.ID())
		c.Check(subgroups, qt.HasLen, 1)
		return readErr
	})
	c.Assert(err, qt.IsNil)

	_, err = svc.MoveGroup(bounded(t), owner, application.MoveGroup{
		Workspace: ws, Key: f.key(), ID: work.ID(), ExpectedRevision: work.Revision(), Parent: home.ID(),
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, "parent_id: the group has deleted subgroups, so it cannot become a subgroup")
	list, err := svc.ListGroups(bounded(t), owner, application.ListGroups{Workspace: ws})
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 2, qt.Commentf("Work and Home stay root groups"))
}
