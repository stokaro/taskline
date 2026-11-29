package core_test

import (
	"encoding/json/v2"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// TestGroupsOnTheCore runs the organizations and groups methods on the
// real core: the owner builds the groups, an MCP client with the write
// scope gives a new group and a subgroup organizations at once, with no
// approval step, and cannot archive one, and groups_list shows the result
// within its output schema.
func TestGroupsOnTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.register("claude-acme")
	client := e.as("claude-acme")

	var acme, work, clients, inbox ipc.MutationResult
	c.Assert(e.call(e.owner, ipc.MethodOrganizationsCreate, ipc.CreateOrganizationParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000001", Name: "Acme",
	}, &acme), qt.IsNil)
	org := acme.Organization.ID
	c.Assert(e.call(e.owner, ipc.MethodGroupsCreate, ipc.CreateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000002", Name: "Work",
	}, &work), qt.IsNil)
	c.Assert(e.call(e.owner, ipc.MethodGroupsCreate, ipc.CreateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000003", Name: "Clients", ParentID: work.Group.ID,
	}, &clients), qt.IsNil)
	c.Assert(clients.Group.EffectiveOrganizationID, qt.Equals, "", qt.Commentf("a subgroup of a personal root group is personal"))

	// The client assigns organizations as it works.
	c.Assert(e.call(client, ipc.MethodGroupsCreate, ipc.CreateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000004", Name: "Inbox", OrganizationID: org,
	}, &inbox), qt.IsNil)
	c.Assert(inbox.Outcome, qt.Equals, ipc.Outcome("applied"))
	var set ipc.MutationResult
	c.Assert(e.call(client, ipc.MethodGroupsUpdate, ipc.UpdateGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000005", ID: work.Group.ID, ExpectedRevision: 1,
		OrganizationID: ipc.Set(org),
	}, &set), qt.IsNil)
	c.Assert(set.Group.OrganizationID, qt.Equals, org)

	// Archiving is the owner's.
	var archived ipc.MutationResult
	err := e.call(client, ipc.MethodGroupsArchive, ipc.ChangeGroupParams{
		WorkspaceID: e.ws, IdempotencyKey: "eeeeeeee-0000-4000-8000-000000000006", ID: inbox.Group.ID, ExpectedRevision: 1,
	}, &archived)
	c.Assert(code(err), qt.Equals, ipc.CodeForbidden)

	a := e.agent("claude-acme", revisions[0])
	res, err := a.cs.ListTools(c.Context(), nil)
	c.Assert(err, qt.IsNil)
	var output any
	for _, tool := range res.Tools {
		if tool.Name == mcp.ToolGroupsList {
			output = tool.OutputSchema
		}
	}
	c.Assert(output, qt.IsNotNil, qt.Commentf("the client with the read scope is offered groups_list"))
	var got struct {
		Groups        []ipc.Group        `json:"groups"`
		Organizations []ipc.Organization `json:"organizations"`
	}
	a.ok(c, mcp.ToolGroupsList, nil, &got)
	type row struct{ Name, Parent, Own, Effective string }
	var rows []row
	for i := range got.Groups {
		g := &got.Groups[i]
		rows = append(rows, row{g.Name, g.ParentID, g.OrganizationID, g.EffectiveOrganizationID})
	}
	c.Assert(rows, qt.DeepEquals, []row{
		{"Work", "", org, org},
		{"Clients", work.Group.ID, "", org},
		{"Inbox", "", org, org},
	})
	c.Assert(got.Organizations, qt.HasLen, 1)
	c.Assert(got.Organizations[0].Name, qt.Equals, "Acme")

	// The answer of the real core is within the tool's output schema.
	var answer any
	b, err := json.Marshal(got)
	c.Assert(err, qt.IsNil)
	c.Assert(json.Unmarshal(b, &answer), qt.IsNil)
	sb, err := json.Marshal(output)
	c.Assert(err, qt.IsNil)
	var s jsonschema.Schema
	c.Assert(json.Unmarshal(sb, &s), qt.IsNil)
	resolved, err := s.Resolve(nil)
	c.Assert(err, qt.IsNil)
	c.Assert(resolved.Validate(answer), qt.IsNil)
}
