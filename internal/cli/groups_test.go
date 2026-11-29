package cli_test

import (
	"context"
	"testing"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// fakeID returns the n-th ID the fake group service generates; the
// organizations and groups share the sequence.
func fakeID(c *qt.C, n int) string {
	c.Helper()
	s := ids.NewSequence("fake-groups")
	var u uuid.UUID
	for range n {
		var err error
		u, err = s.NewUUID()
		c.Assert(err, qt.IsNil)
	}
	return u.String()
}

// groupsHarness serves the fake core with the fake group service.
func groupsHarness(c *qt.C) (*harness, *fakeGroups) {
	c.Helper()
	h := newHarness(c)
	f := newFakeCore(c)
	g := newFakeGroups(c)
	f.GroupService = g
	h.serve(f)
	return h, g
}

// TestGroupsTranscript runs the org and group commands through the
// protocol against the fake core and compares what a user sees, output
// and errors, with testdata/groups.golden. Run it with -update after a
// deliberate change of the output.
func TestGroupsTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, _ := groupsHarness(c)
	// The refused duplicate organization takes the third ID.
	acme, globex := fakeID(c, 1), fakeID(c, 2)
	work, clients, home, errands, bills := fakeID(c, 4), fakeID(c, 5), fakeID(c, 6), fakeID(c, 7), fakeID(c, 8)
	const missing = "7a1c0000-5555-4222-8333-444455556666"

	script := [][]string{
		{"org", "add", "Acme", "Corp"},
		{"org", "add", "Globex"},
		{"org", "add", "acme", "corp"},
		{"org", "list"},
		{"org", "rename", globex, "Globex", "Inc"},
		{"org", "rename", "--revision", "1", globex, "Initech"},
		{"org", "rename", missing, "Nobody"},
		{"group", "add", "--org", acme, "Work"},
		{"group", "add", "--parent", work, "Clients"},
		{"group", "add", "Home"},
		{"group", "add", "--parent", home, "Errands"},
		{"group", "add", "--parent", home, "--first", "Bills"},
		{"group", "add", "--parent", clients, "Too", "deep"},
		{"group", "add", "--parent", missing, "Orphan"},
		{"group", "add", "--parent", home, "--first", "--after", bills, "Both"},
		{"group", "list"},
		{"group", "rename", errands, "Chores"},
		{"group", "rename", "--json", bills, "Bills", "due"},
		{"group", "set-org", clients, globex},
		{"group", "set-org", "--none", clients},
		{"group", "set-org", clients},
		{"group", "set-org", "--none", clients, acme},
		{"group", "move", clients},
		{"group", "move", "--parent", work, home},
		{"group", "move", "--parent", home, "--after", bills, clients},
		{"group", "move", "--root", errands},
		{"group", "archive", home},
		{"group", "add", "--parent", home, "Late"},
		{"group", "list"},
		{"group", "list", "--archived"},
		{"group", "unarchive", "--revision", "1", home},
		{"group", "unarchive", "--revision", "2", home},
		{"group", "rename", missing, "Nothing"},
		{"org", "list", "--json"},
	}
	// The fake service's IDs and times are fixed, so the transcript is too.
	matchGolden(c, "groups.golden", h.transcript(script))
}

// TestGroupCommandsSendTheirRequests checks what each command sends: the
// looked-up or given revision, the parent, the organization and the
// placement, and that a command whose flags are wrong sends nothing.
func TestGroupCommandsSendTheirRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, g := groupsHarness(c)
	acme := fakeID(c, 1)
	work, home, errands, calls := fakeID(c, 2), fakeID(c, 3), fakeID(c, 4), fakeID(c, 5)
	acmeID := must(c, acme, domain.ParseOrganizationID)
	workID, homeID := must(c, work, domain.ParseGroupID), must(c, home, domain.ParseGroupID)
	errandsID, callsID := must(c, errands, domain.ParseGroupID), must(c, calls, domain.ParseGroupID)

	h.ok("org", "add", "Acme")
	h.ok("group", "add", "--org", acme, "Work")
	h.ok("group", "add", "--first", "Home")
	h.ok("group", "add", "--parent", work, "Errands")
	h.ok("group", "add", "--parent", work, "--after", errands, "Calls")
	c.Assert(g.creates, qt.HasLen, 4)
	c.Check(g.creates[0].Organization, qt.Equals, acmeID)
	c.Check(g.creates[0].Parent.IsZero(), qt.IsTrue)
	c.Check(g.creates[0].After.IsZero(), qt.IsTrue, qt.Commentf("no placement flag places the group last"))
	c.Check(g.creates[1].After.Cleared(), qt.IsTrue, qt.Commentf("--first sends a null after_id"))
	c.Check(g.creates[2].Parent, qt.Equals, workID)
	c.Check(g.creates[2].Organization.IsZero(), qt.IsTrue)
	after, ok := g.creates[3].After.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(after, qt.Equals, errandsID)

	h.lookedUp(1, "org", "rename", acme, "Acme", "Corp")
	h.ok("group", "set-org", "--revision", "1", errands, acme)
	h.lookedUp(2, "group", "set-org", "--none", errands)
	h.lookedUp(3, "group", "rename", errands, "Chores", "and", "more")
	c.Assert(g.renames, qt.HasLen, 1)
	c.Check(g.renames[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Check(g.renames[0].Name, qt.Equals, "Acme Corp")
	c.Assert(g.updates, qt.HasLen, 3)
	org, ok := g.updates[0].Patch.Organization.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(org, qt.Equals, acmeID)
	c.Check(g.updates[0].Patch.Name.IsZero(), qt.IsTrue)
	c.Check(g.updates[1].ExpectedRevision, qt.Equals, domain.Revision(2))
	c.Check(g.updates[1].Patch.Organization.Cleared(), qt.IsTrue, qt.Commentf("--none sends a null organization_id"))
	name, ok := g.updates[2].Patch.Name.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(name, qt.Equals, "Chores and more")
	c.Check(g.updates[2].Patch.Organization.IsZero(), qt.IsTrue)

	h.lookedUp(4, "group", "move", "--root", errands)
	h.lookedUp(1, "group", "move", "--parent", home, "--first", calls)
	c.Assert(g.moves, qt.HasLen, 2)
	c.Check(g.moves[0].ID, qt.Equals, errandsID)
	c.Check(g.moves[0].Parent.IsZero(), qt.IsTrue, qt.Commentf("--root sends a null parent_id"))
	c.Check(g.moves[0].After.IsZero(), qt.IsTrue)
	c.Check(g.moves[1].ID, qt.Equals, callsID)
	c.Check(g.moves[1].Parent, qt.Equals, homeID)
	c.Check(g.moves[1].After.Cleared(), qt.IsTrue)

	h.lookedUp(1, "group", "archive", home)
	// The ordinary list leaves out an archived group, so the lookup reads
	// the list that includes it.
	h.lookedUp(2, "group", "unarchive", home)
	c.Assert(g.archives, qt.HasLen, 1)
	c.Check(g.archives[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Assert(g.unarchives, qt.HasLen, 1)
	c.Check(g.unarchives[0].ExpectedRevision, qt.Equals, domain.Revision(2))

	lists := len(g.lists)
	h.ok("group", "list")
	h.ok("group", "list", "--archived")
	c.Assert(g.lists[lists:], qt.HasLen, 2)
	for i, archived := range []bool{false, true} {
		c.Check(g.lists[lists+i].Workspace, qt.Equals, g.ws)
		c.Check(g.lists[lists+i].IncludeArchived, qt.Equals, archived)
	}

	// The command line is checked before anything is sent.
	sent := len(g.creates) + len(g.updates) + len(g.moves) + len(g.lists)
	for _, args := range [][]string{
		{"group", "add", "--first", "--after", home, "Both"},
		{"group", "set-org", errands},
		{"group", "set-org", "--none", errands, acme},
		{"group", "move", errands},
		{"group", "move", "--root", "--parent", home, errands},
		{"group", "rename", "--revision", "0", errands, "Zero"},
		{"org", "rename", acme},
	} {
		c.Check(h.fails(args...), qt.Not(qt.Equals), "", qt.Commentf("taskline %v", args))
	}
	// An empty ID would read on the wire as the flag left out.
	for _, tc := range []struct {
		flag string
		args []string
	}{
		{"parent", []string{"group", "add", "--parent", "", "Root"}},
		{"org", []string{"group", "add", "--org", "", "Personal"}},
		{"after", []string{"group", "add", "--after", "", "Last"}},
		{"parent", []string{"group", "move", "--revision", "1", "--parent", "", errands}},
		{"after", []string{"group", "move", "--revision", "1", "--root", "--after", "", errands}},
	} {
		c.Check(h.fails(tc.args...), qt.Equals, "taskline: --"+tc.flag+": the flag needs an ID; leave it out instead\n",
			qt.Commentf("taskline %v", tc.args))
	}
	c.Check(len(g.creates)+len(g.updates)+len(g.moves)+len(g.lists), qt.Equals, sent)
}

// prunedGroups answers a group create and an organization rename as
// replays whose stored results were pruned: the receipt names the entity
// and the revision it left, but carries no entity.
type prunedGroups struct{ *fakeGroups }

func (p prunedGroups) CreateGroup(
	ctx context.Context, actor application.Actor, cmd application.CreateGroup,
) (application.MutationResult, error) {
	res, err := p.fakeGroups.CreateGroup(ctx, actor, cmd)
	return prune(res), err
}

func (p prunedGroups) RenameOrganization(
	ctx context.Context, actor application.Actor, cmd application.RenameOrganization,
) (application.MutationResult, error) {
	res, err := p.fakeGroups.RenameOrganization(ctx, actor, cmd)
	return prune(res), err
}

func prune(res application.MutationResult) application.MutationResult {
	if g, ok := res.Entity.(application.GroupEntity); ok {
		res.Affected = []application.Affected{{Kind: application.KindGroup, ID: g.Group.ID().String(), Revision: g.Group.Revision()}}
	}
	if o, ok := res.Entity.(application.OrganizationEntity); ok {
		res.Affected = []application.Affected{
			{Kind: application.KindOrganization, ID: o.Organization.ID().String(), Revision: o.Organization.Revision()},
		}
	}
	res.Entity, res.Outcome, res.Replayed = nil, application.OutcomeAlreadyApplied, true
	return res
}

// TestAPrunedReplayNamesTheGroupOrOrganization replays a group create and
// an organization rename whose stored results were pruned: the output
// names the entity and the revisions from the receipt.
func TestAPrunedReplayNamesTheGroupOrOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	f.GroupService = prunedGroups{newFakeGroups(c)}
	h.serve(f)
	acme, work := fakeID(c, 1), fakeID(c, 2)

	c.Assert(h.ok("org", "add", "Acme"), qt.Equals, acme+` "Acme", revision 1 (applied)`+"\n")
	c.Assert(h.ok("org", "rename", "--revision", "1", acme, "Acme", "Corp"), qt.Equals, acme+", revision 1 -> 2 (already_applied)\n")
	c.Assert(h.ok("group", "add", "Work"), qt.Equals, work+", revision 1 (already_applied)\n")
}

// TestTablesEscapeBidiControls lists a title and names that hold every
// bidirectional formatting character. A table shows each one escaped, so
// it cannot reorder the rest of its row; the characters around them, the
// zero-width joiner and the Arabic marks next to U+061C included, are
// shown as they are. A result line quotes the name, and the JSON output
// keeps the text as it is.
func TestTablesEscapeBidiControls(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, _ := groupsHarness(c)
	acme, work := fakeID(c, 1), fakeID(c, 2)
	const (
		org   = "\u2067Acme\u202e Corp"
		group = "Wo\u200drk\u202a\u202b\u202c\u202d"
		title = "\u202ekrow \u061b\u061c\u061d \u200e\u200f \u2066\u2068\u2069 done"
	)

	c.Assert(h.ok("org", "add", org), qt.Equals, acme+` "\u2067Acme\u202e Corp", revision 1 (applied)`+"\n")
	c.Assert(h.ok("group", "add", group), qt.Equals, work+` "Wo\u200drk\u202a\u202b\u202c\u202d", personal, revision 1 (applied)`+"\n")
	h.ok("task", "add", title)

	c.Check(h.ok("org", "list"), qt.Matches, `ID +REVISION +PERSONAL SOURCES +NAME\n`+acme+` +1 +denied +\\u2067Acme\\u202e Corp\n`)
	c.Check(h.ok("group", "list"), qt.Matches,
		`ID +REVISION +ORGANIZATION +NAME\n`+work+` +1 +personal +Wo\x{200d}rk\\u202a\\u202b\\u202c\\u202d\n`)
	c.Check(h.ok("task", "list"), qt.Matches,
		`(?s)ID +STATUS +REVISION +TITLE\n.* \\u202ekrow \x{61b}\\u061c\x{61d} \\u200e\\u200f \\u2066\\u2068\\u2069 done\n`)

	c.Check(decode[ipc.ListOrganizationsResult](c, h.ok("org", "list", "--json")).Organizations[0].Name, qt.Equals, org)
	c.Check(decode[ipc.ListGroupsResult](c, h.ok("group", "list", "--json")).Groups[0].Name, qt.Equals, group)
	c.Check(decode[ipc.ListTasksResult](c, h.ok("task", "list", "--json")).Tasks[0].Title, qt.Equals, title)
}

// TestGroupResultsAreJSON checks that --json prints the protocol's result
// and list as they are.
func TestGroupResultsAreJSON(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, _ := groupsHarness(c)
	acme, work := fakeID(c, 1), fakeID(c, 2)

	org := decode[ipc.MutationResult](c, h.ok("org", "add", "--json", "Acme"))
	c.Assert(org.Organization, qt.IsNotNil)
	c.Check(org.Organization.ID, qt.Equals, acme)
	c.Check(org.Group, qt.IsNil)

	created := decode[ipc.MutationResult](c, h.ok("group", "add", "--json", "--org", acme, "Work"))
	c.Assert(created.Group, qt.IsNotNil)
	c.Check(created.Group.ID, qt.Equals, work)
	c.Check(created.Group.EffectiveOrganizationID, qt.Equals, acme)

	sub := decode[ipc.MutationResult](c, h.ok("group", "add", "--json", "--parent", work, "Clients"))
	c.Assert(sub.Group, qt.IsNotNil)
	c.Check(sub.Group.OrganizationID, qt.Equals, "")
	c.Check(sub.Group.EffectiveOrganizationID, qt.Equals, acme, qt.Commentf("a subgroup inherits its root group's"))

	list := decode[ipc.ListGroupsResult](c, h.ok("group", "list", "--json"))
	c.Assert(list.Groups, qt.HasLen, 2)
	c.Check(list.Groups[0].ID, qt.Equals, work)
	c.Check(list.Groups[1].ParentID, qt.Equals, work)

	orgs := decode[ipc.ListOrganizationsResult](c, h.ok("org", "list", "--json"))
	c.Assert(orgs.Organizations, qt.HasLen, 1)
	c.Check(orgs.Organizations[0].Name, qt.Equals, "Acme")
}
