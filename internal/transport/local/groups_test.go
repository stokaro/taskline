package local_test

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic group and organization identifiers.
const (
	groupA = "cccccccc-0000-4000-8000-000000000001"
	groupB = "cccccccc-0000-4000-8000-000000000002"
	orgA   = "dddddddd-0000-4000-8000-000000000001"
)

// fakeGroups records the command each organizations or groups method
// passes on and answers with res and err, or with the lists.
type fakeGroups struct {
	mu   sync.Mutex
	got  any
	res  application.MutationResult
	err  error
	orgs []domain.Organization
	list []application.GroupEntity
}

func (g *fakeGroups) answer(cmd any) (application.MutationResult, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.got = cmd
	return g.res, g.err
}

// set changes the answers while no request is in flight; the server
// goroutine reads them under the lock.
func (g *fakeGroups) set(fn func(g *fakeGroups)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(g)
}

func (g *fakeGroups) command() any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.got
}

func (g *fakeGroups) CreateOrganization(
	_ context.Context, _ application.Actor, cmd application.CreateOrganization,
) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) RenameOrganization(
	_ context.Context, _ application.Actor, cmd application.RenameOrganization,
) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) UpdateOrganization(
	_ context.Context, _ application.Actor, cmd application.UpdateOrganization,
) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) ListOrganizations(_ context.Context, _ application.Actor, ws domain.WorkspaceID) ([]domain.Organization, error) {
	_, err := g.answer(ws)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.orgs, err
}

func (g *fakeGroups) CreateGroup(_ context.Context, _ application.Actor, cmd application.CreateGroup) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) UpdateGroup(_ context.Context, _ application.Actor, cmd application.UpdateGroup) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) MoveGroup(_ context.Context, _ application.Actor, cmd application.MoveGroup) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) ArchiveGroup(_ context.Context, _ application.Actor, cmd application.ChangeGroup) (application.MutationResult, error) {
	return g.answer(archived{cmd})
}

func (g *fakeGroups) UnarchiveGroup(
	_ context.Context, _ application.Actor, cmd application.ChangeGroup,
) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) DeleteGroup(_ context.Context, _ application.Actor, cmd application.DeleteGroup) (application.MutationResult, error) {
	return g.answer(cmd)
}

func (g *fakeGroups) ListGroups(_ context.Context, _ application.Actor, q application.ListGroups) ([]application.GroupEntity, error) {
	_, err := g.answer(q)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.list, err
}

// archived marks the command of groups.archive, which takes the same
// command as groups.unarchive.
type archived struct{ application.ChangeGroup }

// groupsPeer returns a connected peer of a server whose group service is
// g.
func groupsPeer(c *qt.C, g *fakeGroups) *peer {
	c.Helper()
	fake := newFake(c)
	fake.GroupService = g
	p := connect(c, newServer(c, fake))
	p.hello()
	return p
}

// newOrganization is the organization Acme.
func newOrganization(c *qt.C) domain.Organization {
	c.Helper()
	o, err := domain.CreateOrganization(domain.NewOrganization{
		ID: mustParse(c, orgA, domain.ParseOrganizationID), WorkspaceID: mustParse(c, wsID, domain.ParseWorkspaceID),
		Name: "Acme", At: at, By: owner(c).Principal,
	})
	c.Assert(err, qt.IsNil)
	return o
}

// newGroups returns a root group A with organization A and its subgroup B,
// which inherits it.
func newGroups(c *qt.C) (root, sub application.GroupEntity) {
	c.Helper()
	ws, org := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, orgA, domain.ParseOrganizationID)
	a, err := domain.CreateGroup(domain.NewGroup{
		ID: mustParse(c, groupA, domain.ParseGroupID), WorkspaceID: ws, Name: "Work", SortKey: "V",
		OrganizationID: org, At: at, By: owner(c).Principal,
	})
	c.Assert(err, qt.IsNil)
	b, err := domain.CreateGroup(domain.NewGroup{
		ID: mustParse(c, groupB, domain.ParseGroupID), WorkspaceID: ws, Parent: a, Name: "Clients", SortKey: "V",
		At: at, By: owner(c).Principal,
	})
	c.Assert(err, qt.IsNil)
	return application.GroupEntity{Group: a, Organization: org}, application.GroupEntity{Group: b, Organization: org}
}

// TestGroupMethodsPassTheirCommands sends each organizations and groups
// mutation with members absent, null and set, and checks the command each
// becomes: an absent after_id places the group last, a null one first,
// and a null organization_id clears the group's own organization.
func TestGroupMethodsPassTheirCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, key := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey)
	a, b := mustParse(c, groupA, domain.ParseGroupID), mustParse(c, groupB, domain.ParseGroupID)
	org := mustParse(c, orgA, domain.ParseOrganizationID)
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	change := base + `,"id":"` + groupA + `","expected_revision":3`
	tests := []struct {
		name   string
		method string
		params string
		want   any
	}{
		{
			"organization with a server ID", ipc.MethodOrganizationsCreate, `{` + base + `,"name":"Acme"}`,
			application.CreateOrganization{Workspace: ws, Key: key, Name: "Acme"},
		},
		{
			"organization with a client ID", ipc.MethodOrganizationsCreate, `{` + base + `,"id":"` + orgA + `","name":"Acme"}`,
			application.CreateOrganization{Workspace: ws, Key: key, ID: org, Name: "Acme"},
		},
		{
			"organization rename", ipc.MethodOrganizationsRename,
			`{` + base + `,"id":"` + orgA + `","expected_revision":2,"name":"Acme Corp"}`,
			application.RenameOrganization{Workspace: ws, Key: key, ID: org, ExpectedRevision: 2, Name: "Acme Corp"},
		},
		{
			"root group placed last", ipc.MethodGroupsCreate, `{` + base + `,"name":"Work"}`,
			application.CreateGroup{Workspace: ws, Key: key, Name: "Work"},
		},
		{
			"subgroup placed first", ipc.MethodGroupsCreate,
			`{` + base + `,"id":"` + groupB + `","name":"Clients","parent_id":"` + groupA + `","after_id":null}`,
			application.CreateGroup{Workspace: ws, Key: key, ID: b, Name: "Clients", Parent: a, After: domain.Clear[domain.GroupID]()},
		},
		{
			"group with an organization after a sibling", ipc.MethodGroupsCreate,
			`{` + base + `,"name":"Home","organization_id":"` + orgA + `","after_id":"` + groupA + `"}`,
			application.CreateGroup{Workspace: ws, Key: key, Name: "Home", Organization: org, After: domain.Set(a)},
		},
		{
			"update of nothing", ipc.MethodGroupsUpdate, `{` + change + `}`,
			application.UpdateGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3},
		},
		{
			"rename and set the organization", ipc.MethodGroupsUpdate, `{` + change + `,"name":"Office","organization_id":"` + orgA + `"}`,
			application.UpdateGroup{
				Workspace: ws, Key: key, ID: a, ExpectedRevision: 3,
				Patch: domain.GroupPatch{Name: domain.Set("Office"), Organization: domain.Set(org)},
			},
		},
		{
			// The command layer refuses a cleared name with its field.
			"null members", ipc.MethodGroupsUpdate, `{` + change + `,"name":null,"organization_id":null}`,
			application.UpdateGroup{
				Workspace: ws, Key: key, ID: a, ExpectedRevision: 3,
				Patch: domain.GroupPatch{Name: domain.Clear[string](), Organization: domain.Clear[domain.OrganizationID]()},
			},
		},
		{
			"move to the root level", ipc.MethodGroupsMove, `{` + change + `,"parent_id":null}`,
			application.MoveGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3},
		},
		{
			"move under a root group first", ipc.MethodGroupsMove, `{` + change + `,"parent_id":"` + groupB + `","after_id":null}`,
			application.MoveGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3, Parent: b, After: domain.Clear[domain.GroupID]()},
		},
		{
			"archive", ipc.MethodGroupsArchive, `{` + change + `}`,
			archived{application.ChangeGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3}},
		},
		{
			"unarchive", ipc.MethodGroupsUnarchive, `{` + change + `}`,
			application.ChangeGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3},
		},
		{
			"delete moving the tasks to Inbox", ipc.MethodGroupsDelete, `{` + change + `,"move_tasks_to":null}`,
			application.DeleteGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3},
		},
		{
			"delete moving the tasks to a group", ipc.MethodGroupsDelete, `{` + change + `,"move_tasks_to":"` + groupB + `"}`,
			application.DeleteGroup{Workspace: ws, Key: key, ID: a, ExpectedRevision: 3, MoveTasksTo: b},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			root, _ := newGroups(c)
			g := &fakeGroups{res: application.MutationResult{
				Outcome: application.OutcomeApplied, CommandType: tc.method, CommitSeq: 7, Entity: root,
			}}
			p := groupsPeer(c, g)
			res := result[ipc.MutationResult](c, p.call(1, tc.method, jsontext.Value(tc.params)))
			c.Assert(g.command(), qt.Equals, tc.want)
			c.Assert(res.Group, qt.IsNotNil)
			c.Check(res.Group.ID, qt.Equals, groupA)
		})
	}
}

// TestGroupMethodsReportEveryInvalidMember: a request whose identifiers do
// not parse never reaches the command layer, so the transport reports its
// other invalid members with them, and a move must name its parent.
func TestGroupMethodsReportEveryInvalidMember(t *testing.T) {
	t.Parallel()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + groupA + `","expected_revision":3`
	tests := []struct {
		name   string
		method string
		params string
		want   [][2]string
	}{
		{
			"create", ipc.MethodGroupsCreate,
			`{"workspace_id":"bogus","idempotency_key":"` + keyA + `","name":" ","parent_id":"bogus","organization_id":"bogus","after_id":"bogus"}`,
			[][2]string{
				{"workspace_id", "invalid_id"},
				{"parent_id", "invalid_id"},
				{"organization_id", "invalid_id"},
				{"after_id", "invalid_id"},
				{"name", "required"},
			},
		},
		{
			"organization create", ipc.MethodOrganizationsCreate,
			`{"workspace_id":"` + wsID + `","idempotency_key":"bogus","id":"bogus","name":""}`,
			[][2]string{{"idempotency_key", "invalid_id"}, {"id", "invalid_id"}, {"name", "required"}},
		},
		{
			"organization rename", ipc.MethodOrganizationsRename,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"","expected_revision":1,"name":"Acme"}`,
			[][2]string{{"id", "required"}},
		},
		{
			"update", ipc.MethodGroupsUpdate, `{` + change + `,"organization_id":"bogus","name":" "}`,
			[][2]string{{"organization_id", "invalid_id"}, {"name", "required"}},
		},
		{
			"update clearing the name", ipc.MethodGroupsUpdate,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"bogus","expected_revision":3,"name":null}`,
			[][2]string{{"id", "invalid_id"}, {"name", "required"}},
		},
		{"move without a parent", ipc.MethodGroupsMove, `{` + change + `}`, [][2]string{{"parent_id", "required"}}},
		{"delete without a destination", ipc.MethodGroupsDelete, `{` + change + `}`, [][2]string{{"move_tasks_to", "required"}}},
		{
			"delete to a bad destination", ipc.MethodGroupsDelete,
			`{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"bogus","expected_revision":3,"move_tasks_to":"bogus"}`,
			[][2]string{{"id", "invalid_id"}, {"move_tasks_to", "invalid_id"}},
		},
		{
			"move to a bad parent", ipc.MethodGroupsMove, `{` + change + `,"parent_id":"bogus","after_id":"bogus"}`,
			[][2]string{{"parent_id", "invalid_id"}, {"after_id", "invalid_id"}},
		},
		{
			"archive", ipc.MethodGroupsArchive, `{"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"bogus"}`,
			[][2]string{{"id", "invalid_id"}},
		},
		{"list", ipc.MethodGroupsList, `{"workspace_id":"bogus"}`, [][2]string{{"workspace_id", "invalid_id"}}},
		{"organization list", ipc.MethodOrganizationsList, `{}`, [][2]string{{"workspace_id", "required"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			g := &fakeGroups{}
			p := groupsPeer(c, g)
			r := p.call(1, tc.method, jsontext.Value(tc.params))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			var got [][2]string
			for _, fe := range r.Error.Data.Fields {
				got = append(got, [2]string{fe.Field, fe.Reason})
			}
			c.Assert(got, qt.DeepEquals, tc.want)
			c.Assert(g.command(), qt.IsNil, qt.Commentf("the command layer saw the request"))
		})
	}
}

// TestGroupMethodsRefuseUnknownMembers sends each method params that are
// valid but for one member the method does not have. The params do not
// match the method, so the command layer never sees them.
func TestGroupMethodsRefuseUnknownMembers(t *testing.T) {
	t.Parallel()
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	change := base + `,"id":"` + groupA + `","expected_revision":3`
	for method, params := range map[string]string{
		ipc.MethodOrganizationsCreate: base + `,"name":"Acme"`,
		ipc.MethodOrganizationsRename: base + `,"id":"` + orgA + `","expected_revision":1,"name":"Acme"`,
		ipc.MethodOrganizationsList:   `"workspace_id":"` + wsID + `"`,
		ipc.MethodGroupsCreate:        base + `,"name":"Work"`,
		ipc.MethodGroupsUpdate:        change + `,"name":"Work"`,
		ipc.MethodGroupsMove:          change + `,"parent_id":null`,
		ipc.MethodGroupsArchive:       change,
		ipc.MethodGroupsUnarchive:     change,
		ipc.MethodGroupsDelete:        change + `,"move_tasks_to":null`,
		ipc.MethodGroupsList:          `"workspace_id":"` + wsID + `"`,
	} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			g := &fakeGroups{}
			p := groupsPeer(c, g)
			r := p.call(1, method, jsontext.Value(`{`+params+`,"surprise":true}`))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			c.Assert(r.Error.Message, qt.Matches, `the params do not match the method: .*surprise.*`)
			c.Assert(g.command(), qt.IsNil, qt.Commentf("the command layer saw the request"))

			r = p.call(2, method, jsontext.Value(`{`+params+`}`))
			c.Assert(r.Error, qt.IsNil, qt.Commentf("the params without the member are valid"))
		})
	}
}

// TestGroupResultsCarryTheEntity checks that a result carries the group
// with its own and its effective organization, or the organization.
func TestGroupResultsCarryTheEntity(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	_, sub := newGroups(c)
	g := &fakeGroups{res: application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: ipc.MethodGroupsCreate, CommitSeq: 7, Entity: sub,
		Affected: []application.Affected{{Kind: application.KindGroup, ID: groupB, Revision: 1}},
	}}
	p := groupsPeer(c, g)

	res := result[ipc.MutationResult](c, p.call(1, ipc.MethodGroupsCreate,
		jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+`","name":"Clients","parent_id":"`+groupA+`"}`)))
	want := ipc.GroupOf(sub)
	c.Assert(res, qt.DeepEquals, ipc.MutationResult{
		Outcome: "applied", Command: ipc.MethodGroupsCreate, CommitSeq: 7, Group: &want,
		Affected: []ipc.Affected{{Kind: "group", ID: groupB, Revision: 1}},
	})
	c.Check(want.ParentID, qt.Equals, groupA)
	c.Check(want.OrganizationID, qt.Equals, "", qt.Commentf("the subgroup has no organization of its own"))
	c.Check(want.EffectiveOrganizationID, qt.Equals, orgA)

	o := newOrganization(c)
	g.set(func(g *fakeGroups) {
		g.res = application.MutationResult{
			Outcome: application.OutcomeApplied, CommandType: ipc.MethodOrganizationsCreate, Entity: application.OrganizationEntity{Organization: o},
		}
	})
	res = result[ipc.MutationResult](c, p.call(2, ipc.MethodOrganizationsCreate,
		jsontext.Value(`{"workspace_id":"`+wsID+`","idempotency_key":"`+keyA+`","name":"Acme"}`)))
	c.Assert(res.Organization, qt.IsNotNil)
	c.Check(*res.Organization, qt.DeepEquals, ipc.OrganizationOf(o))
	c.Check(res.Group, qt.IsNil)
	c.Check(res.Task, qt.IsNil)
}

// TestGroupConflictsCarryTheCurrentEntity checks that a revision conflict
// over a group or an organization returns the stored one in its own
// member, and no task.
func TestGroupConflictsCarryTheCurrentEntity(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root, _ := newGroups(c)
	o := newOrganization(c)
	g := &fakeGroups{err: &application.RevisionConflictError{Expected: 2, Current: root}}
	p := groupsPeer(c, g)
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","expected_revision":2`

	r := p.call(1, ipc.MethodGroupsUpdate, jsontext.Value(`{`+change+`,"id":"`+groupA+`","name":"Office"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	want := ipc.GroupOf(root)
	c.Check(r.Error.Data.CurrentGroup, qt.DeepEquals, &want)
	c.Check(r.Error.Data.Current, qt.IsNil)
	c.Check(r.Error.Data.CurrentOrganization, qt.IsNil)

	g.set(func(g *fakeGroups) {
		g.err = &application.RevisionConflictError{Expected: 2, Current: application.OrganizationEntity{Organization: o}}
	})
	r = p.call(2, ipc.MethodOrganizationsRename, jsontext.Value(`{`+change+`,"id":"`+orgA+`","name":"Acme Corp"}`))
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	wantOrg := ipc.OrganizationOf(o)
	c.Check(r.Error.Data.CurrentOrganization, qt.DeepEquals, &wantOrg)
	c.Check(r.Error.Data.CurrentGroup, qt.IsNil)
}

// TestGroupListsKeepTheServiceOrder checks that the lists pass the
// include_archived member on and keep the order the command layer
// returns, and that an empty list is an empty array.
func TestGroupListsKeepTheServiceOrder(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	root, sub := newGroups(c)
	g := &fakeGroups{}
	p := groupsPeer(c, g)
	ws := mustParse(c, wsID, domain.ParseWorkspaceID)

	r := p.call(1, ipc.MethodGroupsList, jsontext.Value(`{"workspace_id":"`+wsID+`"}`))
	c.Assert(string(r.Result), qt.Equals, `{"groups":[]}`)
	c.Assert(g.command(), qt.Equals, application.ListGroups{Workspace: ws})

	g.set(func(g *fakeGroups) { g.list = []application.GroupEntity{root, sub} })
	groups := result[ipc.ListGroupsResult](c, p.call(2, ipc.MethodGroupsList,
		jsontext.Value(`{"workspace_id":"`+wsID+`","include_archived":true}`)))
	c.Assert(g.command(), qt.Equals, application.ListGroups{Workspace: ws, IncludeArchived: true})
	c.Assert(groups.Groups, qt.DeepEquals, []ipc.Group{ipc.GroupOf(root), ipc.GroupOf(sub)})

	r = p.call(3, ipc.MethodOrganizationsList, jsontext.Value(`{"workspace_id":"`+wsID+`"}`))
	c.Assert(string(r.Result), qt.Equals, `{"organizations":[]}`)
	c.Assert(g.command(), qt.Equals, ws)

	acme := newOrganization(c)
	g.set(func(g *fakeGroups) { g.orgs = []domain.Organization{acme} })
	orgs := result[ipc.ListOrganizationsResult](c, p.call(4, ipc.MethodOrganizationsList, jsontext.Value(`{"workspace_id":"`+wsID+`"}`)))
	c.Assert(orgs.Organizations, qt.DeepEquals, []ipc.Organization{ipc.OrganizationOf(acme)})
}
