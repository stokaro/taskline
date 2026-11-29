package application_test

import (
	"encoding/json/v2"
	"maps"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Synthetic identifiers of stored results.
const (
	docGroup  = "0b000000-0000-4000-8000-000000000001"
	docParent = "0b000000-0000-4000-8000-000000000002"
	docOrg    = "0a000000-0000-4000-8000-000000000001"
	docOther  = "0a000000-0000-4000-8000-000000000002"
	docWS     = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	docBy     = "2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e"
	docAt     = "2026-11-26T08:00:00.001Z"
)

func groupDoc() map[string]any {
	return map[string]any{
		"id": docGroup, "workspace_id": docWS, "revision": 2, "name": "Clients", "name_key": "clients", "sort_key": "V",
		"created_at": docAt, "created_by": docBy, "updated_at": docAt, "updated_by": docBy,
	}
}

func encoded(c *qt.C, doc map[string]any) []byte {
	c.Helper()
	b, err := json.Marshal(doc)
	c.Assert(err, qt.IsNil)
	return b
}

func with(doc, members map[string]any) map[string]any {
	out := maps.Clone(doc)
	for k, v := range members {
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = v
	}
	return out
}

// TestStoredGroupResults decodes the stored result of every group command
// type, and refuses a result whose effective organization contradicts the
// group's own.
func TestStoredGroupResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	valid := []struct {
		name      string
		doc       map[string]any
		effective string
	}{
		{"a personal root", groupDoc(), ""},
		{"a root with its own", with(groupDoc(), map[string]any{"organization_id": docOrg, "effective_organization_id": docOrg}), docOrg},
		{"an inheriting subgroup", with(groupDoc(), map[string]any{"parent_id": docParent, "effective_organization_id": docOrg}), docOrg},
		{"a personal subgroup", with(groupDoc(), map[string]any{"parent_id": docParent}), ""},
		{"a subgroup with its own", with(groupDoc(), map[string]any{
			"parent_id": docParent, "organization_id": docOther, "effective_organization_id": docOther,
		}), docOther},
		{"archived and deleted", with(groupDoc(), map[string]any{"archived_at": docAt, "deleted_at": docAt}), ""},
	}
	for _, command := range []string{
		application.CommandCreateGroup, application.CommandUpdateGroup, application.CommandMoveGroup,
		application.CommandArchiveGroup, application.CommandUnarchiveGroup,
	} {
		for _, tc := range valid {
			e, err := application.DecodeResult(command, encoded(c, tc.doc))
			c.Assert(err, qt.IsNil, qt.Commentf("%s: %s", command, tc.name))
			g, ok := e.(application.GroupEntity)
			c.Assert(ok, qt.IsTrue)
			c.Assert(g.Organization.String(), qt.Equals, tc.effective, qt.Commentf("%s", tc.name))
			c.Assert(g.Group.ID().String(), qt.Equals, docGroup)
			c.Assert(g.Group.Revision(), qt.Equals, domain.Revision(2))
			c.Assert(g.Group.NameKey(), qt.Equals, "clients")
		}
	}
	// The stored key comes back as it is.
	drifted := with(groupDoc(), map[string]any{"name_key": "CLIENTS"})
	stored, storedErr := application.DecodeResult(application.CommandUpdateGroup, encoded(c, drifted))
	c.Assert(storedErr, qt.IsNil)
	g, ok := stored.(application.GroupEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(g.Group.NameKey(), qt.Equals, "CLIENTS")

	corrupt := []struct {
		name string
		doc  map[string]any
		msg  string
	}{
		{"a member of a later build", with(groupDoc(), map[string]any{"color": "red"}), `.*unknown object member name "color".*`},
		{"a bad ID", with(groupDoc(), map[string]any{"id": "x"}), `id: .*`},
		{"the first bad ID wins", with(groupDoc(), map[string]any{"workspace_id": "x", "created_by": "y"}), `workspace_id: .*`},
		{"a bad creator", with(groupDoc(), map[string]any{"created_by": "x"}), `created_by: .*`},
		{"a bad updater", with(groupDoc(), map[string]any{"updated_by": "x"}), `updated_by: .*`},
		{"a bad parent", with(groupDoc(), map[string]any{"parent_id": "x"}), `parent_id: .*`},
		{"a bad organization", with(groupDoc(), map[string]any{"organization_id": "x"}), `organization_id: .*`},
		{
			"a bad effective organization", with(groupDoc(), map[string]any{"effective_organization_id": "x"}),
			`effective_organization_id: .*`,
		},
		{"a broken record", with(groupDoc(), map[string]any{"sort_key": "V0"}), `restore group .*: the sort key "V0" ends in 0`},
		{
			"no name key", with(groupDoc(), map[string]any{"name_key": nil}),
			`restore group .*: the name key "" does not have as many characters as the name`,
		},
		{
			"a root that inherits", with(groupDoc(), map[string]any{"effective_organization_id": docOrg}),
			`the effective organization is not the group's own`,
		},
		{"a root with another effective one", with(groupDoc(), map[string]any{
			"organization_id": docOrg, "effective_organization_id": docOther,
		}), `the effective organization is not the group's own`},
		{
			"a subgroup that hides its own", with(groupDoc(), map[string]any{"parent_id": docParent, "organization_id": docOrg}),
			`the effective organization is not the group's own`,
		},
	}
	for _, tc := range corrupt {
		_, err := application.DecodeResult(application.CommandUpdateGroup, encoded(c, tc.doc))
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", tc.name))
		c.Assert(err, qt.ErrorMatches, `decode the receipt result: `+tc.msg, qt.Commentf("%s", tc.name))
	}
	_, err := application.DecodeResult(application.CommandCreateGroup, []byte(`[]`))
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
}

func TestStoredOrganizationResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	doc := map[string]any{
		"id": docOrg, "workspace_id": docWS, "revision": 3, "name": "Acme", "name_key": "acme",
		"created_at": docAt, "created_by": docBy, "updated_at": docAt, "updated_by": docBy,
	}
	for _, command := range []string{application.CommandCreateOrganization, application.CommandRenameOrganization} {
		e, err := application.DecodeResult(command, encoded(c, doc))
		c.Assert(err, qt.IsNil)
		o, ok := e.(application.OrganizationEntity)
		c.Assert(ok, qt.IsTrue)
		c.Assert(o.Organization.Name(), qt.Equals, "Acme")
		c.Assert(o.Organization.NameKey(), qt.Equals, "acme")
		c.Assert(o.Organization.Revision(), qt.Equals, domain.Revision(3))
	}
	for name, tc := range map[string]struct {
		doc map[string]any
		msg string
	}{
		"a member of a later build": {with(doc, map[string]any{"kind": "client"}), `.*unknown object member name "kind".*`},
		"a bad ID":                  {with(doc, map[string]any{"id": "x"}), `id: .*`},
		"a bad workspace":           {with(doc, map[string]any{"workspace_id": "x", "updated_by": "y"}), `workspace_id: .*`},
		"a bad creator":             {with(doc, map[string]any{"created_by": "x"}), `created_by: .*`},
		"a bad updater":             {with(doc, map[string]any{"updated_by": "x"}), `updated_by: .*`},
		"a name key of another length": {
			with(doc, map[string]any{"name_key": "acm"}), `restore organization .*: the name key "acm" does not have as many characters as the name`,
		},
		"no name": {with(doc, map[string]any{"name": nil}), `restore organization .*: name: the name is empty`},
	} {
		_, err := application.DecodeResult(application.CommandRenameOrganization, encoded(c, tc.doc))
		c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
		c.Assert(err, qt.ErrorMatches, `decode the receipt result: `+tc.msg, qt.Commentf("%s", name))
	}
}

// TestGroupReplaysReturnTheOriginal replays a group command after the
// group and its parent's organization changed: the replay returns the
// group and the effective organization of the first call.
func TestGroupReplaysReturnTheOriginal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	acme := e.createOrg("Acme")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	cmd := application.CreateGroup{Workspace: e.ws, Key: e.key(), ID: e.groupID(), Name: "Clients", Parent: work.ID()}
	first, err := e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 1,
		Patch: domain.GroupPatch{Organization: domain.Clear[domain.OrganizationID]()},
	})
	c.Assert(err, qt.IsNil)

	again, err := e.svc.CreateGroup(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(groupOf(c, again), qt.Equals, groupOf(c, first))
	c.Assert(groupOf(c, again).Organization, qt.Equals, acme.ID())
}
