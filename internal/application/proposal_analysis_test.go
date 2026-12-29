package application_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

func TestRouteProposalBindsExactlyTheReviewedInputs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	general := e.mustAdd()
	item := issue("review", 1)
	item.Body = strings.Repeat("ж", 501)
	k := e.collectIssues(item)
	view := k.view("review")
	p := view.Proposal
	org, err := e.add(e.actor, k.conn.Organization())
	c.Assert(err, qt.IsNil)
	q := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Model: "m", Endpoint: "https://api.example.com",
		Proposal: application.ProposalSelection{ID: p.ID(), Revision: 1, EvidenceRevision: 1},
	}
	single, err := e.svc.RouteTasks(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(single.Notes, qt.HasLen, 1)
	evidence := single.Notes[0]
	c.Assert(evidence.ID, qt.Equals, "proposal/"+p.ID().String()+"/1/"+view.Evidence.ID.String()+"/1")
	c.Assert(evidence.Content, qt.Equals, item.Title+"\n"+strings.Repeat("ж", 500))
	c.Assert(evidence.Origins.Effective, qt.Equals, k.conn.Organization())
	c.Assert(routeGrants(single.Decision), qt.HasLen, 2)

	task := e.create("Local context").Task()
	q.Tasks, q.Proposal.ContextRevision = []domain.TaskID{task.ID()}, task.Revision()
	both, err := e.svc.RouteTasks(t.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(both.Notes, qt.HasLen, 2)
	c.Assert(both.Notes[0].ID, qt.Equals, evidence.ID)
	c.Assert(both.Notes[1].ID, qt.Equals, "context/"+task.ID().String()+"/1")
	c.Assert(both.Notes[1].Content, qt.Equals, "Local context\n\n\n")
	grants := routeGrants(both.Decision)
	c.Assert(grants, qt.HasLen, 1)
	c.Assert(grants[0], qt.Equals, general.Control.ID())
	c.Assert(grants[0] == org.Control.ID(), qt.IsFalse)
	binding := application.AnalysisBinding{
		Credential: general.Control.ID(), EligibilityRevision: 1, Generation: general.Control.Generation(),
	}
	check := func(notes []keyrouting.Note) error {
		return e.svc.VerifyAnalysisResult(t.Context(), e.ws, notes, binding)
	}
	c.Assert(check(both.Notes), qt.IsNil)
	for _, id := range []string{"proposal/bad", "context/bad"} {
		c.Assert(check([]keyrouting.Note{{ID: id}}), qt.IsNotNil)
	}
	tampered := both.Notes[1]
	tampered.ID += "0"
	c.Assert(check([]keyrouting.Note{tampered}), qt.ErrorIs, application.ErrAnalysisStale)
	_, err = e.dismiss(p)
	c.Assert(err, qt.IsNil)
	c.Assert(check(both.Notes), qt.ErrorIs, application.ErrAnalysisStale)
	_, err = e.svc.RouteTasks(t.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrAnalysisStale)
}

func TestRouteProposalRefusesIncompleteAndStaleSelections(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("input", 1))
	p := k.pending("input")
	task := e.create("Context").Task()
	for _, tc := range []struct {
		revision, evidence, linked domain.Revision
		tasks                      []domain.TaskID
		want                       error
	}{
		{0, 1, 0, nil, domain.ErrValidation},
		{1, 0, 0, nil, domain.ErrValidation},
		{1, 1, 1, nil, domain.ErrValidation},
		{1, 1, 0, []domain.TaskID{task.ID()}, domain.ErrValidation},
		{1, 1, 1, []domain.TaskID{task.ID(), e.taskID()}, domain.ErrValidation},
		{1, 1, 1, []domain.TaskID{{}}, domain.ErrValidation},
		{1, 1, 1, []domain.TaskID{e.taskID()}, application.ErrNotFound},
		{1, 1, 2, []domain.TaskID{task.ID()}, application.ErrAnalysisStale},
		{2, 1, 0, nil, application.ErrAnalysisStale},
		{1, 2, 0, nil, application.ErrAnalysisStale},
	} {
		q := application.RouteTasks{
			Workspace: e.ws, Principal: e.actor.Principal, Model: "m", Endpoint: "e", Tasks: tc.tasks,
			Proposal: application.ProposalSelection{
				ID: p.ID(), Revision: tc.revision, EvidenceRevision: tc.evidence, ContextRevision: tc.linked,
			},
		}
		route, err := e.svc.RouteTasks(t.Context(), e.actor, q)
		c.Assert(err, qt.ErrorIs, tc.want, qt.Commentf("%+v", tc))
		c.Assert(route.Notes, qt.HasLen, 0)
	}
}
