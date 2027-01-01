package application_test

import (
	"fmt"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func TestChecklistGrantsExpireAtReservationAndPublication(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	ctx := c.Context()
	group := e.newGroup(application.CreateGroup{Name: "Clients"}).Group.ID()
	note, err := e.svc.CreateTask(ctx, e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Group: group, Title: "Review Slack thread", CollectionGuide: true,
	})
	c.Assert(err, qt.IsNil)
	id := note.Task().ID()
	guide := func() application.CollectionGuide {
		c.Helper()
		result, readErr := e.svc.CollectionGuide(ctx, e.actor, e.ws, id)
		c.Assert(readErr, qt.IsNil)
		return result
	}
	original := guide()
	c.Assert(original.Items, qt.DeepEquals, []application.CollectItem{
		{Field: "thread"}, {Field: "assignee"}, {Field: "deadline"}, {Field: "requester"},
	})
	general := e.mustAdd()
	org, err := e.add(e.actor, e.createOrg("Other").ID())
	c.Assert(err, qt.IsNil)
	routes, err := e.svc.GuideRoutes(ctx, e.actor, e.ws, id)
	c.Assert(err, qt.IsNil)
	c.Assert(routes, qt.HasLen, 1)
	c.Assert(routeGrants(routes[0].Decision), qt.HasLen, 1)
	c.Assert(routeGrants(routes[0].Decision)[0], qt.Equals, general.Control.ID())
	run := e.run(domain.PurposeAnalysis, 1, 100)
	binding := application.AnalysisBinding{Credential: general.Control.ID(), EligibilityRevision: 1, Generation: general.Control.Generation()}
	chosen := application.GuideChoice{
		CredentialID: binding.Credential.String(), RunID: run.ID().String(),
		Fields: []string{"decision", "issue"},
	}
	publish := func(g application.GuideChoice) error {
		return e.svc.PublishGuide(ctx, e.actor, e.ws, routes[0], binding, g)
	}
	invalid := chosen
	invalid.CredentialID = org.Control.ID().String()
	c.Assert(publish(invalid), qt.ErrorIs, application.ErrForbidden)
	c.Assert(e.svc.PublishGuide(ctx, e.actor, e.ws, application.TaskRoute{}, binding, chosen), qt.ErrorIs, application.ErrForbidden)
	c.Assert(e.svc.PublishGuide(ctx, e.actor, e.ws, application.TaskRoute{Notes: routes[0].Notes}, binding, chosen),
		qt.ErrorIs, application.ErrForbidden)
	c.Assert(publish(chosen), qt.IsNil)
	c.Assert(guide().RunID, qt.Equals, run.ID().String())
	c.Assert(guide().Items, qt.DeepEquals, []application.CollectItem{{Field: "decision"}, {Field: "issue"}})
	blocked := "key/" + chosen.CredentialID
	policy := application.SetAssistance{Workspace: e.ws, Key: e.key(), Group: group, Excluded: []string{blocked}}
	changed, err := e.svc.SetAssistance(ctx, e.actor, policy)
	c.Assert(err, qt.IsNil)
	c.Assert(changed.Affected[0].ID, qt.Equals, group.String())
	replay, retryErr := e.svc.SetAssistance(ctx, e.actor, policy)
	c.Assert(retryErr, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Entity, qt.DeepEquals, changed.Entity)
	settings, err := e.svc.AssistanceSettings(ctx, e.actor, e.ws, group)
	c.Assert(err, qt.IsNil)
	c.Assert(settings.Options, qt.HasLen, 2)
	c.Assert(settings.Policy.AllowsKey(org.Control.ID()), qt.IsTrue)
	c.Assert(settings.Policy.AllowsKey(general.Control.ID()), qt.IsFalse)
	inbox, err := e.svc.AssistanceSettings(ctx, e.actor, e.ws, domain.GroupID{})
	c.Assert(err, qt.IsNil)
	c.Assert(inbox.Policy.AllowsKey(general.Control.ID()), qt.IsTrue)
	c.Assert(guide(), qt.DeepEquals, original)
	c.Assert(publish(chosen), qt.ErrorIs, application.ErrForbidden)
	held, err := e.svc.GuideRoutes(ctx, e.actor, e.ws, id)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.HasLen, 0)
	_, err = e.svc.ReserveAttempt(ctx, e.ws, application.AttemptRequest{
		Run: run.ID(), Credential: general.Control.ID(), Tokens: 10, AssistanceTask: id, Notes: routes[0].Notes,
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.reserve(run, general, 100)
	c.Assert(err, qt.IsNil, qt.Commentf("the blocked request must not consume the one available attempt"))
}

func TestChecklistAdmitsOnlyKnownUniqueFieldsAndCanonicalExclusions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "aaaaaaaa-0000-4000-8000-000000000001"
	valid := application.GuideChoice{RunID: id, CredentialID: id, Fields: []string{"assignee", "deadline", "document", "link", "requester"}}
	c.Assert(valid.Check(), qt.IsNil)
	for _, fields := range [][]string{nil, {"link", "link"}, {"token"}, append(valid.Fields, "issue")} {
		choice := valid
		choice.Fields = fields
		c.Assert(choice.Check(), qt.IsNotNil)
	}
	for _, p := range []application.GuideChoice{{CredentialID: id, Fields: valid.Fields}, {RunID: id, Fields: valid.Fields}} {
		c.Assert(p.Check(), qt.IsNotNil)
	}
	p := application.AssistancePolicy{Workspace: id, Group: id, Revision: 1}
	for _, bad := range [][]string{
		{""},
		{"key/"},
		{"source/bad"},
		{"source/" + id, "source/" + id},
		{"source/" + id, "key/bad"},
		{"key/" + strings.ToUpper(id)},
		{"key/" + id, "key/" + id},
		{"token/" + id},
	} {
		p.Excluded = bad
		c.Assert(p.Check(), qt.IsNotNil)
	}
	p.Excluded = nil
	for i := range 1024 {
		p.Excluded = append(p.Excluded, fmt.Sprintf("source/aaaaaaaa-0000-4000-8000-%012d", i))
	}
	c.Assert(p.Check(), qt.IsNil)
	p.Excluded = append(p.Excluded, "key/"+id)
	c.Assert(p.Check(), qt.IsNotNil)
	p.Excluded = nil
	p.Revision = 0
	c.Assert(p.Check(), qt.IsNotNil)
	p.Revision = 1
	p.Group = strings.ToUpper(id)
	c.Assert(p.Check(), qt.IsNotNil)
	p.Group, p.Workspace = "", strings.ToUpper(id)
	c.Assert(p.Check(), qt.IsNotNil)
}

func TestGatherScopesMatchTheSavedOriginAndCurrentExclusions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	note := e.create("Check document").Task()
	scopes := func() []application.AssistScope {
		c.Helper()
		scopes, err := e.svc.AssistScopes(c.Context(), e.actor, e.ws, note.ID(), domain.ScopeWrite)
		c.Assert(err, qt.IsNil)
		return scopes
	}
	c.Assert(scopes(), qt.HasLen, 0)
	_, err := e.assignOrg(e.actor, note.ID(), 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.conn.Organization()})
	c.Assert(err, qt.IsNil)
	candidate := application.AssistScope{ConnectionID: e.conn.ID().String(), Resource: sourceResource, Capability: "search"}
	c.Assert(scopes(), qt.DeepEquals, []application.AssistScope{candidate})
	q := application.RouteAcquisition{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, Capability: domain.CapabilitySearch,
		Tasks: []domain.TaskID{note.ID()}, Gathering: true,
	}
	_, err = e.svc.RouteAcquisition(c.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
	paused, err := e.set(0, hourly(), 0, false)
	c.Assert(err, qt.IsNil)
	c.Assert(scopes(), qt.HasLen, 0)
	_, err = e.svc.RouteAcquisition(c.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	e.mustSet(paused.Revision, hourly())
	active := scopes()
	c.Assert(active, qt.HasLen, 1)
	c.Assert(active[0].Scheduled, qt.IsTrue)
	c.Assert(e.svc.QueueGather(c.Context(), e.actor, e.ws, note.ID(), active[0]), qt.IsNil)
	_, err = e.svc.SetAssistance(c.Context(), e.actor, application.SetAssistance{
		Workspace: e.ws, Key: e.key(), Excluded: []string{"source/" + candidate.ConnectionID},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(scopes(), qt.HasLen, 0)
	c.Assert(e.svc.QueueGather(c.Context(), e.actor, e.ws, note.ID(), active[0]), qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.RouteAcquisition(c.Context(), e.actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	q.Gathering = false
	_, err = e.svc.RouteAcquisition(c.Context(), e.actor, q)
	c.Assert(err, qt.IsNil)
}

func TestAssistanceDoesNotDelegatePrivateSettingsOrCredentialAccess(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	task := e.create("Personal").Task().ID()
	_, token := e.register("keys", domain.ScopeAdmin)
	actor := e.login("keys", token)
	_, err := e.svc.SetAssistance(c.Context(), actor, application.SetAssistance{Workspace: e.ws, Key: e.key()})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.AssistanceSettings(c.Context(), actor, e.ws, domain.GroupID{})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.GuideRoutes(c.Context(), actor, e.ws, task)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.SetAssistance(c.Context(), e.actor, application.SetAssistance{Workspace: e.ws, Key: e.key(), Group: e.groupID()})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestGatherIncludesEligibleNewCLIAndMCPProfilesOnlyOnThisHost(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Review Jira issue").Task().ID()
	ctx := c.Context()
	remote := e.addSource(domain.OrganizationID{}, domain.EngineMCP)
	list := func() map[string]string {
		c.Helper()
		scopes, err := e.svc.AssistScopes(ctx, e.actor, e.ws, task, domain.ScopeRead)
		c.Assert(err, qt.IsNil)
		got := map[string]string{}
		for _, s := range scopes {
			got[s.ConnectionID] = s.Capability
		}
		return got
	}
	c.Assert(list(), qt.HasLen, 0)
	add := func(engine domain.AcquisitionEngine, channel string, capability domain.AcquisitionCapability) string {
		c.Helper()
		res, err := e.svc.AddSource(ctx, e.actor, application.AddSource{
			Workspace: e.ws, Key: e.key(), Provider: "slack", Account: "TACME/UONE/acme", Resources: []string{channel},
			Engine: engine, Host: "local", Capabilities: []domain.AcquisitionCapability{capability},
		})
		c.Assert(err, qt.IsNil)
		entity, ok := res.Entity.(application.SourceConnectionEntity)
		c.Assert(ok, qt.IsTrue)
		return entity.Connection.ID().String()
	}
	tool := add(domain.EngineMCP, "CPLAN", domain.CapabilitySearch)
	cli := add(domain.EngineAgentCLI, "CREVIEW", domain.CapabilityModelAssisted)
	c.Assert(list(), qt.DeepEquals, map[string]string{tool: string(domain.CapabilitySearch), cli: string(domain.CapabilityModelAssisted)})
	settings, err := e.svc.AssistanceSettings(ctx, e.actor, e.ws, domain.GroupID{})
	c.Assert(err, qt.IsNil)
	c.Assert(settings.Options, qt.HasLen, 3)
	c.Assert(settings.Policy.AllowsSource(remote.ID()), qt.IsTrue)
	_, err = e.svc.SetAssistance(ctx, e.actor, application.SetAssistance{Workspace: e.ws, Key: e.key(), Excluded: []string{"source/" + tool}})
	c.Assert(err, qt.IsNil)
	c.Assert(list(), qt.DeepEquals, map[string]string{cli: string(domain.CapabilityModelAssisted)})
}

func TestGatherIncludesJiraButDoesNotOfferUnsupportedMCPProviders(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Check the draft ticket").Task().ID()
	add := func(provider, account, resource string) string {
		c.Helper()
		saved, err := e.svc.AddSource(c.Context(), e.actor, application.AddSource{
			Workspace: e.ws, Key: e.key(), Provider: provider, Account: account, Resources: []string{resource},
			Engine: domain.EngineMCP, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
		})
		c.Assert(err, qt.IsNil)
		entity, ok := saved.Entity.(application.SourceConnectionEntity)
		c.Assert(ok, qt.IsTrue)
		return entity.Connection.ID().String()
	}
	jira := add("jira", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee/user/acme", "PLAN")
	add("github", "reviewer", "acme/web")
	scopes, err := e.svc.AssistScopes(c.Context(), e.actor, e.ws, task, domain.ScopeRead)
	c.Assert(err, qt.IsNil)
	c.Assert(scopes, qt.HasLen, 1)
	c.Assert(scopes[0].ConnectionID, qt.Equals, jira)
	c.Assert(scopes[0].Capability, qt.Equals, string(domain.CapabilitySearch))
}

func TestCLISelectionReservesAgainstTheGatherPolicy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCredEnv(c)
	key := e.mustAdd().Control.ID()
	conn := e.addSource(domain.OrganizationID{}, domain.EngineAgentCLI).ID()
	note := e.create("Find the plan").Task()
	run := e.run(domain.PurposeAcquisition, 1, 100)
	req := application.AttemptRequest{
		Run: run.ID(), Credential: key, Tokens: 100, EligibilityRevision: 1,
		AssistanceTask: note.ID(), GatherSource: conn, GatherResource: sourceResource,
	}
	ctx := c.Context()
	for i, denied := range []string{"key/" + key.String(), "source/" + conn.String()} {
		_, err := e.svc.SetAssistance(ctx, e.actor, application.SetAssistance{
			Workspace: e.ws, Key: e.key(), Expected: domain.Revision(i), Excluded: []string{denied},
		})
		c.Assert(err, qt.IsNil)
		_, err = e.svc.ReserveAttempt(ctx, e.ws, req)
		c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	}
	_, err := e.svc.SetAssistance(ctx, e.actor, application.SetAssistance{Workspace: e.ws, Key: e.key(), Expected: 2})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ReserveAttempt(ctx, e.ws, req)
	c.Assert(err, qt.IsNil)
}

// TestLocalChecklistFollowsTheSavedRelations exercises the fallback without a
// credential. An internal task link cannot answer a request for an external URL.
func TestLocalChecklistFollowsTheSavedRelations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	colleague := e.createContact("Casey")
	other := e.create("Reference").Task()
	for _, tc := range []struct{ title, field, url string }{
		{"Открыть тикет", "issue", "https://git.example.test/team/issues/22"},
		{"Jira review", "issue", "https://jira.example.test/browse/WORK-2"},
		{"Save document", "document", "https://example.test/plan"},
		{"Review Slack thread", "thread", "https://example.slack.com/archives/CPLAN"},
		{"Сверить переписку", "thread", "https://mail.google.com/mail/u/0/#inbox/test"},
		{"Catch up", "link", "https://example.test/meeting"},
	} {
		task := e.create(tc.title).Task()
		id := task.ID()
		_, err := e.svc.AddTaskLink(c.Context(), e.actor, application.AddTaskLink{
			Workspace: e.ws, Key: e.key(), Task: id, Kind: domain.LinkTaskReference, Target: other.ID().String(),
		})
		c.Assert(err, qt.IsNil)
		check := func(attached bool) {
			c.Helper()
			got, readErr := e.svc.CollectionGuide(c.Context(), e.actor, e.ws, id)
			c.Assert(readErr, qt.IsNil)
			c.Assert(got.Items, qt.DeepEquals, []application.CollectItem{
				{Field: tc.field, Collected: attached}, {Field: "assignee", Collected: attached}, {Field: "deadline"},
			})
		}
		check(false)
		e.relate(id, colleague.ID(), domain.RoleAssignee)
		_, _, err = e.addLink(id, tc.url, nil)
		c.Assert(err, qt.IsNil)
		check(true)
	}
	e.deleteTask(other)
	_, err := e.svc.CollectionGuide(c.Context(), e.actor, e.ws, other.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.GuideRoutes(c.Context(), e.actor, e.ws, other.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// A scope may be held by the worker when the owner excludes a source.
// Unscheduled reads have no schedule check to enforce that decision.
func TestDirectGatherRechecksAnExclusionAfterScopeSelection(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	note := e.create("Check the draft").Task()
	_, err := e.assignOrg(e.actor, note.ID(), note.Revision(), domain.TaskOrganization{
		Assignment: domain.AssignmentExplicit, ID: e.conn.Organization(),
	})
	c.Assert(err, qt.IsNil)
	q := application.RouteAcquisition{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, Capability: domain.CapabilitySearch,
		Tasks: []domain.TaskID{note.ID()}, Gathering: true,
	}
	ctx := c.Context()
	_, err = e.svc.RouteAcquisition(ctx, e.actor, q)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.SetAssistance(ctx, e.actor, application.SetAssistance{
		Workspace: e.ws, Key: e.key(), Excluded: []string{"source/" + e.conn.ID().String()},
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RouteAcquisition(ctx, e.actor, q)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	_, err = e.svc.SetAssistance(ctx, e.actor, application.SetAssistance{Workspace: e.ws, Key: e.key(), Expected: 1})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RouteAcquisition(ctx, e.actor, q)
	c.Assert(err, qt.IsNil)
}
