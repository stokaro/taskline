package application_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func TestAttachProposalReusesTheTaskAndItsManualFields(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme").ID()
	work := e.collected(acme)
	personal := e.collected(domain.OrganizationID{})
	created, err := e.accept(work.pending("a"))
	c.Assert(err, qt.IsNil)
	task := created.Task()
	edit, err := e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Title: domain.Set("My own title")},
	})
	c.Assert(err, qt.IsNil)
	p := personal.pending("a")
	cmd := application.AttachProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		Task: task.ID(), ExpectedTaskRevision: task.Revision(),
	}
	before := e.store.snapshot()
	_, err = e.svc.AttachProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(e.store.snapshot().origins, qt.HasLen, len(before.origins))
	personal.pending("a")

	cmd.ExpectedTaskRevision = edit.Task().Revision()
	got, err := e.svc.AttachProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task().ID(), qt.Equals, task.ID())
	c.Assert(got.Task().Record().Title, qt.Equals, "My own title")
	c.Assert(got.Task().Record().Details, qt.Equals, task.Record().Details)
	c.Assert(got.Task().Record().Status, qt.Equals, task.Record().Status)
	c.Assert(got.Task().Organization(), qt.Equals, task.Organization())
	c.Assert(e.store.snapshot().tasks, qt.HasLen, len(before.tasks))
	attached, _ := personal.proposal("a")
	c.Assert(attached.Task(), qt.Equals, task.ID())
	c.Assert(attached.State(), qt.Equals, domain.ProposalAccepted)
	origins := e.originsOf(task.ID())
	c.Assert(origins.OrganizationKeyEligible(acme), qt.IsFalse)
	want := domain.NewOriginSet(domain.PersonalOrigin(), domain.OrganizationOrigin(acme))
	c.Assert(origins.Origins.Origins(), qt.CmpEquals(cmpDomain), want.Origins())

	replayed, err := e.svc.AttachProposal(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	after := e.store.snapshot()
	c.Assert(after.origins, qt.HasLen, len(before.origins)+1)
	c.Assert(after.edges, qt.HasLen, len(before.edges)+1)
}
