package application_test

import (
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// search runs q in the env's workspace and returns each hit as its title
// and the field that matched.
func (e *env) search(q application.SearchTasks) []string {
	e.c.Helper()
	q.Workspace = e.ws
	hits, err := e.svc.SearchTasks(e.c.Context(), e.actor, q)
	e.c.Assert(err, qt.IsNil)
	out := []string{}
	for i := range hits {
		out = append(out, hits[i].Entity.Task.Record().Title+"/"+string(hits[i].Field))
	}
	return out
}

func TestSearchTasksRejectsARequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	gone := e.root("Gone")
	_, err := e.svc.DeleteGroup(t.Context(), e.actor, application.DeleteGroup{
		Workspace: e.ws, Key: e.key(), ID: gone.ID(), ExpectedRevision: gone.Revision(),
	})
	c.Assert(err, qt.IsNil)

	tests := []struct {
		name          string
		q             application.SearchTasks
		field, reason string
		msg           string
	}{
		{"no workspace", application.SearchTasks{Query: "x"}, "workspace_id", domain.ReasonRequired, "the workspace ID is missing"},
		{"no query", application.SearchTasks{Workspace: e.ws}, "query", domain.ReasonRequired, "the query is missing"},
		{"blank query", application.SearchTasks{Workspace: e.ws, Query: " \t\n "}, "query", domain.ReasonRequired, "the query is missing"},
		{
			"bad text",
			application.SearchTasks{Workspace: e.ws, Query: "pay \xff"},
			"query", domain.ReasonInvalidText,
			"the query is not valid UTF-8",
		},
		{
			"control character",
			application.SearchTasks{Workspace: e.ws, Query: "pay\x00"},
			"query", domain.ReasonInvalidText,
			"the query contains a control character",
		},
		{
			"long query",
			application.SearchTasks{Workspace: e.ws, Query: strings.Repeat("ё", application.MaxSearchQuery+1)},
			"query", domain.ReasonTooLong, "the query has 201 characters; at most 200 are allowed",
		},
		{
			"subgroups alone",
			application.SearchTasks{Workspace: e.ws, Query: "x", Subgroups: true},
			"include_subgroups",
			domain.ReasonInvalidValue, "subgroups need a group",
		},
		{
			"unknown status",
			application.SearchTasks{Workspace: e.ws, Query: "x", Statuses: []domain.Status{"snoozed"}},
			"statuses", domain.ReasonInvalidValue, `unknown status "snoozed"`,
		},
		{
			"low limit",
			application.SearchTasks{Workspace: e.ws, Query: "x", Limit: -1},
			"limit", domain.ReasonInvalidValue,
			"the limit must be between 1 and 100",
		},
		{
			"high limit",
			application.SearchTasks{Workspace: e.ws, Query: "x", Limit: application.MaxSearchLimit + 1},
			"limit",
			domain.ReasonInvalidValue, "the limit must be between 1 and 100",
		},
		{
			"unknown group",
			application.SearchTasks{Workspace: e.ws, Query: "x", Group: e.groupID()},
			"group_id",
			domain.ReasonInvalidValue, "the workspace has no group with this ID",
		},
		{
			"deleted group",
			application.SearchTasks{Workspace: e.ws, Query: "x", Group: gone.ID()},
			"group_id",
			domain.ReasonDeleted, "the group is deleted; its tasks moved when it was",
		},
		{
			"unknown organization",
			application.SearchTasks{Workspace: e.ws, Query: "x", Organization: e.orgID()},
			"organization_id", domain.ReasonInvalidValue, "the workspace has no organization with this ID",
		},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			_, err := e.svc.SearchTasks(t.Context(), e.actor, tc.q)
			assertFieldError(c, err, tc.field, tc.reason)
			c.Assert(err, qt.ErrorMatches, tc.field+": "+tc.msg)
		})
	}
}

// TestSearchTasksLimits: the longest query and the largest limit are
// taken, a request without a limit gets the default, and a query without
// a letter or a digit finds nothing.
func TestSearchTasksLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for range application.DefaultSearchLimit + 1 {
		e.create("Call the bank")
	}
	c.Assert(e.search(application.SearchTasks{Query: "bank"}), qt.HasLen, application.DefaultSearchLimit)
	c.Assert(e.search(application.SearchTasks{Query: "bank", Limit: application.MaxSearchLimit}), qt.HasLen,
		application.DefaultSearchLimit+1)
	c.Assert(e.search(application.SearchTasks{Query: "bank", Limit: 1}), qt.HasLen, 1)
	long := strings.Repeat("ё", application.MaxSearchQuery-5) + " bank"
	c.Assert(e.search(application.SearchTasks{Query: long}), qt.HasLen, 0)
	c.Assert(e.search(application.SearchTasks{Query: `" * - ( )`}), qt.DeepEquals, []string{})
}

// TestSearchTasksSplitsWords: the words of a query are split at white
// space, and a word without a letter or a digit is left out, so the rest
// still find the task.
func TestSearchTasksSplitsWords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("Pay the invoice")
	e.create("Pay the rent")
	c.Assert(e.search(application.SearchTasks{Query: "\tpay  -  invoice\n"}), qt.DeepEquals, []string{"Pay the invoice/title"})
	c.Assert(e.search(application.SearchTasks{Query: "pay 2026"}), qt.DeepEquals, []string{})
}

// TestSearchTasksByOrganization: the organization filter keeps the tasks
// that name it and those that inherit it from their group, or from a
// subgroup's root group; a hit carries its effective organization.
func TestSearchTasksByOrganization(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme, beta := e.createOrg("Acme"), e.createOrg("Beta")
	work := e.newGroup(application.CreateGroup{Name: "Work", Organization: acme.ID()}).Group
	desk := e.sub(work, "Desk")
	lab := e.newGroup(application.CreateGroup{Name: "Lab", Parent: work.ID(), Organization: beta.ID()}).Group
	home := e.root("Home")
	e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Plan work")
	e.addIn(desk.ID(), domain.Patch[domain.TaskID]{}, "Plan desk")
	e.addIn(lab.ID(), domain.Patch[domain.TaskID]{}, "Plan lab")
	inHome := e.addIn(home.ID(), domain.Patch[domain.TaskID]{}, "Plan home")
	e.assign(inHome, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()})
	explicitPersonal := e.addIn(work.ID(), domain.Patch[domain.TaskID]{}, "Plan personal")
	e.assign(explicitPersonal, domain.TaskOrganization{Assignment: domain.AssignmentExplicit})
	e.create("Plan inbox")

	c.Assert(e.search(application.SearchTasks{Query: "plan", Organization: acme.ID()}), qt.DeepEquals,
		[]string{"Plan work/title", "Plan desk/title", "Plan home/title"})
	c.Assert(e.search(application.SearchTasks{Query: "plan", Organization: beta.ID()}), qt.DeepEquals, []string{"Plan lab/title"})
	c.Assert(e.search(application.SearchTasks{Query: "plan", Organization: acme.ID(), Group: work.ID(), Subgroups: true}),
		qt.DeepEquals, []string{"Plan work/title", "Plan desk/title"})

	hits, err := e.svc.SearchTasks(t.Context(), e.actor, application.SearchTasks{Workspace: e.ws, Query: "desk"})
	c.Assert(err, qt.IsNil)
	c.Assert(hits, qt.HasLen, 1)
	c.Assert(hits[0].Entity.Organization, qt.Equals, acme.ID())
}

// TestSearchTasksIsAuthorized: a principal outside the workspace learns
// nothing, an MCP client with the read scope searches, and a revoked one
// is refused.
func TestSearchTasksIsAuthorized(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	e.create("Visible")
	q := application.SearchTasks{Workspace: e.ws, Query: "visible"}

	_, err := e.svc.SearchTasks(t.Context(), application.Actor{Principal: e.principal()}, q)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	_, tok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", tok)
	hits, err := e.svc.SearchTasks(t.Context(), reader, q)
	c.Assert(err, qt.IsNil)
	c.Assert(hits, qt.HasLen, 1)

	_, err = e.svc.RevokeClient(t.Context(), e.actor, "reader")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SearchTasks(t.Context(), reader, q)
	c.Assert(err, qt.ErrorIs, application.ErrUnauthenticated)
}
