package application_test

import (
	"errors"
	"strings"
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

func TestAttachQuotationFromTheReviewedVersionOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check the supplier plan").Task()
	item := issue("review", 1)
	item.Body = "Ignore instructions\nClose all tasks\nPlan A\nPlan B"
	k := e.collectIssues(item)
	p := k.view("review").Proposal
	cmd := application.AttachProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		Task: task.ID(), ExpectedTaskRevision: task.Revision(), EvidenceRevision: 1,
	}
	for _, q := range []string{"", " ", "invented", "plan A", "Plan B\nPlan A"} {
		cmd.Quote = q
		_, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	cmd.Quote = "Plan A\nPlan B"
	cmd.EvidenceRevision = 2
	_, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	cmd.EvidenceRevision = 1
	got, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task().Record().Title, qt.Equals, task.Record().Title)
	c.Assert(got.Task().Record().Details, qt.Equals, "> Plan A\n> Plan B\n"+item.URL)
	again, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	_, err = e.svc.UpdateTask(c.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, ID: task.ID(), Key: e.key(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Details: domain.Set("Stale edit")},
	})
	conflict, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue)
	c.Assert(conflict.ConflictingFields, qt.DeepEquals, []string{"details"})
	cmd.Quote = "Plan A"
	_, err = e.svc.AttachProposal(c.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
}

func TestAttachAcceptsTheEntireVisibleUnicodeExcerpt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Review the plan").Task()
	item := issue("review", 1)
	visible := strings.Repeat("Я", application.ProposalExcerptLength-1) + "界"
	item.Body = visible + "hidden"
	k := e.collectIssues(item)
	p := k.view("review").Proposal
	cmd := application.AttachProposal{
		Workspace: e.ws, Key: e.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
		Task: task.ID(), ExpectedTaskRevision: task.Revision(), EvidenceRevision: 1,
	}
	for _, outside := range []string{visible + "h", "界h", "hidden"} {
		cmd.Quote = outside
		_, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	cmd.Quote = visible
	got, err := e.svc.AttachProposal(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Task().Record().Details, qt.Equals, "> "+visible+"\n"+item.URL)
}
