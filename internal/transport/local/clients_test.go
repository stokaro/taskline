package local_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	clientA = "cccccccc-0000-4000-8000-000000000001"
	clientB = "cccccccc-0000-4000-8000-000000000002"
	// A token file's content, which no answer or log may carry.
	presented = "tlmcp_SyntheticTokenThatMustNeverBeEchoedBackToAnyone"
	// Where the fake core says it wrote a token.
	issuedFile = "/data/mcp-clients/codex-personal.token"
)

// registered returns the actor and the record of the MCP client
// codex-personal with the ID id.
func registered(c *qt.C, id string, scopes domain.Scopes) (application.Actor, application.Client) {
	c.Helper()
	cid := mustParse(c, id, domain.ParseClientID)
	n := mustParse(c, "codex-personal", domain.ParseClientName)
	return application.Actor{Principal: owner(c).Principal, Client: cid}, application.Client{
		ID: cid, Principal: owner(c).Principal, Name: n, Scopes: scopes, State: application.ClientActive,
		CreatedAt: at, TokenIssuedAt: at,
	}
}

// asClient makes fake authenticate the client codex-personal with ID
// clientA by its token.
func asClient(c *qt.C, fake *fakeService, scopes domain.Scopes) application.Actor {
	c.Helper()
	const name = "codex-personal"
	actor, client := registered(c, clientA, scopes)
	fake.auth = func(_ context.Context, gotName, gotToken string) (application.Actor, application.Client, error) {
		if gotName != name || gotToken != presented {
			return application.Actor{}, application.Client{}, errx.ClassifyNew("the MCP client is not registered",
				application.ErrUnauthenticated)
		}
		return actor, client, nil
	}
	return actor
}

func clientHello(name string) ipc.HelloParams {
	p := helloParams()
	p.Credential = &ipc.Credential{Client: name, Token: presented}
	return p
}

func TestHelloAsClient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		scopes  domain.Scopes
		methods []string
	}{
		{"admin", domain.ScopeAdmin, append(append([]string{
			ipc.MethodHello, ipc.MethodSourcesSetSchedule, ipc.MethodSourcesRefresh, ipc.MethodSourcesAdd,
			ipc.MethodSourcesSetToken, ipc.MethodSourcesMetrics, ipc.MethodAttentionGet, ipc.MethodAttentionSet,
		}, ipc.ChannelMethods()...), ipc.CredentialMethods()...)},
		{"read", domain.ScopeRead, []string{
			ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodChangesList,
			ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList, ipc.MethodContactsGet, ipc.MethodContextGet,
			ipc.MethodContextRecent,
			ipc.MethodAlertsList,
			ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodProposalsList, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
			ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodCollectItems,
		}},
		{"read write", domain.DefaultScopes, []string{
			ipc.MethodHello, ipc.MethodTasksList, ipc.MethodTasksGet, ipc.MethodTasksSearch, ipc.MethodChangesList,
			ipc.MethodOrganizationsList, ipc.MethodGroupsList, ipc.MethodContactsList, ipc.MethodContactsGet, ipc.MethodContextGet,
			ipc.MethodContextRecent,
			ipc.MethodAlertsList,
			ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodProposalsList, ipc.MethodContextItemsGet, ipc.MethodContextItemsList,
			ipc.MethodReviewsList, ipc.MethodContextChanges, ipc.MethodCollectItems,
			ipc.MethodTasksCreate, ipc.MethodTasksUpdate, ipc.MethodTasksComplete,
			ipc.MethodTasksCancel, ipc.MethodTasksReopen, ipc.MethodTasksSetStatus, ipc.MethodTasksMove, ipc.MethodTasksMerge, ipc.MethodTasksSplit,
			ipc.MethodTasksAssignOrganization, ipc.MethodOrganizationsCreate, ipc.MethodOrganizationsRename,
			ipc.MethodGroupsCreate, ipc.MethodGroupsUpdate, ipc.MethodGroupsMove,
			ipc.MethodContactsCreate, ipc.MethodContactsUpdate,
			ipc.MethodTasksAddLink, ipc.MethodTasksUpdateLink, ipc.MethodTasksRemoveLink,
			ipc.MethodTasksAddContact, ipc.MethodTasksRemoveContact,
			ipc.MethodContextPark, ipc.MethodContextResume,
			ipc.MethodTasksSnooze, ipc.MethodTasksEndSnooze, ipc.MethodRemindersAcknowledge,
			ipc.MethodRemindersCreate, ipc.MethodRemindersUpdate, ipc.MethodRemindersDelete,
			ipc.MethodSourcesRefresh, ipc.MethodProposalsAccept, ipc.MethodProposalsAttach, ipc.MethodProposalsDismiss,
			ipc.MethodProposalsAssociate, ipc.MethodProposalsSeparate, ipc.MethodContextItemsRecord,
			ipc.MethodReviewsSet, ipc.MethodReviewsResolve, ipc.MethodContextMarkSeen,
			ipc.MethodContextFeedback, ipc.MethodTasksAssist,
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			fake := newFake(c)
			actor := asClient(c, fake, tc.scopes)
			fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
				return application.TaskPage{}, nil
			}
			p := connect(c, newServer(c, fake))

			got := result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))
			c.Assert(got.Actor, qt.DeepEquals, ipc.Actor{
				Kind:   ipc.ActorClient,
				Client: &ipc.ClientRef{ID: clientA, Name: "codex-personal"},
				Scopes: ipc.ScopesOf(tc.scopes),
			})
			c.Assert(got.Methods, qt.DeepEquals, tc.methods)
			c.Assert(got.Workspaces, qt.DeepEquals, []ipc.Workspace{{ID: wsID, Kind: ipc.WorkspaceLocal}})

			result[ipc.ListTasksResult](c, p.call(2, ipc.MethodTasksList, map[string]any{"workspace_id": wsID}))
			c.Assert(fake.actors, qt.CmpEquals(cmpDomain), []application.Actor{actor, actor},
				qt.Commentf("hello and every request run as the client"))
		})
	}
}

func TestHelloRefusesAnUnknownClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	logs := &logRecorder{}
	p := connect(c, newServerWith(c, fake, func(cfg *local.Config) { cfg.Logger = logs.logger() }))

	for i, name := range []string{"claude-acme", "codex-personal"} {
		params := clientHello(name)
		if name == "codex-personal" {
			params.Credential.Token = "tlmcp_wrong"
		}
		r := p.call(i+1, ipc.MethodHello, params)
		c.Assert(code(c, r), qt.Equals, ipc.CodeUnauthenticated)
		c.Assert(r.Error.Message, qt.Not(qt.Contains), "tlmcp_")
	}
	r := p.call(3, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})
	c.Assert(code(c, r), qt.Equals, ipc.CodeIncompatibleVersion, qt.Commentf("a refused hello opens no session"))
	c.Assert(fake.actors, qt.HasLen, 0)
	refused := logs.find("refused an unauthenticated request")
	c.Assert(refused, qt.HasLen, 2, qt.Commentf("a caller with no identity to audit is logged"))
	for _, e := range refused {
		c.Assert(e.Level, qt.Equals, slog.LevelWarn)
		c.Assert(e.Attrs["method"], qt.Equals, ipc.MethodHello)
		c.Assert(e.Attrs["request_id"], qt.Not(qt.Equals), "")
	}
	for _, e := range logs.entries {
		for _, v := range e.Attrs {
			c.Assert(v, qt.Not(qt.Contains), "tlmcp_")
		}
	}
}

func TestSessionKeepsItsIdentity(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	actor := asClient(c, fake, domain.DefaultScopes)
	s := newServer(c, fake)

	owned := connect(c, s)
	owned.hello()
	r := owned.call(1, ipc.MethodHello, clientHello("codex-personal"))
	c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden)
	c.Assert(r.Error.Message, qt.Equals, "a session keeps the identity of its first hello; open a new connection")

	client := connect(c, s)
	result[ipc.HelloResult](c, client.call(1, ipc.MethodHello, clientHello("codex-personal")))
	result[ipc.HelloResult](c, client.call(2, ipc.MethodHello, clientHello("codex-personal")))
	c.Assert(code(c, client.call(3, ipc.MethodHello, helloParams())), qt.Equals, ipc.CodeForbidden)

	other, otherClient := registered(c, clientB, domain.DefaultScopes)
	fake.auth = func(context.Context, string, string) (application.Actor, application.Client, error) {
		return other, otherClient, nil
	}
	c.Assert(code(c, client.call(4, ipc.MethodHello, clientHello("codex-personal"))), qt.Equals, ipc.CodeForbidden,
		qt.Commentf("a client registered again under the name is a different client"))

	fake.create = func(context.Context, application.CreateTask) (application.MutationResult, error) {
		return application.MutationResult{}, errx.ClassifyNew("no", application.ErrForbidden)
	}
	client.call(5, ipc.MethodTasksCreate, map[string]any{"workspace_id": wsID, "idempotency_key": keyA, "title": "t"})
	c.Assert(fake.actors[len(fake.actors)-1], qt.CmpEquals(cmpDomain), actor, qt.Commentf("the session kept the first client"))
}

func TestClientSessionCannotDrain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	asClient(c, fake, domain.DefaultScopes)
	s := newServer(c, fake)
	p := connect(c, s)
	result[ipc.HelloResult](c, p.call(1, ipc.MethodHello, clientHello("codex-personal")))

	r := p.call(2, ipc.MethodDrain, nil)
	c.Assert(code(c, r), qt.Equals, ipc.CodeForbidden)
	c.Assert(r.Error.Message, qt.Equals, "an MCP client session cannot drain the core")
	owned := connect(c, s)
	c.Assert(result[ipc.HelloResult](c, owned.call(1, ipc.MethodHello, helloParams())).State, qt.Equals, ipc.StateRunning)
}

func TestScopeErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	p := connect(c, newServer(c, fake))
	p.hello()

	for i, class := range []struct {
		err  errx.Classified
		code ipc.Code
	}{
		{application.ErrForbidden, ipc.CodeForbidden},
		{application.ErrUnauthenticated, ipc.CodeUnauthenticated},
	} {
		fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
			return application.TaskPage{}, errx.ClassifyNew("refused", class.err)
		}
		r := p.call(i+1, ipc.MethodTasksList, map[string]any{"workspace_id": wsID})
		c.Assert(code(c, r), qt.Equals, class.code)
		c.Assert(r.Error.Code, qt.Equals, ipc.RPCCommandFailed)
		c.Assert(r.Error.Message, qt.Equals, "refused")
		c.Assert(r.Error.Data.Retryable, qt.IsFalse)
	}
}

// TestGetTask reads a task with the summary of its origins: Acme's
// typed content and personal evidence, which Acme's key may not process.
func TestGetTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	acme := mustParse(c, orgA, domain.ParseOrganizationID)
	want := application.TaskEntity{Task: task(c, 1, "short"), Organization: acme}
	var got application.GetTask
	fake.get = func(_ context.Context, q application.GetTask) (application.TaskDetail, error) {
		got = q
		if q.ID != want.Task.ID() {
			return application.TaskDetail{}, errx.ClassifyNew("the task does not exist", application.ErrNotFound)
		}
		origins := domain.TaskOrigins(acme, domain.TaskContent{Typed: true, Evidence: []domain.Origin{domain.PersonalOrigin()}})
		return application.TaskDetail{Task: want, Origins: origins}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	res := result[ipc.TaskDetail](c, p.call(1, ipc.MethodTasksGet, map[string]any{"workspace_id": wsID, "id": want.Task.ID().String()}))
	c.Assert(res, qt.DeepEquals, ipc.TaskDetail{
		Task:          ipc.TaskOf(want, time.Time{}),
		OriginSummary: ipc.OriginSummary{Origins: []ipc.Origin{{Scope: "organization", OrganizationID: orgA}, {Scope: "personal"}}},
		Contacts:      []ipc.TaskContact{},
		Links:         []ipc.TaskLink{},
	})
	c.Assert(got.Workspace.String(), qt.Equals, wsID)

	r := p.call(2, ipc.MethodTasksGet, map[string]any{"workspace_id": wsID, "id": taskA})
	c.Assert(code(c, r), qt.Equals, ipc.CodeNotFound)

	r = p.call(3, ipc.MethodTasksGet, map[string]any{"workspace_id": "", "id": "x"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{
		{Field: "workspace_id", Reason: "required", Message: "the workspace_id is required"},
		{Field: "id", Reason: "invalid_id", Message: "the id must be a lowercase canonical UUID"},
	})
	r = p.call(4, ipc.MethodTasksGet, map[string]any{"workspace_id": wsID, "id": taskA, "details": true})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCInvalidParams)
}

func TestClientMethods(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	_, client := registered(c, clientA, domain.ScopeRead)
	client.LastUsedAt = at.Add(time.Hour)
	wire := ipc.Client{
		ID: clientA, Name: "codex-personal", Scopes: []ipc.Scope{"read"}, CreatedAt: at, TokenIssuedAt: at,
		LastUsedAt: at.Add(time.Hour),
	}
	var calls []string
	fake.register = func(_ context.Context, cmd application.RegisterClient) (application.IssuedClient, error) {
		calls = append(calls, "register "+cmd.Name+" "+cmd.Scopes.String())
		return application.IssuedClient{Client: client, TokenFile: issuedFile}, nil
	}
	fake.clients = func(context.Context) ([]application.Client, error) { return []application.Client{client}, nil }
	fake.scopes = func(_ context.Context, name string, s domain.Scopes) (application.Client, error) {
		calls = append(calls, "scopes "+name+" "+s.String())
		return client, nil
	}
	fake.rotate = func(_ context.Context, name string) (application.IssuedClient, error) {
		calls = append(calls, "rotate "+name)
		return application.IssuedClient{Client: client, TokenFile: issuedFile}, nil
	}
	fake.revoke = func(_ context.Context, name string) (application.Client, error) {
		calls = append(calls, "revoke "+name)
		return client, nil
	}
	logs := &logRecorder{}
	p := connect(c, newServerWith(c, fake, func(cfg *local.Config) { cfg.Logger = logs.logger() }))
	p.hello()

	issued := result[ipc.IssuedClient](c, p.call(1, ipc.MethodClientsRegister, map[string]any{"name": "codex-personal"}))
	c.Assert(issued, qt.DeepEquals, ipc.IssuedClient{Client: wire, TokenFile: issuedFile})
	result[ipc.IssuedClient](c, p.call(2, ipc.MethodClientsRegister, map[string]any{"name": "r", "scopes": []string{"read"}}))
	list := result[ipc.ListClientsResult](c, p.call(3, ipc.MethodClientsList, nil))
	c.Assert(list, qt.DeepEquals, ipc.ListClientsResult{Clients: []ipc.Client{wire}})
	c.Assert(result[ipc.Client](c, p.call(4, ipc.MethodClientsSetScopes, map[string]any{
		"name": "codex-personal", "scopes": []string{"write", "read"},
	})), qt.DeepEquals, wire)
	result[ipc.IssuedClient](c, p.call(5, ipc.MethodClientsRotate, map[string]any{"name": "codex-personal"}))
	c.Assert(result[ipc.RevokedClient](c, p.call(6, ipc.MethodClientsRevoke, map[string]any{"name": "codex-personal"})),
		qt.DeepEquals, ipc.RevokedClient{Client: wire})
	c.Assert(calls, qt.DeepEquals, []string{
		"register codex-personal ", "register r read", "scopes codex-personal read write", "rotate codex-personal",
		"revoke codex-personal",
	})

	for i, params := range []map[string]any{
		{"name": "x", "scopes": []string{"read", "admin"}},
		{"name": "x", "scopes": []string{"write"}},
		{"name": "x", "scopes": []string{}},
	} {
		method := ipc.MethodClientsRegister
		if i == 2 {
			method = ipc.MethodClientsSetScopes
		}
		r := p.call(10+i, method, params)
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%v", params))
		c.Assert(r.Error.Data.Fields, qt.HasLen, 1)
		c.Assert(r.Error.Data.Fields[0].Field, qt.Equals, "scopes")
	}
	c.Assert(code(c, p.call(20, ipc.MethodClientsList, map[string]any{"all": true})), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(code(c, p.call(21, ipc.MethodClientsRotate, map[string]any{"name": 5})), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(calls, qt.HasLen, 5, qt.Commentf("refused params reach no command"))

	// A revocation whose file stays answers with the client and a warning.
	fake.revoke = func(context.Context, string) (application.Client, error) {
		return client, errx.ClassifyNew("MCP client codex-personal is revoked, but its token file remains", application.ErrTokenFile)
	}
	revoked := result[ipc.RevokedClient](c, p.call(30, ipc.MethodClientsRevoke, map[string]any{"name": "codex-personal"}))
	c.Assert(revoked.Warning, qt.Equals, "MCP client codex-personal is revoked, but its token file remains")
	c.Assert(logs.find("revoke an MCP client"), qt.HasLen, 1)

	// A token file that could not be written keeps its repair advice.
	fake.rotate = func(context.Context, string) (application.IssuedClient, error) {
		return application.IssuedClient{}, errx.ClassifyNew("rotate the token again", application.ErrTokenFile)
	}
	r := p.call(31, ipc.MethodClientsRotate, map[string]any{"name": "codex-personal"})
	c.Assert(code(c, r), qt.Equals, ipc.CodeInternal)
	c.Assert(r.Error.Code, qt.Equals, ipc.RPCInternalError)
	c.Assert(r.Error.Message, qt.Equals, "rotate the token again")
	c.Assert(logs.find("write an MCP token file"), qt.HasLen, 1)
}

func TestCredentialLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	p := connect(c, newServer(c, fake))

	// The hello params admit members a later version adds, but a
	// credential must be an object.
	r := p.call(1, ipc.MethodHello, map[string]any{
		"client": map[string]any{"name": "x"}, "api": ipc.Supported(), "credential": strings.Repeat("t", 10),
	})
	c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(r.Error.Message, qt.Not(qt.Contains), "tttttttttt")
}
