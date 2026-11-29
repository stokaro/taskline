package cli_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// TestAssignmentTranscript runs the commands that set a task's
// organization and an organization's settings through the protocol
// against the fake core, and compares what a user sees with
// testdata/assignment.golden. Run it with -update after a deliberate
// change of the output.
func TestAssignmentTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	acme, work, home := fakeID(c, 1), fakeID(c, 2), fakeID(c, 4)
	call := addTask(c, f, 1, "Call Ivana", domain.GroupID{})
	report := addTask(c, f, 2, "Draft report", must(c, work, domain.ParseGroupID))
	const missing = "7a1c0000-5555-4222-8333-444455556666"

	script := [][]string{
		{"task", "add", "--org", acme, "Renew", "contract"},
		{"task", "add", "--group", work, "--personal", "Book", "a", "dentist"},
		{"task", "add", "--org", missing, "Orphan"},
		{"task", "add", "--org", acme, "--personal", "Both"},
		{"task", "add", "--org", "", "Empty"},
		{"task", "org", "--org", acme, call},
		{"task", "org", "--personal", "--revision", "1", report},
		{"task", "org", "--inherit", "--revision", "2", report},
		{"task", "org", "--inherit", "--revision", "2", report},
		{"task", "org", "--org", missing, call},
		{"task", "org", call},
		{"task", "org", "--org", acme, "--inherit", call},
		{"task", "org", "--org", "", call},
		{"task", "move", "--group", home, call},
		{"task", "org", "--json", "--personal", call},
		{"org", "set", "--personal-sources", "allow", acme},
		{"org", "set", "--personal-sources", "allow", "--revision", "2", acme},
		{"org", "set", "--personal-sources", "deny", "--revision", "1", acme},
		{"org", "set", acme},
		{"org", "set", "--personal-sources", "sometimes", acme},
		{"org", "list"},
	}
	// The fake services' IDs and times are fixed, so the transcript is too.
	matchGolden(c, "assignment.golden", h.transcript(script))
}

// TestAssignmentCommandsSendTheirRequests checks what each command sends:
// the assignment of a new or an existing task, and the setting of an
// organization; a command whose flags are wrong sends nothing.
func TestAssignmentCommandsSendTheirRequests(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, g := placementHarness(c)
	acme := fakeID(c, 1)
	acmeID := must(c, acme, domain.ParseOrganizationID)
	call := addTask(c, f, 1, "Call Ivana", domain.GroupID{})

	h.ok("task", "add", "Plain")
	h.ok("task", "add", "--org", acme, "Assigned")
	h.ok("task", "add", "--personal", "Personal")
	creates := f.creates[1:]
	c.Assert(creates, qt.HasLen, 3)
	c.Check(creates[0].Organization, qt.Equals, domain.TaskOrganization{}, qt.Commentf("no flag takes the group's organization"))
	c.Check(creates[1].Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acmeID})
	c.Check(creates[2].Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit})

	h.lookedUp(1, "task", "org", "--org", acme, call)
	h.ok("task", "org", "--revision", "2", "--personal", call)
	h.ok("task", "org", "--revision", "3", "--inherit", call)
	c.Assert(f.assigns, qt.HasLen, 3)
	c.Check(f.assigns[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Check(f.assigns[0].Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acmeID})
	c.Check(f.assigns[1].Organization, qt.Equals, domain.TaskOrganization{Assignment: domain.AssignmentExplicit})
	c.Check(f.assigns[2].Organization, qt.Equals, domain.Inherited())
	c.Check(f.assigns[2].ExpectedRevision, qt.Equals, domain.Revision(3))

	h.lookedUp(1, "org", "set", "--personal-sources", "allow", acme)
	h.ok("org", "set", "--personal-sources", "deny", "--revision", "2", acme)
	c.Assert(g.orgUpdates, qt.HasLen, 2)
	c.Check(g.orgUpdates[0].ID, qt.Equals, acmeID)
	c.Check(g.orgUpdates[0].ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Check(g.orgUpdates[0].Patch, qt.Equals, domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(true)})
	c.Check(g.orgUpdates[1].Patch, qt.Equals, domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(false)})

	for _, args := range [][]string{
		{"task", "add", "--org", acme, "--personal", "Both"},
		{"task", "add", "--org", "", "Empty"},
		{"task", "org", call},
		{"task", "org", "--personal", "--inherit", call},
		{"task", "org", "--org", "", call},
		{"task", "org", "--revision", "0", "--inherit", call},
		{"org", "set", acme},
		{"org", "set", "--personal-sources", "", acme},
		{"org", "set", "--personal-sources", "ALLOW", acme},
	} {
		h.fails(args...)
	}
	c.Check(f.creates[1:], qt.HasLen, 3, qt.Commentf("a create with wrong flags reached the core"))
	c.Check(f.assigns, qt.HasLen, 3, qt.Commentf("an assignment with wrong flags reached the core"))
	c.Check(g.orgUpdates, qt.HasLen, 2, qt.Commentf("a settings change with wrong flags reached the core"))
}

// TestConflictsNameTheFieldsEditedSince: a revision conflict names the
// fields an edit changed since the revision the command expected, and a
// conflict without them adds nothing.
func TestConflictsNameTheFieldsEditedSince(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	call := addTask(c, f, 1, "Call Ivana", domain.GroupID{})

	c.Check(h.fails("task", "edit", "--revision", "2", "--title", "Call Ivana back", call), qt.Equals,
		"taskline: tasks.update: expected revision 2, but the task is at revision 1 (revision_conflict)\n")
	f.mu.Lock()
	f.conflicting = []string{"title", "urgency"}
	f.mu.Unlock()
	c.Check(h.fails("task", "edit", "--revision", "2", "--title", "Call Ivana back", call), qt.Equals,
		"taskline: tasks.update: expected revision 2, but the task is at revision 1 (revision_conflict)\n"+
			"changed since that revision: title, urgency\n")
}

// TestAssignedTaskKeepsItsOrganization: a task whose organization is set on
// it keeps it when it moves, and one that inherits takes the new group's.
func TestAssignedTaskKeepsItsOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	acme, work, home := fakeID(c, 1), fakeID(c, 2), fakeID(c, 4)
	report := addTask(c, f, 1, "Draft report", must(c, work, domain.ParseGroupID))
	plan := addTask(c, f, 2, "Plan the week", must(c, work, domain.ParseGroupID))
	h.ok("task", "org", "--revision", "1", "--org", acme, report)
	h.ok("task", "move", "--revision", "2", "--group", home, report)
	h.ok("task", "move", "--revision", "1", "--group", home, plan)

	effective := func(id string) domain.OrganizationID {
		c.Helper()
		res, err := f.GetTaskDetail(c.Context(), application.Actor{}, application.GetTask{
			Workspace: f.workspaces[0], ID: must(c, id, domain.ParseTaskID),
		})
		c.Assert(err, qt.IsNil)
		return res.Task.Organization
	}
	c.Check(effective(report), qt.Equals, must(c, acme, domain.ParseOrganizationID))
	c.Check(effective(plan).IsZero(), qt.IsTrue, qt.Commentf("the inherited organization follows the personal group"))
}
