package application_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// record is the form notesOf gives a change record of kind and id whose
// revision rev the commit made or derived.
func record(kind, id string, rev int, op application.ChangeOp) string {
	return kind + ":" + id + "@" + strings.Repeat("+", rev) + ":" + string(op)
}

// TestGroupCommandsPublish runs every group and organization command and
// checks that a subscriber gets each commit through the path the task
// commands publish on: the commit's records under its sequence, with the
// derived record of a subgroup when its root group's organization changes.
// An unchanged command publishes nothing.
func TestGroupCommandsPublish(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	sub := e.subscribe("", 0)
	var seq int64
	next := func(refs ...string) {
		c.Helper()
		seq++
		c.Assert(notesOf(sub.Take()), noteCmp, []note{{seq: seq, refs: refs}})
	}
	const changed, derived = application.ChangeChanged, application.ChangeDerived
	group := func(g domain.Group, rev int, op application.ChangeOp) string {
		return record("group", g.ID().String(), rev, op)
	}

	acme := e.createOrg("Acme")
	next(record("organization", acme.ID().String(), 1, changed))
	res, err := e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: 1, Name: "Acme Synthetic",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	next(record("organization", acme.ID().String(), 2, changed))

	work := e.root("Work")
	next(group(work, 1, changed))
	clients := e.sub(work, "Clients")
	next(group(clients, 1, changed))
	home := e.root("Home")
	next(group(home, 1, changed))

	_, err = e.svc.UpdateGroup(t.Context(), e.actor, application.UpdateGroup{
		Workspace: e.ws, Key: e.key(), ID: work.ID(), ExpectedRevision: 1,
		Patch: domain.GroupPatch{Organization: domain.Set(acme.ID())},
	})
	c.Assert(err, qt.IsNil)
	next(group(work, 2, changed), group(clients, 1, derived))

	_, err = e.svc.MoveGroup(t.Context(), e.actor, application.MoveGroup{
		Workspace: e.ws, Key: e.key(), ID: home.ID(), ExpectedRevision: 1, Parent: work.ID(),
	})
	c.Assert(err, qt.IsNil)
	next(group(home, 2, changed))

	change := func(run func(application.ChangeGroup) (application.MutationResult, error), g domain.Group, rev domain.Revision) {
		c.Helper()
		_, runErr := run(application.ChangeGroup{Workspace: e.ws, Key: e.key(), ID: g.ID(), ExpectedRevision: rev})
		c.Assert(runErr, qt.IsNil)
	}
	archive := func(cmd application.ChangeGroup) (application.MutationResult, error) {
		return e.svc.ArchiveGroup(t.Context(), e.actor, cmd)
	}
	unarchive := func(cmd application.ChangeGroup) (application.MutationResult, error) {
		return e.svc.UnarchiveGroup(t.Context(), e.actor, cmd)
	}
	change(archive, clients, 1)
	next(group(clients, 2, changed))
	change(unarchive, clients, 2)
	next(group(clients, 3, changed))

	res, err = e.svc.RenameOrganization(t.Context(), e.actor, application.RenameOrganization{
		Workspace: e.ws, Key: e.key(), ID: acme.ID(), ExpectedRevision: 2, Name: "Acme Synthetic",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(sub.Take(), qt.HasLen, 0, qt.Commentf("an unchanged command publishes nothing"))
}
