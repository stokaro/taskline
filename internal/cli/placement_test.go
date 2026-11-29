package cli_test

import (
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// placementHarness serves a fake core with the fake group service, and
// creates the organization Acme, the root group Work of Acme with the
// subgroup Clients, and the root group Home, in that order of IDs. A list
// fits on one page, so the transcript holds no cursors.
func placementHarness(c *qt.C) (h *harness, f *fakeCore, g *fakeGroups) {
	c.Helper()
	h, f, g = newHarness(c), newFakeCore(c), newFakeGroups(c)
	f.GroupService, f.defaultPage = g, 100
	h.serve(f)
	h.ok("org", "add", "Acme")
	h.ok("group", "add", "--org", fakeID(c, 1), "Work")
	h.ok("group", "add", "--parent", fakeID(c, 2), "Clients")
	h.ok("group", "add", "Home")
	return h, f, g
}

// addTask creates a task in group, the zero ID for Inbox, last in its
// list, and returns its ID.
func addTask(c *qt.C, f *fakeCore, n int, title string, group domain.GroupID) string {
	c.Helper()
	res, err := f.CreateTask(c.Context(), application.Actor{}, application.CreateTask{
		Workspace: f.workspaces[0], Key: must(c, key(c, 200+n), domain.ParseIdempotencyKey), Title: title, Group: group,
	})
	c.Assert(err, qt.IsNil)
	return res.Task().ID().String()
}

// TestPlacementTranscript runs the commands that place tasks, list them in
// manual order and delete groups through the protocol against the fake
// core, and compares what a user sees with testdata/placement.golden. Run
// it with -update after a deliberate change of the output.
func TestPlacementTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	work, clients, home := fakeID(c, 2), fakeID(c, 3), fakeID(c, 4)
	call := addTask(c, f, 1, "Call Ivana", domain.GroupID{})
	rent := addTask(c, f, 2, "Pay rent", domain.GroupID{})
	report := addTask(c, f, 3, "Draft report", must(c, work, domain.ParseGroupID))
	contract := addTask(c, f, 4, "Renew contract", must(c, clients, domain.ParseGroupID))
	const missing = "7a1c0000-5555-4222-8333-444455556666"

	script := [][]string{
		{"task", "add", "--group", work, "Plan", "the", "week"},
		{"task", "add", "--group", work, "--first", "Read", "mail"},
		{"task", "add", "--after", call, "Between"},
		{"task", "add", "--group", missing, "Orphan"},
		{"task", "add", "--first", "--after", call, "Both"},
		{"task", "add", "--group", "", "Empty"},
		{"task", "list", "--inbox", "--manual"},
		{"task", "list", "--group", work, "--manual"},
		{"task", "list", "--group", work, "--subgroups"},
		{"task", "list", "--inbox", "--group", work},
		{"task", "move", "--group", home, call},
		{"task", "move", "--inbox", "--first", rent},
		{"task", "move", "--group", work, "--after", report, "--revision", "1", contract},
		{"task", "move", "--group", work, "--after", rent, report},
		{"task", "move", call},
		{"task", "move", "--group", home, "--inbox", call},
		{"task", "move", "--json", "--group", clients, "--first", rent},
		{"task", "list", "--inbox", "--manual"},
		{"group", "delete", "--inbox", work},
		{"group", "delete", work},
		{"group", "delete", "--move-tasks-to", work, "--inbox", clients},
		{"group", "delete", "--move-tasks-to", home, clients},
		{"group", "delete", "--inbox", work},
		{"task", "list", "--group", home, "--manual"},
		{"task", "list", "--inbox", "--manual"},
		{"group", "list"},
	}
	// The fake services' IDs and times are fixed, so the transcript is too.
	matchGolden(c, "placement.golden", h.transcript(script))
}

// TestPlacementCommandsSendTheirRequests checks what each command sends:
// the group, the placement, the list and its order, the destination of a
// group's tasks, and that a command whose flags are wrong sends nothing.
func TestPlacementCommandsSendTheirRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, g := placementHarness(c)
	work, clients, home := fakeID(c, 2), fakeID(c, 3), fakeID(c, 4)
	workID, homeID := must(c, work, domain.ParseGroupID), must(c, home, domain.ParseGroupID)
	call := addTask(c, f, 1, "Call Ivana", domain.GroupID{})
	callID := must(c, call, domain.ParseTaskID)

	h.ok("task", "add", "Inbox", "last")
	h.ok("task", "add", "--group", work, "--first", "Work", "first")
	h.ok("task", "add", "--after", call, "After", "call")
	creates := f.creates[1:]
	c.Assert(creates, qt.HasLen, 3)
	c.Check(creates[0].Group.IsZero(), qt.IsTrue)
	c.Check(creates[0].After.IsZero(), qt.IsTrue, qt.Commentf("no placement flag places the task last"))
	c.Check(creates[1].Group, qt.Equals, workID)
	c.Check(creates[1].After.Cleared(), qt.IsTrue, qt.Commentf("--first sends a null after_id"))
	after, ok := creates[2].After.Value()
	c.Check(ok, qt.IsTrue)
	c.Check(after, qt.Equals, callID)

	h.lookedUp(1, "task", "move", "--group", home, call)
	h.ok("task", "move", "--revision", "2", "--inbox", "--first", call)
	c.Assert(f.moves, qt.HasLen, 2)
	c.Check(f.moves[0].ID, qt.Equals, callID)
	c.Check(f.moves[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Check(f.moves[0].Group, qt.Equals, homeID)
	c.Check(f.moves[0].After.IsZero(), qt.IsTrue)
	c.Check(f.moves[1].ExpectedRevision, qt.Equals, domain.Revision(2))
	c.Check(f.moves[1].Group.IsZero(), qt.IsTrue, qt.Commentf("--inbox sends a null group_id"))
	c.Check(f.moves[1].After.Cleared(), qt.IsTrue)

	lists := len(f.lists)
	h.ok("task", "list", "--inbox", "--manual")
	h.ok("task", "list", "--group", work, "--subgroups")
	h.ok("task", "list")
	c.Assert(f.lists[lists:], qt.HasLen, 3)
	got := f.lists[lists:]
	c.Check([...]any{got[0].Inbox, got[0].Group.IsZero(), got[0].Subgroups, got[0].Order}, qt.Equals,
		[...]any{true, true, false, application.OrderManual})
	c.Check([...]any{got[1].Inbox, got[1].Group, got[1].Subgroups, got[1].Order}, qt.Equals,
		[...]any{false, workID, true, application.ListOrder("")})
	c.Check([...]any{got[2].Inbox, got[2].Group.IsZero(), got[2].Subgroups, got[2].Order}, qt.Equals,
		[...]any{false, true, false, application.ListOrder("")}, qt.Commentf("the default order is the server's"))

	h.lookedUp(1, "group", "delete", "--move-tasks-to", home, clients)
	h.ok("group", "delete", "--revision", "1", "--inbox", work)
	c.Assert(g.deletes, qt.HasLen, 2)
	c.Check(g.deletes[0].MoveTasksTo, qt.Equals, homeID)
	c.Check(g.deletes[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Check(g.deletes[1].ID, qt.Equals, workID)
	c.Check(g.deletes[1].MoveTasksTo.IsZero(), qt.IsTrue, qt.Commentf("--inbox sends a null move_tasks_to"))

	// The command line is checked before anything is sent.
	sent := len(f.creates) + len(f.moves) + len(f.lists) + len(g.deletes)
	for _, args := range [][]string{
		{"task", "add", "--first", "--after", call, "Both"},
		{"task", "move", call},
		{"task", "move", "--group", home, "--inbox", call},
		{"task", "move", "--first", "--after", call, "--inbox", call},
		{"task", "list", "--inbox", "--group", work},
		{"group", "delete", home},
		{"group", "delete", "--move-tasks-to", work, "--inbox", home},
	} {
		c.Check(h.fails(args...), qt.Not(qt.Equals), "", qt.Commentf("taskline %v", args))
	}
	// An empty ID would read on the wire as the flag left out.
	for _, tc := range []struct {
		flag string
		args []string
	}{
		{"group", []string{"task", "add", "--group", "", "Inbox"}},
		{"after", []string{"task", "add", "--after", "", "Last"}},
		{"group", []string{"task", "move", "--revision", "1", "--group", "", call}},
		{"after", []string{"task", "move", "--revision", "1", "--inbox", "--after", "", call}},
		{"group", []string{"task", "list", "--group", ""}},
		{"move-tasks-to", []string{"group", "delete", "--revision", "1", "--move-tasks-to", "", home}},
	} {
		c.Check(h.fails(tc.args...), qt.Equals, "taskline: --"+tc.flag+": the flag needs an ID; leave it out instead\n",
			qt.Commentf("taskline %v", tc.args))
	}
	c.Check(len(f.creates)+len(f.moves)+len(f.lists)+len(g.deletes), qt.Equals, sent)
}

// cappedCore answers a group delete as the command layer does when the
// group had more tasks than a result names: the affected list is cut and
// says so.
type cappedCore struct{ *fakeCore }

func (c cappedCore) DeleteGroup(
	ctx context.Context, actor application.Actor, cmd application.DeleteGroup,
) (application.MutationResult, error) {
	res, err := c.fakeCore.DeleteGroup(ctx, actor, cmd)
	res.AffectedTruncated = true
	return res, err
}

// TestACappedDeleteSaysTheCountIsALowerBound deletes a group whose result
// names fewer tasks than the delete moved: the summary counts one more
// than the result names, as a lower bound, and the JSON result carries
// the flag.
func TestACappedDeleteSaysTheCountIsALowerBound(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, g := newHarness(c), newFakeCore(c), newFakeGroups(c)
	f.GroupService = g
	h.serve(cappedCore{f})
	h.ok("group", "add", "Old")
	h.ok("group", "add", "New")
	old := fakeID(c, 1)
	for i := range 2 {
		addTask(c, f, i, "Task", must(c, old, domain.ParseGroupID))
	}
	c.Assert(h.ok("group", "delete", "--revision", "1", "--inbox", old), qt.Matches,
		old+` "Old", personal, deleted, at least 3 tasks changed, revision 1 -> 2 \(applied\)\n`)
	h.ok("group", "add", "Older")
	older := fakeID(c, 3)
	res := decode[ipc.MutationResult](c, h.ok("group", "delete", "--json", "--revision", "1", "--move-tasks-to", fakeID(c, 2), older))
	c.Assert(res.AffectedTruncated, qt.IsTrue)
}
