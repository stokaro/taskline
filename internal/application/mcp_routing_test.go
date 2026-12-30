package application_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

func TestExternalToolNoteIsLastAndUsesItsOwnOrigin(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	e := newCredEnv(c)
	general := e.mustAdd()
	org := e.createOrg("Acme").ID()
	_, err := e.add(e.actor, org)
	c.Assert(err, qt.IsNil)
	added, err := e.svc.AddSource(ctx, e.actor, application.AddSource{
		Workspace: e.ws, Key: e.key(), Organization: org, Provider: "slack", Account: "TACME/UONE/acme", Resources: []string{"CPLAN"},
		Engine: domain.EngineMCP, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	entity, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	id := entity.Connection.ID()
	conn, err := e.svc.MCPSource(ctx, e.actor, e.ws, id)
	c.Assert(err, qt.IsNil)
	c.Assert(conn.ID(), qt.Equals, id)
	task := e.taskID()
	_, err = e.svc.CreateTask(ctx, e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: task, Title: "Schedule meeting",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: org},
	})
	c.Assert(err, qt.IsNil)
	q := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{task},
		Model: "m", Endpoint: "https://api.example.com", MCP: id, ToolContent: "tool output",
	}
	route, err := e.svc.RouteTasks(ctx, e.actor, q)
	c.Assert(err, qt.IsNil)
	c.Assert(route.Notes, qt.HasLen, 2)
	note := route.Notes[1]
	c.Assert(note.ID, qt.Equals, "mcp/"+id.String())
	c.Assert(note.Origins.Effective, qt.Equals, org)
	c.Assert(note.Content, qt.Equals, "tool output")
	c.Assert(routeGrants(route.Decision), qt.HasLen, 2)
	binding := application.AnalysisBinding{Credential: general.Control.ID(), EligibilityRevision: 1, Generation: general.Control.Generation()}
	verify := func(notes ...keyrouting.Note) error { return e.svc.VerifyAnalysisResult(ctx, e.ws, notes, binding) }
	c.Assert(verify(route.Notes...), qt.IsNil)
	c.Assert(verify(note), qt.IsNotNil)
	c.Assert(verify(note, route.Notes[0]), qt.IsNotNil)
	c.Assert(verify(route.Notes[0], keyrouting.Note{ID: "mcp/bad"}), qt.IsNotNil)
	q.Tasks = append(q.Tasks, e.create("Personal").Task().ID())
	_, err = e.svc.RouteTasks(ctx, e.actor, q)
	c.Assert(err, qt.IsNotNil)
}

func TestMCPRejectsRemoteProfilesAndDelegatedClients(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	task := e.create("Personal").Task().ID()
	remote := e.addSource(domain.OrganizationID{}, domain.EngineMCP)
	_, token := e.register("reader", domain.ScopeRead)
	actor := e.login("reader", token)
	q := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{task},
		Model: "m", Endpoint: "e", MCP: remote.ID(),
	}
	_, err := e.svc.RouteTasks(t.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.MCPSource(t.Context(), e.actor, e.ws, q.MCP)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.MCPSource(t.Context(), actor, e.ws, q.MCP)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	q.Principal = actor.Principal
	_, err = e.svc.RouteTasks(t.Context(), actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
}
