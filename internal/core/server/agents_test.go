package server_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func TestAgentServerAdmin(t *testing.T) {
	c := qt.New(t)
	cfg, client := setup(t)
	owner, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	base, stop := serve(t, cfg)
	defer stop()
	visitor := browser{client: client, base: base, token: owner}
	var hello remote.Hello
	visitor.do(t, http.MethodGet, "/api/v1/hello", "", http.StatusOK, &hello)
	c.Assert(hello.Core.Methods, qt.Not(qt.Contains), ipc.MethodAgentsManage)
	ctx := t.Context()
	host, err := cfg.Dial(ctx)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(host.Close(), qt.IsNil) }()
	c.Assert(host.Hello().Methods, qt.Contains, ipc.MethodAgentsManage)
	layout, err := runtime.Locate(cfg.Runtime, filepath.Join(string(cfg.Directory), "workspace"))
	c.Assert(err, qt.IsNil)
	bridge := func(name string, scopes ...ipc.Scope) *local.Client {
		var issued ipc.IssuedClient
		c.Assert(host.Call(ctx, ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: name, Scopes: scopes}, &issued), qt.IsNil)
		raw, readErr := privfile.Read(issued.TokenFile, 256)
		c.Assert(readErr, qt.IsNil)
		cl, dialErr := local.DialAs(ctx, layout.Socket, ipc.ClientInfo{Name: "agent-test"},
			ipc.Credential{Client: name, Token: strings.TrimSpace(string(raw))}, clock.Real{})
		c.Assert(dialErr, qt.IsNil)
		return cl
	}
	reader := bridge("reader")
	defer func() { c.Check(reader.Close(), qt.IsNil) }()
	c.Assert(reader.Hello().Methods, qt.Not(qt.Contains), ipc.MethodAgentsManage)
	admin := bridge("worker-admin", "admin")
	defer func() { c.Check(admin.Close(), qt.IsNil) }()
	c.Assert(admin.Hello().Methods, qt.Contains, ipc.MethodAgentsManage)
	params := ipc.AgentParams{
		WorkspaceID: hello.Core.Workspaces[0].ID,
		Action:      "create", ID: "e3ea5ca7-50ee-47c0-8333-60fdb633da9c", Name: "Travel",
	}
	var fresh ipc.AgentResult
	c.Assert(reader.Call(ctx, ipc.MethodAgentsManage, params, &fresh), qt.IsNotNil)
	c.Assert(admin.Call(ctx, ipc.MethodAgentsManage, params, &fresh), qt.IsNil)
	c.Assert(len(fresh.Issued), qt.Equals, 47)
	c.Assert(host.Call(ctx, ipc.MethodClientsRevoke, ipc.ClientParams{Name: "worker-admin"}, nil), qt.IsNil)
	params.Command = agents.Command{Action: "reset", ID: params.ID, Expected: 1}
	var rotation ipc.AgentResult
	c.Assert(admin.Call(ctx, ipc.MethodAgentsManage, params, &rotation), qt.IsNotNil)
	c.Assert(host.Call(ctx, ipc.MethodAgentsManage, params, &rotation), qt.IsNil)
	c.Assert(rotation.Agents[0].Revision, qt.Equals, int64(2))
	c.Assert(rotation.Issued != fresh.Issued, qt.IsTrue)
	c.Assert(host.Call(ctx, ipc.MethodAgentsManage, params, nil), qt.IsNotNil)
}
