package mcp_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// groupsAnswer mirrors a page of groups_list.
type groupsAnswer struct {
	Groups []struct {
		ID                      string `json:"id"`
		Name                    string `json:"name"`
		ParentID                string `json:"parent_id"`
		OrganizationID          string `json:"organization_id"`
		EffectiveOrganizationID string `json:"effective_organization_id"`
	} `json:"groups"`
	Organizations []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"organizations"`
	NextCursor string `json:"next_cursor"`
}

// ids returns the IDs of the groups and of the organizations of a page.
func (a groupsAnswer) ids() (groups, orgs []string) {
	for _, g := range a.Groups {
		groups = append(groups, g.ID)
	}
	for _, o := range a.Organizations {
		orgs = append(orgs, o.ID)
	}
	return groups, orgs
}

const (
	rootID  = "cccccccc-0000-4000-8000-000000000001"
	subID   = "cccccccc-0000-4000-8000-000000000002"
	homeID  = "cccccccc-0000-4000-8000-000000000003"
	orgID   = "dddddddd-0000-4000-8000-000000000001"
	otherWS = "6f1c2a8e-0000-4e5f-8a9b-0c1d2e3f4a5b"
)

// stamped fills the members of a group that groups_list leaves out.
func stamped(g ipc.Group) ipc.Group {
	g.WorkspaceID, g.Revision, g.SortKey, g.CreatedAt, g.CreatedBy, g.UpdatedAt, g.UpdatedBy = wsID, 1, "V", at, userID, at, userID
	return g
}

func organization(id, name string) ipc.Organization {
	return ipc.Organization{
		ID: id, WorkspaceID: wsID, Revision: 2, Name: name, CreatedAt: at, CreatedBy: userID, UpdatedAt: at, UpdatedBy: userID,
	}
}

// seedGroups gives the core a root group with an organization, its
// subgroup that inherits it, a personal root group, the organization, and
// an organization no group names.
func seedGroups(f *fakeCore) {
	f.groups = []ipc.Group{
		stamped(ipc.Group{ID: rootID, Name: "Work", OrganizationID: orgID, EffectiveOrganizationID: orgID}),
		stamped(ipc.Group{ID: subID, ParentID: rootID, Name: "Clients", EffectiveOrganizationID: orgID}),
		stamped(ipc.Group{ID: homeID, Name: "Home"}),
	}
	f.orgs = []ipc.Organization{organization(orgID, "Acme"), organization("dddddddd-0000-4000-8000-000000000009", "Zeta")}
}

// TestGroupsList checks that groups_list answers with the core's groups in
// their order and the organizations they name, each row with only its
// identity, name, parent and organizations, within its output schema,
// after reading the groups first and the organizations second.
func TestGroupsList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	b := start(c, core)

	empty := b.callTool(c, mcp.ToolGroupsList, nil)
	c.Assert(empty.IsError, qt.IsFalse, qt.Commentf("%s", text(c, empty)))
	c.Assert(text(c, empty), qt.Equals, `{"groups":[],"organizations":[]}`)

	core.set(seedGroups)
	ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"workspace_id": strings.ToUpper(wsID)})
	page := b.callTool(c, mcp.ToolGroupsList, nil)
	c.Assert(text(c, page), qt.Equals, `{"groups":[`+
		`{"id":"`+rootID+`","name":"Work","organization_id":"`+orgID+`","effective_organization_id":"`+orgID+`"},`+
		`{"id":"`+subID+`","name":"Clients","parent_id":"`+rootID+`","effective_organization_id":"`+orgID+`"},`+
		`{"id":"`+homeID+`","name":"Home"}],`+
		`"organizations":[{"id":"`+orgID+`","name":"Acme"}]}`)

	calls, _, _ := core.snapshot()
	ws := map[string]any{"workspace_id": wsID}
	c.Assert(calls, qt.DeepEquals, []call{
		{ipc.MethodGroupsList, ws},
		{ipc.MethodOrganizationsList, ws},
		{ipc.MethodGroupsList, ws},
		{ipc.MethodOrganizationsList, ws},
		{ipc.MethodGroupsList, ws},
		{ipc.MethodOrganizationsList, ws},
	}, qt.Commentf("the default workspace, then the given one lowercased; never include_archived"))
}

// pagedGroups gives the core five groups in sidebar order and four
// organizations by name: Acme for the first root group and, inherited,
// its subgroup; Beta for a subgroup of a personal root group; Cobalt for
// the last root group; and Delta for none.
func pagedGroups(f *fakeCore) {
	org := func(n int) string { return fmt.Sprintf("dddddddd-0000-4000-8000-%012d", n) }
	group := func(n int) string { return fmt.Sprintf("cccccccc-0000-4000-8000-%012d", n) }
	f.orgs = []ipc.Organization{
		organization(org(1), "Acme"), organization(org(2), "Beta"), organization(org(3), "Cobalt"),
		organization(org(4), "Delta"),
	}
	f.groups = []ipc.Group{
		stamped(ipc.Group{ID: group(1), Name: "Work", OrganizationID: org(1), EffectiveOrganizationID: org(1)}),
		stamped(ipc.Group{ID: group(2), ParentID: group(1), Name: "Clients", EffectiveOrganizationID: org(1)}),
		stamped(ipc.Group{ID: group(3), Name: "Home"}),
		stamped(ipc.Group{ID: group(4), ParentID: group(3), Name: "Club", OrganizationID: org(2), EffectiveOrganizationID: org(2)}),
		stamped(ipc.Group{ID: group(5), Name: "Lab", OrganizationID: org(3), EffectiveOrganizationID: org(3)}),
	}
}

// TestGroupsListPages walks the groups two at a time: each page follows
// the group the cursor names, carries only the organizations its groups
// name, and the last one has no cursor. Without a limit one page holds
// them all.
func TestGroupsListPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	core.set(pagedGroups)
	b := start(c, core)
	org := func(n int) string { return fmt.Sprintf("dddddddd-0000-4000-8000-%012d", n) }
	group := func(n int) string { return fmt.Sprintf("cccccccc-0000-4000-8000-%012d", n) }

	all := ok[groupsAnswer](c, b, mcp.ToolGroupsList, nil)
	groups, orgs := all.ids()
	c.Assert(groups, qt.DeepEquals, []string{group(1), group(2), group(3), group(4), group(5)})
	c.Assert(orgs, qt.DeepEquals, []string{org(1), org(2), org(3)})
	c.Assert(all.NextCursor, qt.Equals, "")

	var cursor string
	for i, want := range []struct{ groups, orgs []string }{
		{[]string{group(1), group(2)}, []string{org(1)}},
		{[]string{group(3), group(4)}, []string{org(2)}},
		{[]string{group(5)}, []string{org(3)}},
	} {
		args := map[string]any{"limit": 2}
		if cursor != "" {
			args["cursor"] = cursor
		}
		page := ok[groupsAnswer](c, b, mcp.ToolGroupsList, args)
		pageGroups, pageOrgs := page.ids()
		c.Assert(pageGroups, qt.DeepEquals, want.groups, qt.Commentf("page %d", i+1))
		c.Assert(pageOrgs, qt.DeepEquals, want.orgs, qt.Commentf("page %d", i+1))
		cursor = page.NextCursor
		c.Assert(cursor == "", qt.Equals, i == 2, qt.Commentf("page %d", i+1))
	}

	exact := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"limit": 5})
	c.Assert(exact.Groups, qt.HasLen, 5)
	c.Assert(exact.NextCursor, qt.Equals, "", qt.Commentf("a page that ends with the list has no cursor"))
	last := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"limit": 4})
	c.Assert(last.NextCursor, qt.Not(qt.Equals), "")
	end := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"cursor": last.NextCursor})
	groups, _ = end.ids()
	c.Assert(groups, qt.DeepEquals, []string{group(5)})
}

// TestGroupsListRefusesCursors checks the cursors and limits that
// groups_list refuses: a string it did not issue, one of another
// workspace, and one that follows a group the list no longer has.
func TestGroupsListRefusesCursors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := newCore(c, readOnly)
	core.set(pagedGroups)
	b := start(c, core)
	first := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"limit": 2})
	valid := first.NextCursor
	raw, err := base64.RawURLEncoding.DecodeString(valid)
	c.Assert(err, qt.IsNil)
	group := "cccccccc-0000-4000-8000-000000000002"
	c.Assert(string(raw), qt.Matches, "g2:"+wsID+":"+group+":[0-9a-f]{16}", qt.Commentf("the form the version names"))
	place := string(raw)[len(raw)-16:]

	encode := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, cursor := range map[string]string{
		"not base64":         "not a cursor!",
		"three fields":       encode("g2:" + wsID + ":" + group),
		"five fields":        encode("g2:" + wsID + ":" + group + ":" + place + ":x"),
		"another version":    encode("g3:" + wsID + ":" + group + ":" + place),
		"the old version":    encode("g1:" + wsID + ":" + group + ":" + place),
		"an old g1 cursor":   encode("g1:" + wsID + ":" + group),
		"a bad workspace":    encode("g2:" + strings.ToUpper(wsID) + ":" + group + ":" + place),
		"a bad group":        encode("g2:" + wsID + ":" + strings.ToUpper(group) + ":" + place),
		"a short place":      encode("g2:" + wsID + ":" + group + ":" + place[1:]),
		"a place not in hex": encode("g2:" + wsID + ":" + group + ":x" + place[1:]),
		// Hex digits the bridge never writes in upper case.
		"a respelled place": encode("g2:" + wsID + ":" + group + ":ABCDEF0123456789"),
	} {
		e := failed(c, b, mcp.ToolGroupsList, map[string]any{"cursor": cursor})
		c.Check(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", name))
		c.Check(e.Message, qt.Equals, "the cursor is not one groups_list issued; start the list again", qt.Commentf("%s", name))
		c.Check(e.Fields, qt.DeepEquals, []ipc.FieldError{{Field: "cursor", Reason: "invalid_value", Message: e.Message}})
	}

	calls, _, _ := core.snapshot()
	e := failed(c, b, mcp.ToolGroupsList, map[string]any{"cursor": valid, "workspace_id": otherWS})
	c.Assert(e.Message, qt.Equals, "the cursor belongs to the list of another workspace; start the list again")
	again, _, _ := core.snapshot()
	c.Assert(again, qt.HasLen, len(calls), qt.Commentf("a refused cursor reads nothing"))

	core.set(func(f *fakeCore) { f.groups = append(f.groups[:1], f.groups[2:]...) })
	e = failed(c, b, mcp.ToolGroupsList, map[string]any{"cursor": valid})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.Message, qt.Equals,
		"the group the cursor follows is no longer listed: it was archived or deleted since; start the list again")

	for _, limit := range []int{0, 51} {
		e = failed(c, b, mcp.ToolGroupsList, map[string]any{"limit": limit})
		c.Assert(e.Message, qt.Equals, "the limit must be from 1 to 50", qt.Commentf("limit %d", limit))
	}
}

const cursorGroupMoved = "the group the cursor follows moved since; start the list again"

// TestGroupsListRefusesAMovedCursorGroup moves the group that a cursor
// follows to the end and to the front between two pages. Resuming after
// it would skip the groups it passed or list them twice, so the next page
// fails and the agent starts again.
func TestGroupsListRefusesAMovedCursorGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	group := func(n int) string { return fmt.Sprintf("cccccccc-0000-4000-8000-%012d", n) }
	keys := domain.SpreadKeys(120)
	first, err := domain.KeyBetween("", keys[0])
	c.Assert(err, qt.IsNil)
	last, err := domain.KeyBetween(keys[len(keys)-1], "")
	c.Assert(err, qt.IsNil)
	for name, tc := range map[string]struct {
		key   domain.SortKey
		front bool
	}{
		"to the end":   {last, false},
		"to the front": {first, true},
	} {
		core := newCore(c, readOnly)
		core.set(func(f *fakeCore) {
			f.groups, f.orgs = nil, nil
			for i, key := range keys {
				g := stamped(ipc.Group{ID: group(i), Name: fmt.Sprintf("G%03d", i)})
				g.SortKey = string(key)
				f.groups = append(f.groups, g)
			}
		})
		b := start(c, core)
		page := ok[groupsAnswer](c, b, mcp.ToolGroupsList, nil)
		c.Assert(page.Groups[49].ID, qt.Equals, group(49))
		core.set(func(f *fakeCore) {
			g := f.groups[49]
			g.SortKey = string(tc.key)
			f.groups = slices.Delete(f.groups, 49, 50)
			if tc.front {
				f.groups = slices.Insert(f.groups, 0, g)
			} else {
				f.groups = append(f.groups, g)
			}
		})
		e := failed(c, b, mcp.ToolGroupsList, map[string]any{"cursor": page.NextCursor})
		c.Check(e.Code, qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", name))
		c.Check(e.Message, qt.Equals, cursorGroupMoved, qt.Commentf("%s", name))
		c.Check(e.Fields, qt.DeepEquals, []ipc.FieldError{{Field: "cursor", Reason: "invalid_value", Message: e.Message}})
	}
}

// TestGroupsListCursorFollowsItsGroup checks what a cursor that follows a
// subgroup survives: a rename of the subgroup and a new group before it
// leave it in its place, and the next page follows it. When its root
// group moves, the subgroup moves with it, and the next page fails.
func TestGroupsListCursorFollowsItsGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	group := func(n int) string { return fmt.Sprintf("cccccccc-0000-4000-8000-%012d", n) }
	core := newCore(c, readOnly)
	core.set(pagedGroups)
	b := start(c, core)
	page := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"limit": 2})
	ids, _ := page.ids()
	c.Assert(ids, qt.DeepEquals, []string{group(1), group(2)})

	core.set(func(f *fakeCore) {
		f.groups[1].Name = "Customers"
		admin := stamped(ipc.Group{ID: group(9), Name: "Admin"})
		admin.SortKey = "F"
		f.groups = append([]ipc.Group{admin}, f.groups...)
	})
	next := ok[groupsAnswer](c, b, mcp.ToolGroupsList, map[string]any{"limit": 2, "cursor": page.NextCursor})
	ids, _ = next.ids()
	c.Assert(ids, qt.DeepEquals, []string{group(3), group(4)})

	core.set(func(f *fakeCore) {
		work, clients := f.groups[1], f.groups[2]
		work.SortKey = "k"
		f.groups = append(slices.Delete(slices.Clone(f.groups), 1, 3), work, clients)
	})
	e := failed(c, b, mcp.ToolGroupsList, map[string]any{"limit": 2, "cursor": page.NextCursor})
	c.Assert(e.Message, qt.Equals, cursorGroupMoved)
}

// fullWorkspace gives the core a workspace at its limits: a root group
// and 499 subgroups, each group with an organization of its own, and 500
// organizations, every name 200 code points of name. A page after the
// first holds 50 subgroups, every row with its parent_id.
func fullWorkspace(name string) func(f *fakeCore) {
	return func(f *fakeCore) {
		f.groups, f.orgs = nil, nil
		for i := range domain.MaxGroups {
			id := fmt.Sprintf("dddddddd-ffff-4fff-bfff-%012d", i)
			f.orgs = append(f.orgs, organization(id, name))
			g := ipc.Group{ID: fmt.Sprintf("cccccccc-ffff-4fff-bfff-%012d", i), Name: name, OrganizationID: id, EffectiveOrganizationID: id}
			if i > 0 {
				g.ParentID = f.groups[0].ID
			}
			f.groups = append(f.groups, stamped(g))
		}
	}
}

// TestGroupsListPageBudget measures the text an agent reads for one page.
// A token covers at least one byte, so a page's bytes bound its tokens.
// The largest page holds 50 subgroups, each row with its parent_id, and
// their 50 organizations, every name 200 emoji of four bytes, and a
// cursor: 94,521 bytes, pinned exactly, so a member added to a row says
// what it costs. A page from a workspace of
// an ordinary size, 30 groups and three organizations with names of 20
// characters, takes 6,138 bytes; its budget of 6,500 keeps it well under
// 10,000 tokens.
func TestGroupsListPageBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	emoji := strings.Repeat("\U0001F600", domain.MaxNameLength)
	_, err := domain.NormalizeName(emoji)
	c.Assert(err, qt.IsNil)
	core := newCore(c, readOnly)
	core.set(fullWorkspace(emoji))
	b := start(c, core)
	first := ok[groupsAnswer](c, b, mcp.ToolGroupsList, nil)
	page := b.callTool(c, mcp.ToolGroupsList, map[string]any{"cursor": first.NextCursor})
	c.Assert(page.IsError, qt.IsFalse)
	largest := len(text(c, page))
	c.Assert(largest, qt.Equals, 94_521, qt.Commentf("the largest page"))

	core.set(func(f *fakeCore) {
		f.groups, f.orgs = nil, nil
		for i := range 3 {
			f.orgs = append(f.orgs, organization(fmt.Sprintf("dddddddd-0000-4000-8000-%012d", i), fmt.Sprintf("Organization name %02d", i)))
		}
		for i := range 30 {
			g := ipc.Group{ID: fmt.Sprintf("cccccccc-0000-4000-8000-%012d", i), Name: fmt.Sprintf("A group named %06d", i)}
			if i%3 == 0 {
				g.OrganizationID = f.orgs[i%9/3].ID
				g.EffectiveOrganizationID = g.OrganizationID
			} else {
				g.ParentID, g.EffectiveOrganizationID = f.groups[i-i%3].ID, f.groups[i-i%3].EffectiveOrganizationID
			}
			f.groups = append(f.groups, stamped(g))
		}
	})
	ordinary := len(text(c, b.callTool(c, mcp.ToolGroupsList, nil)))
	c.Assert(ordinary <= 6_500, qt.IsTrue, qt.Commentf("an ordinary page is %d bytes", ordinary))
}

// TestGroupsListNeedsBothLists checks that the bridge offers groups_list
// only to a session that may read both lists, and that a refusal of the
// first read is the tool's error, with no second read.
func TestGroupsListNeedsBothLists(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	groupsOnly := start(c, newCore(c, []string{ipc.MethodHello, ipc.MethodTasksList, ipc.MethodGroupsList}))
	c.Assert(groupsOnly.list(c), qt.DeepEquals, []string{mcp.ToolTasksList})

	core := newCore(c, readOnly)
	core.answer = func(_ context.Context, method string, _ map[string]any) (any, error) {
		return nil, refusal(method, ipc.CodeForbidden, "the MCP client does not have the scope")
	}
	b := start(c, core)
	e := failed(c, b, mcp.ToolGroupsList, nil)
	c.Assert(e.Code, qt.Equals, ipc.CodeForbidden)
	calls, _, _ := core.snapshot()
	c.Assert(calls, qt.HasLen, 1)
	c.Assert(calls[0].Method, qt.Equals, ipc.MethodGroupsList)

	e = failed(c, b, mcp.ToolGroupsList, map[string]any{"include_archived": true})
	c.Assert(e.Code, qt.Equals, ipc.CodeValidationFailed)
	c.Assert(e.Message, qt.Equals, "the tool does not take the argument include_archived")
}
