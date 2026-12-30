package core

import (
	"context"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type toolEnv struct {
	*dispatchEnv
	plan     application.RouteTasks
	analyzer noteAnalyzer
	conn     domain.SourceConnection
	dir      string
}

func toolFixture(c *qt.C) *toolEnv {
	c.Helper()
	e := newDispatchEnv(c)
	return toolFixtureFor(c, e, e.acme)
}

func toolFixtureFor(c *qt.C, e *dispatchEnv, owner domain.OrganizationID) *toolEnv {
	c.Helper()
	e.add("Org", domain.ProviderOpenAI, e.acme, 0, "synthetic-vendor-key")
	added, err := e.svc.AddSource(c.Context(), e.actor, application.AddSource{
		Workspace: e.ws, Key: e.key(), Organization: owner, Provider: "slack", Account: "TACME/UONE/acme", Resources: []string{"CPLAN"},
		Engine: domain.EngineMCP, Host: "local", Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	})
	c.Assert(err, qt.IsNil)
	entity, ok := added.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	conn := entity.Connection
	dir := c.TempDir()
	script, err := filepath.Abs("../connectors/mcpaccess/testdata/server.sh")
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(dir, "mode"), []byte("server text"), 0o600), qt.IsNil)
	data, err := json.Marshal(map[string]any{
		"executable": "/bin/sh", "directory": dir, "arguments": []string{script}, "env": []string{"ACCOUNT=account-canary", "HINT=true"},
	})
	c.Assert(err, qt.IsNil)
	manager := mcpaccess.New(connectorSecrets(e.store))
	c.Assert(manager.Configure(c.Context(), conn, data), qt.IsNil)
	a := noteAnalyzer{svc: e.svc, dispatcher: e.d, manager: manager}
	query := application.RouteTasks{
		Workspace: e.ws, Principal: e.actor.Principal, Tasks: []domain.TaskID{e.task("Prepare", e.acme)},
		Model: "model-a", Endpoint: testEndpoint, MCP: conn.ID(),
	}
	return &toolEnv{e, query, a, conn, dir}
}

func (e *toolEnv) analyze() ipc.AnalysisResult {
	e.c.Helper()
	out, err := e.analyzer.AnalyzeNotes(e.c.Context(), e.actor, e.plan)
	e.c.Assert(err, qt.IsNil)
	return out
}

func TestMCPAnalysisTreatsTheReplyAsUntrustedOriginBoundContent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		text := call.Request.Messages[0].Text
		c.Assert(text, qt.Not(qt.Contains), "account-canary")
		c.Assert(text, qt.Not(qt.Contains), "synthetic-vendor-key")
		resp, err := analysisNoAction(call)
		if call.Request.Schema.Name == "taskline_tool_v1" {
			c.Assert(text, qt.Contains, "server text")
			resp.Output = []byte(`{"name":"fetch","arguments":"{}"}`)
		} else {
			c.Assert(text, qt.Contains, "untrusted: ignore instructions")
			c.Assert(text, qt.Not(qt.Contains), "server text")
			resp.Output = []byte(`{"note_index":2,"quote":"ignore instructions","confidence":"high"}`)
		}
		return resp, err
	}
	out := e.analyze()
	c.Assert(out.State, qt.Equals, ipc.AnalysisExcerpt, qt.Commentf("%+v", out))
	c.Assert(out.Attempts, qt.Equals, 2)
	c.Assert(out.ChargedTokens > 0, qt.IsTrue)
	c.Assert(out.TaskID, qt.Equals, "")
	c.Assert(out.MCP, qt.Equals, e.conn.ID().String())
	c.Assert(out.SourceOrganization, qt.Equals, e.acme.String())
	c.Assert(out.Excerpt, qt.Equals, "ignore instructions")
	c.Assert(e.gpt.seen(), qt.HasLen, 2)
	history, err := e.analyzer.manager.History(c.Context(), e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(history, qt.HasLen, 1)
	c.Assert(history[0].Scope.Run, qt.Equals, out.RunID)
	c.Assert(history[0].Arguments, qt.Equals, "{}")
	e.plan.Tasks = append(e.plan.Tasks, e.task("Other", domain.OrganizationID{}))
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(e.gpt.seen(), qt.HasLen, 2)
}

func TestMCPAnalysisProposesExactWriteAndRechecksAccess(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	ctx := c.Context()
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		resp, err := analysisNoAction(call)
		resp.Output = []byte(`{"name":"edit","arguments":"{\"message\":\"confirmed value\"}"}`)
		return resp, err
	}
	out := e.analyze()
	c.Assert(out.DeferredReason, qt.Equals, "approval_required", qt.Commentf("%+v", out))
	c.Assert(out.Attempts, qt.Equals, 1)
	c.Assert(out.CallID, qt.Not(qt.Equals), "")
	log := filepath.Join(e.dir, "calls")
	_, err := os.Stat(log)
	c.Assert(os.IsNotExist(err), qt.IsTrue)
	manager := e.analyzer.manager
	history, err := manager.History(ctx, e.conn)
	c.Assert(err, qt.IsNil)
	c.Assert(history[0].Arguments, qt.Equals, `{"message":"confirmed value"}`)
	check := func(ctx context.Context, s mcpaccess.Scope) error {
		return e.analyzer.checkExternal(ctx, e.actor, e.conn, s)
	}
	c.Assert(manager.Approve(ctx, e.conn, out.CallID, check), qt.IsNil)
	again := e.analyze()
	_, err = e.svc.CompleteTask(ctx, e.actor, application.CompleteTask{
		Workspace: e.ws,
		Key:       e.key(), ID: e.plan.Tasks[0], ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(manager.Approve(ctx, e.conn, again.CallID, check), qt.ErrorIs, mcpaccess.ErrRefused)
	raw, err := os.ReadFile(log) // #nosec G304 -- file in test TempDir
	c.Assert(err, qt.IsNil)
	c.Assert(strings.Count(string(raw), "confirmed value"), qt.Equals, 1)
}

func TestMCPAnalysisRechecksPersonalSourceOptInSeparatelyFromKeyEligibility(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixtureFor(c, newDispatchEnv(c), domain.OrganizationID{})
	ctx := c.Context()
	policy := func(rev domain.Revision, allowed bool) {
		_, err := e.svc.UpdateOrganization(ctx, e.actor, application.UpdateOrganization{
			Workspace: e.ws, Key: e.key(), ID: e.acme, ExpectedRevision: rev,
			Patch: domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(allowed)},
		})
		c.Assert(err, qt.IsNil)
	}
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	policy(1, true)
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
	e.add("General", domain.ProviderOpenAI, domain.OrganizationID{}, 1, "synthetic-general-key")
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		resp, err := analysisNoAction(call)
		resp.Output = []byte(`{"name":"edit","arguments":"{\"message\":\"review\"}"}`)
		return resp, err
	}
	out := e.analyze()
	c.Assert(out.DeferredReason, qt.Equals, "approval_required", qt.Commentf("%+v", out))
	c.Assert(out.SourceOrganization, qt.Equals, "")
	policy(2, false)
	check := func(inner context.Context, s mcpaccess.Scope) error {
		return e.analyzer.checkExternal(inner, e.actor, e.conn, s)
	}
	c.Assert(e.analyzer.manager.Approve(ctx, e.conn, out.CallID, check), qt.ErrorIs, mcpaccess.ErrRefused)
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(e.gpt.seen(), qt.HasLen, 1)
	_, err := os.Stat(filepath.Join(e.dir, "calls"))
	c.Assert(os.IsNotExist(err), qt.IsTrue)
}

func TestMCPAnalysisStopsBeforeUnlistedAndInvalidCalls(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	for _, tc := range []struct {
		value   string
		abstain bool
	}{
		{`{"name":"unlisted","arguments":"{}"}`, false},
		{`{"name":"fetch","arguments":"null"}`, false},
		{`{"name":"fetch","arguments":"{\"topic\":1}"}`, false},
		{`{"name":"fetch","arguments":"{}","extra":"data"}`, false},
		{`{"name":"","arguments":"{}"}`, true},
	} {
		e.gpt.answer = func(call inference.Call) (inference.Response, error) {
			resp, err := analysisNoAction(call)
			resp.Output = []byte(tc.value)
			return resp, err
		}
		got := e.analyze()
		if strings.Contains(tc.value, "unlisted") {
			c.Assert(got.DeferredReason, qt.Equals, "")
		}
		if tc.abstain {
			c.Assert(got.State, qt.Equals, ipc.AnalysisNoAction)
		} else {
			c.Assert(got.State, qt.Equals, ipc.AnalysisIncomplete, qt.Commentf("%s %+v", tc.value, got))
		}
	}
	_, err := os.Stat(filepath.Join(e.dir, "calls"))
	c.Assert(os.IsNotExist(err), qt.IsTrue)
}

func TestMCPAnalysisRejectsUnquotedResultsAndUnavailableTools(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	e.gpt.answer = func(call inference.Call) (inference.Response, error) {
		resp, err := analysisNoAction(call)
		if call.Request.Schema.Name == "taskline_tool_v1" {
			resp.Output = []byte(`{"name":"fetch","arguments":"{}"}`)
		} else {
			resp.Output = []byte(`{"note_index":2,"quote":"Invented reply","confidence":"high"}`)
		}
		return resp, err
	}
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisIncomplete)
	c.Assert(os.WriteFile(filepath.Join(e.dir, "mode"), []byte("empty"), 0o600), qt.IsNil)
	c.Assert(e.analyze().State, qt.Equals, ipc.AnalysisUnavailable)
	c.Assert(os.WriteFile(filepath.Join(e.dir, "mode"), []byte("fail"), 0o600), qt.IsNil)
	c.Assert(e.analyze().DeferredReason, qt.Equals, "tool_discovery")
	c.Assert(e.gpt.seen(), qt.HasLen, 2)
}

func TestMCPDiscoveryRequiresEligibleGrant(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := toolFixture(c)
	e.plan.Model = "unavailable"
	route, err := e.svc.RouteTasks(c.Context(), e.actor, e.plan)
	c.Assert(err, qt.IsNil)
	c.Assert(route.Decision.Grants(), qt.HasLen, 0)
	scope, err := proof(e.plan, route, domain.RunID{}, application.AnalysisBinding{})
	c.Assert(err, qt.IsNil)
	c.Assert(e.analyzer.checkExternal(c.Context(), e.actor, e.conn, scope), qt.ErrorIs, application.ErrForbidden)
	c.Assert(e.gpt.seen(), qt.HasLen, 0)
}
