package cli_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestTaskSearch: the words of the command line are the query, the flags
// its filters, and the hits print in the core's order with the field that
// matched.
func TestTaskSearch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)

	c.Assert(h.ok("task", "search", "Seeded"), qt.Equals, "ID  STATUS  REVISION  MATCH  TITLE\n")
	c.Assert(h.ok("task", "search", "--json", "Seeded"), qt.Equals, "{\n  \"tasks\": []\n}\n")

	ids := seed(c, f, 2)
	c.Assert(h.ok("task", "search", "Seeded"), qt.Equals, "ID                                    STATUS  REVISION  MATCH  TITLE\n"+
		ids[0]+"  open    1         title  Seeded A\n"+
		ids[1]+"  open    1         title  Seeded B\n")
	got := decode[ipc.SearchTasksResult](c, h.ok("task", "search", "--json", "Seeded", "B"))
	c.Assert(got.Tasks, qt.HasLen, 1)
	c.Assert([]any{got.Tasks[0].ID, got.Tasks[0].MatchedField}, qt.DeepEquals, []any{ids[1], ipc.SearchField("title")})

	group, org := "cccccccc-0000-4000-8000-000000000001", "dddddddd-0000-4000-8000-000000000001"
	h.ok("task", "search", "--archived", "--status", "open,waiting", "--group", group, "--subgroups", "--org", org,
		"--limit", "7", "Seeded")
	last := f.searches[len(f.searches)-1]
	idOpts := cmpopts.EquateComparable(domain.WorkspaceID{}, domain.GroupID{}, domain.OrganizationID{})
	c.Assert(last, qt.CmpEquals(idOpts), application.SearchTasks{
		Workspace: f.workspaces[0], Query: "Seeded", Statuses: []domain.Status{domain.StatusOpen, domain.StatusWaiting},
		Group: must(c, group, domain.ParseGroupID), Subgroups: true, Organization: must(c, org, domain.ParseOrganizationID),
		Archived: true, Limit: 7,
	})
	c.Assert(f.searches[3].Query, qt.Equals, "Seeded B", qt.Commentf("the words are joined with spaces"))

	c.Assert(h.fails("task", "search"), qt.Equals, "taskline: requires at least 1 arg(s), only received 0\n")
	c.Assert(h.fails("task", "search", "--group=", "x"), qt.Equals, "taskline: --group: the flag needs an ID; leave it out instead\n")
	c.Assert(h.fails("task", "search", "--org", "bogus", "x"), qt.Matches, `taskline: .*\(validation_failed\)\n`)
}
