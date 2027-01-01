package local

import (
	"context"
	"encoding/json/v2"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type hostAdmin struct {
	Service
	actor application.Actor
	ws    domain.WorkspaceID
}

func (a *hostAdmin) AuthorizeAgentAdmin(_ context.Context, who application.Actor, ws domain.WorkspaceID) error {
	if who != a.actor || ws != a.ws {
		return application.ErrForbidden
	}
	return nil
}

func TestAgentCommandsRequireCurrentAdminAndWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	owner, err := domain.ParsePrincipalID("ac790051-988f-4f5c-bb29-94603e010da2")
	c.Assert(err, qt.IsNil)
	client, err := domain.ParseClientID("ac790051-988f-4f5c-bb29-94603e010da3")
	c.Assert(err, qt.IsNil)
	ws, err := domain.ParseWorkspaceID("ac790051-988f-4f5c-bb29-94603e010da4")
	c.Assert(err, qt.IsNil)
	admin := &hostAdmin{actor: application.Actor{Principal: owner, Client: client}, ws: ws}
	var registry agents.Registry
	c.Assert(registry.Bind(filepath.Join(c.TempDir(), "agents"), "server", 1, clock.Real{}), qt.IsNil)
	defer registry.Close()
	s := NewServer(Config{Service: admin, Agents: &registry})
	p := ipc.AgentParams{
		WorkspaceID: ws.String(), Action: "create", Name: "Office",
		ID: "ac790051-988f-4f5c-bb29-94603e010da5",
	}
	invoke := func(actor application.Actor) (any, error) {
		c.Helper()
		raw, encodeErr := json.Marshal(p)
		c.Assert(encodeErr, qt.IsNil)
		return s.manageAgents(t.Context(), actor, raw)
	}
	_, err = invoke(application.Actor{Principal: owner})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	p.WorkspaceID = owner.String()
	_, err = invoke(admin.actor)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	p.WorkspaceID = "invalid"
	_, err = invoke(admin.actor)
	c.Assert(err, qt.IsNotNil)
	p.WorkspaceID = ws.String()
	result, err := invoke(admin.actor)
	c.Assert(err, qt.IsNil)
	receipt, ok := result.(ipc.AgentResult)
	c.Assert(ok, qt.IsTrue)
	c.Assert(receipt.Agents, qt.HasLen, 1)
	c.Assert(receipt.Issued, qt.HasLen, 47)
	a := receipt.Agents[0]
	p.Command = agents.Command{Action: "disable", ID: a.ID, Expected: a.Revision + 1}
	_, err = invoke(admin.actor)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	p.Expected = a.Revision
	_, err = invoke(admin.actor)
	c.Assert(err, qt.IsNil)
}
