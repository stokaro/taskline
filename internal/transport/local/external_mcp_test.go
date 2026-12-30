package local_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type privateConnections map[string][]byte

func (k privateConnections) Get(_ context.Context, ref string) ([]byte, error) {
	if v, ok := k[ref]; ok {
		return v, nil
	}
	return nil, contract.ErrSecretNotFound
}

func (k privateConnections) Put(_ context.Context, ref string, value []byte) error {
	k[ref] = value
	return nil
}

func (k privateConnections) Delete(_ context.Context, ref string) error {
	delete(k, ref)
	return nil
}

func TestOwnerConfiguresPrivateMCPWithoutRevealingCredentials(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	keys := privateConnections{}
	r, s := recorded(c, func(cfg *local.Config) { cfg.MCP = mcpaccess.New(keys) })
	p := connect(c, s)
	p.hello()
	params := ipc.MCPParams{WorkspaceID: wsID, ConnectionID: recordedID, Action: "configure"}
	profile := `{"executable":"/missing-taskline-fixture","directory":"/","env":["SECRET=synthetic-canary"]}`
	params.Profile = ipc.Token(base64.RawStdEncoding.EncodeToString([]byte(profile)))
	answer := p.call(2, ipc.MethodSourcesMCP, params)
	got := result[ipc.MCPResult](c, answer)
	c.Assert(got.Status.Connected, qt.IsTrue)
	c.Assert(string(answer.Result), qt.Not(qt.Contains), "synthetic-canary")
	c.Assert(string(answer.Result), qt.Not(qt.Contains), params.Profile.Reveal())
	params.Profile = ""
	for i, action := range []string{"status", "history", "refresh", "decline", "approve", "set", "login", "invalid", "remove"} {
		params.Action = action
		resp := p.call(i+3, ipc.MethodSourcesMCP, params)
		switch action {
		case "status", "history":
			c.Assert(result[ipc.MCPResult](c, resp).Status.Health, qt.Equals, "unchecked")
		case "remove":
			c.Assert(result[ipc.MCPResult](c, resp).Status.Health, qt.Equals, "disconnected")
		default:
			c.Assert(resp.Error, qt.IsNotNil, qt.Commentf("%s", action))
			c.Assert(resp.Error.Message, qt.Not(qt.Contains), "synthetic-canary")
		}
	}
	asClient(c, r.fakeService, domain.ScopeAdmin)
	client := connect(c, s)
	result[ipc.HelloResult](c, client.call(1, ipc.MethodHello, clientHello("codex-personal")))
	c.Assert(code(c, client.call(2, ipc.MethodSourcesMCP, params)), qt.Equals, ipc.CodeForbidden)
}

func TestPrivateMCPRejectsMalformedRequestsAndMissingSecretStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r, s := recorded(c, func(*local.Config) {})
	got := r.transcript(s, []exchange{
		{ipc.MethodSourcesMCP, `,"action":42`},
		{ipc.MethodSourcesMCP, `,"action":"status","connection_id":"bad"`},
		{ipc.MethodSourcesMCP, `,"action":"remove","connection_id":"` + recordedID + `"`},
	})
	c.Assert(got, qt.Contains, "MCP requires the local secret store")
	c.Assert(got, qt.Not(qt.Contains), "< {")
}

func TestApprovalCannotExecuteWithoutARecheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := c.Context()
	manager := mcpaccess.New(privateConnections{})
	r, s := recorded(c, func(cfg *local.Config) { cfg.MCP = manager })
	conn, err := r.MCPSource(ctx, application.Actor{}, mustParse(c, wsID, domain.ParseWorkspaceID),
		mustParse(c, recordedID, domain.ParseSourceConnectionID))
	c.Assert(err, qt.IsNil)
	dir := c.TempDir()
	script, err := filepath.Abs("../../connectors/mcpaccess/testdata/server.sh")
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(dir, "mode"), []byte("original"), 0o600), qt.IsNil)
	profile, err := json.Marshal(map[string]any{
		"executable": "/bin/sh", "directory": dir, "arguments": []string{script}, "env": []string{"ACCOUNT=account-canary", "HINT=true"},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(manager.Configure(ctx, conn, profile), qt.IsNil)
	check := func(context.Context, mcpaccess.Scope) error { return nil }
	scope := mcpaccess.Scope{Run: "run", Credential: "key", Inputs: "snapshot"}
	offers, err := manager.Offers(ctx, conn, scope, check)
	c.Assert(err, qt.IsNil)
	c.Assert(offers, qt.HasLen, 2)
	call, _, err := manager.Invoke(ctx, conn, mcpaccess.Request{
		Name: "edit", Generation: offers[0].Generation, Arguments: map[string]any{"message": "approved text"}, Scope: scope,
	}, check)
	c.Assert(err, qt.IsNil)
	p := connect(c, s)
	p.hello()
	params := ipc.MCPParams{WorkspaceID: wsID, ConnectionID: recordedID, Action: "approve", CallID: call.ID}
	c.Assert(p.call(2, ipc.MethodSourcesMCP, params).Error, qt.IsNotNil)
	_, err = os.Stat(filepath.Join(dir, "calls"))
	c.Assert(os.IsNotExist(err), qt.IsTrue)
	_, s = recorded(c, func(cfg *local.Config) {
		cfg.MCP = manager
		cfg.MCPCheck = func(_ context.Context, _ application.Actor, current domain.SourceConnection, got mcpaccess.Scope) error {
			if current.ID() != conn.ID() || got != scope {
				return application.ErrForbidden
			}
			return nil
		}
	})
	p = connect(c, s)
	p.hello()
	c.Assert(p.call(2, ipc.MethodSourcesMCP, params).Error, qt.IsNil)
	_, err = os.Stat(filepath.Join(dir, "calls"))
	c.Assert(err, qt.IsNil)
}
