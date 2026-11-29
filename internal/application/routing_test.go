package application_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// addCredential stores a credential of the organization, or a general
// one for the zero organization, bound to the actor and allowed model m
// and endpoint e.
func (e *env) addCredential(org domain.OrganizationID) domain.CredentialEligibility {
	e.c.Helper()
	id, err := domain.CredentialIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	in := domain.NewCredentialEligibility{
		ID: id, WorkspaceID: e.ws, Scope: domain.CredentialGeneral, Principal: e.actor.Principal,
		Models: []string{"m"}, Endpoints: []string{"e"}, At: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC), By: e.actor.Principal,
	}
	if !org.IsZero() {
		in.Scope, in.Organization = domain.CredentialOrganization, org
	}
	cred, err := domain.CreateCredentialEligibility(in)
	e.c.Assert(err, qt.IsNil)
	err = e.store.Update(e.c.Context(), func(ctx context.Context, tx application.Tx) error {
		return tx.InsertCredentialEligibility(ctx, cred)
	})
	e.c.Assert(err, qt.IsNil)
	return cred
}

func (e *env) route(tasks ...domain.TaskID) (application.TaskRoute, error) {
	e.c.Helper()
	return e.svc.RouteTasks(e.c.Context(), e.actor, application.RouteTasks{
		Workspace: e.ws, Tasks: tasks, Principal: e.actor.Principal, Model: "m", Endpoint: "e",
	})
}

func routeGrants(d keyrouting.Decision) []domain.CredentialID {
	grants := d.Grants()
	out := make([]domain.CredentialID, 0, len(grants))
	for i := range grants {
		out = append(out, grants[i].CredentialID())
	}
	return out
}

// TestRouteTasks routes calls over real tasks: each note carries the
// task's ID, its origins and everything the call may send of it, links
// and contacts included; Acme's key takes Acme's task only, and a grant
// redeems with the notes of the route.
func TestRouteTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme").ID()
	general, acmeKey := e.addCredential(domain.OrganizationID{}), e.addCredential(acme)
	wantBoth := []domain.CredentialID{general.ID(), acmeKey.ID()}
	if general.ID().String() > acmeKey.ID().String() {
		wantBoth = []domain.CredentialID{acmeKey.ID(), general.ID()}
	}

	acmeTask := e.taskID()
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: acmeTask, Title: "Renew the contract", Excerpt: "Before May",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme},
	})
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(acmeTask, "https://acme.example/contract", nil)
	c.Assert(err, qt.IsNil)
	ada := e.createContact("Ada Lovelace")
	_, err = e.svc.AddTaskContact(t.Context(), e.actor, application.AddTaskContact{
		Workspace: e.ws, Key: e.key(), Task: acmeTask, ID: e.relationID(), Contact: ada.ID(), Role: domain.RoleRequester,
	})
	c.Assert(err, qt.IsNil)
	personal := e.create("Buy milk").Task().ID()

	route, err := e.route(acmeTask)
	c.Assert(err, qt.IsNil)
	c.Assert(slices.Equal(routeGrants(route.Decision), wantBoth), qt.IsTrue, qt.Commentf("%v", routeGrants(route.Decision)))
	c.Assert(route.Notes, qt.HasLen, 1)
	n := route.Notes[0]
	c.Assert(n.ID, qt.Equals, acmeTask.String())
	c.Assert(n.Origins.Effective, qt.Equals, acme)
	c.Assert(n.Content, qt.Equals, "Renew the contract\nBefore May\n\n"+
		"link external_url https://acme.example/contract \ncontact requester Ada Lovelace\n")
	cred, err := route.Decision.Grants()[0].Redeem(route.Notes)
	c.Assert(err, qt.IsNil)
	c.Assert(cred.ID(), qt.Equals, wantBoth[0])

	route, err = e.route(acmeTask, personal)
	c.Assert(err, qt.IsNil)
	c.Assert(slices.Equal(routeGrants(route.Decision), []domain.CredentialID{general.ID()}), qt.IsTrue,
		qt.Commentf("a personal task in the call leaves only the general key"))
	c.Assert([]string{route.Notes[0].ID, route.Notes[1].ID}, qt.DeepEquals, []string{acmeTask.String(), personal.String()})
}

// TestRouteTasksRefuses checks the queries RouteTasks refuses before it
// decides anything.
func TestRouteTasksRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.addCredential(domain.OrganizationID{})
	task := e.create("Plan").Task().ID()
	many := make([]domain.TaskID, application.MaxRoutedTasks+1)
	for i := range many {
		many[i] = e.taskID()
	}

	for _, tc := range []struct {
		name  string
		tasks []domain.TaskID
		field string
	}{
		{"no task", nil, "tasks"},
		{"too many tasks", many, "tasks"},
		{"a task twice", []domain.TaskID{task, task}, "tasks[1]"},
		{"a zero task", []domain.TaskID{{}}, "tasks[0]"},
	} {
		_, err := e.route(tc.tasks...)
		fe, ok := errors.AsType[*domain.FieldError](err)
		c.Assert(ok, qt.IsTrue, qt.Commentf("%s: %v", tc.name, err))
		c.Assert(fe.Field, qt.Equals, tc.field, qt.Commentf("%s", tc.name))
	}
	_, err := e.svc.RouteTasks(t.Context(), e.actor, application.RouteTasks{Tasks: []domain.TaskID{task}})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("no workspace"))
	_, err = e.svc.RouteTasks(t.Context(), e.actor, application.RouteTasks{Workspace: e.ws, Tasks: []domain.TaskID{task}})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the router checks the rest of the call"))
	_, err = e.route(e.taskID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.RouteTasks(t.Context(), stranger, application.RouteTasks{
		Workspace: e.ws, Tasks: []domain.TaskID{task}, Principal: stranger.Principal, Model: "m", Endpoint: "e",
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("a stranger sees no workspace"))
}

// TestRouteTasksTakesTheMostTasks routes a call over exactly
// [application.MaxRoutedTasks] tasks, one fewer than the refused count.
func TestRouteTasksTakesTheMostTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	general := e.addCredential(domain.OrganizationID{})
	tasks := make([]domain.TaskID, application.MaxRoutedTasks)
	for i := range tasks {
		tasks[i] = e.create("Task " + strconv.Itoa(i)).Task().ID()
	}
	route, err := e.route(tasks...)
	c.Assert(err, qt.IsNil)
	c.Assert(route.Notes, qt.HasLen, application.MaxRoutedTasks)
	c.Assert(slices.Equal(routeGrants(route.Decision), []domain.CredentialID{general.ID()}), qt.IsTrue)
}
