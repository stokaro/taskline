package main_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestAssignmentThroughTheSocket assigns organizations and changes an
// organization's setting with the CLI against a core subprocess and its
// store: an explicit organization survives a move, inherit takes the new
// group's, a repeat changes nothing, and the setting is listed.
func TestAssignmentThroughTheSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	w.core()

	acme := decode[ipc.MutationResult](c, w.ok("org", "add", "--json", "Acme")).Organization
	c.Assert(acme, qt.IsNotNil)
	c.Assert(acme.PersonalSourcesAllowed, qt.IsFalse, qt.Commentf("a new organization keeps personal sources out"))
	work := decode[ipc.MutationResult](c, w.ok("group", "add", "--json", "--org", acme.ID, "Work")).Group
	home := decode[ipc.MutationResult](c, w.ok("group", "add", "--json", "Home")).Group

	task := decode[ipc.MutationResult](c, w.ok("task", "add", "--json", "--group", home.ID, "--org", acme.ID, "Renew", "contract")).Task
	c.Assert([]any{task.OrganizationAssignment, task.OrganizationID, task.EffectiveOrganizationID}, qt.DeepEquals,
		[]any{ipc.OrganizationAssignment("explicit"), acme.ID, acme.ID})

	personal := decode[ipc.MutationResult](c, w.ok("task", "org", "--json", "--revision", "1", "--personal", task.ID)).Task
	c.Assert([]any{personal.Revision, personal.OrganizationID, personal.EffectiveOrganizationID}, qt.DeepEquals, []any{int64(2), "", ""})
	again := decode[ipc.MutationResult](c, w.ok("task", "org", "--json", "--revision", "2", "--personal", task.ID))
	c.Assert([]any{again.Outcome, again.Task.Revision}, qt.DeepEquals, []any{ipc.Outcome("unchanged"), int64(2)})

	moved := decode[ipc.MutationResult](c, w.ok("task", "move", "--json", "--revision", "2", "--group", work.ID, task.ID)).Task
	c.Assert(moved.EffectiveOrganizationID, qt.Equals, "", qt.Commentf("a personal task stays personal in a group of Acme"))
	inherited := decode[ipc.MutationResult](c, w.ok("task", "org", "--json", "--revision", "3", "--inherit", task.ID)).Task
	c.Assert([]any{inherited.OrganizationAssignment, inherited.EffectiveOrganizationID}, qt.DeepEquals,
		[]any{ipc.OrganizationAssignment("inherited"), acme.ID})

	// A reset to inherit removes the organization's override, but its
	// edge records the change, so a stale request that sets the
	// organization conflicts on it (docs/api-and-mcp.md).
	_, errOut, code := w.run("task", "org", "--revision", "3", "--org", acme.ID, task.ID)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: tasks.assign_organization: expected revision 3, but the task is at revision 4 "+
		"(revision_conflict)\nchanged since that revision: organization\n")
	// An explicit assignment after revision 4 changed the organization,
	// which the stale request sets too, so the conflict names it.
	w.ok("task", "org", "--revision", "4", "--org", acme.ID, task.ID)
	_, errOut, code = w.run("task", "org", "--revision", "4", "--personal", task.ID)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: tasks.assign_organization: expected revision 4, but the task is at revision 5 "+
		"(revision_conflict)\nchanged since that revision: organization\n")

	allowed := decode[ipc.MutationResult](c, w.ok("org", "set", "--json", "--revision", "1", "--personal-sources", "allow", acme.ID))
	c.Assert(allowed.Organization, qt.IsNotNil)
	c.Assert([]any{allowed.Organization.PersonalSourcesAllowed, allowed.Organization.Revision}, qt.DeepEquals, []any{true, int64(2)})
	orgs := decode[ipc.ListOrganizationsResult](c, w.ok("org", "list", "--json"))
	c.Assert(orgs.Organizations, qt.HasLen, 1)
	c.Assert(orgs.Organizations[0].PersonalSourcesAllowed, qt.IsTrue)
	c.Assert(w.ok("org", "list"), qt.Matches, `ID +REVISION +PERSONAL SOURCES +NAME\n`+acme.ID+` +2 +allowed +Acme\n`)
}
