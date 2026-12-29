package application_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func TestAddSourceAndRouteItsSelectedResource(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	org := e.createOrg("Example Studio")
	cmd := application.AddSource{
		Workspace: e.ws, Key: e.key(), Organization: org.ID(), Provider: "github",
		Account: "314", Resources: []string{"example/second", "example/first"},
		Engine: domain.EngineAPI, Host: "local",
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	}
	first, err := e.svc.AddSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Outcome, qt.Equals, application.OutcomeApplied)
	result, ok := first.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	conn := result.Connection
	c.Assert(conn.Organization(), qt.Equals, org.ID())
	c.Assert(first.Affected, qt.DeepEquals, []application.Affected{
		{Kind: application.KindSourceConnection, ID: conn.ID().String(), Revision: 1},
		{Kind: application.KindSourceAccessProfile, ID: conn.AccessProfile().String(), Revision: 1},
	})

	replay, err := e.svc.AddSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	replayed, ok := replay.Entity.(application.SourceConnectionEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(replayed.Connection.Record(), qt.CmpEquals(cmpDomain), conn.Record())
	c.Assert(replay.CommitSeq, qt.Equals, first.CommitSeq)
	cmd.Account = "315"
	_, err = e.svc.AddSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	held, err := e.svc.GetSourceConnection(c.Context(), e.actor, e.ws, conn.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(held.Record(), qt.CmpEquals(cmpDomain), conn.Record())
	registered, err := e.svc.ListSourceConnections(c.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(registered, qt.HasLen, 1)
	c.Assert(registered[0].Record(), qt.CmpEquals(cmpDomain), held.Record())

	grant, err := e.svc.RouteAcquisition(c.Context(), e.actor, application.RouteAcquisition{
		Workspace: e.ws, Connection: conn.ID(), Resource: "example/first", Capability: domain.CapabilitySearch,
	})
	c.Assert(err, qt.IsNil)
	profile, err := grant.Profile()
	c.Assert(err, qt.IsNil)
	c.Assert(profile.Organization(), qt.Equals, org.ID())
	c.Assert(profile.SourceIdentity(), qt.Equals, "314")
}

func TestAddSourceInvalidResourceLeavesNoAccessProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	cmd := application.AddSource{
		Workspace: e.ws, Key: e.key(), Provider: "github",
		Account: "314", Engine: domain.EngineAPI, Host: "local",
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch},
	}
	_, err := e.svc.AddSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.store.snapshot().routing.profiles, qt.HasLen, 0)
	cmd.Resources = []string{"example/first"}
	_, err = e.svc.AddSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(e.store.snapshot().routing.profiles, qt.HasLen, 1)
}

func TestInstalledSourceRequiresTheOwnersLocalProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, token := e.register("administrator", domain.ScopeAdmin)
	admin := e.login("administrator", token)
	register := func(account, host string, engine domain.AcquisitionEngine, capability domain.AcquisitionCapability) domain.SourceConnection {
		c.Helper()
		added, err := e.svc.AddSource(c.Context(), e.actor, application.AddSource{
			Workspace: e.ws, Key: e.key(), Provider: "slack", Account: account, Resources: []string{"CPLAN"},
			Engine: engine, Host: host, Capabilities: []domain.AcquisitionCapability{capability},
		})
		c.Assert(err, qt.IsNil)
		result, ok := added.Entity.(application.SourceConnectionEntity)
		c.Assert(ok, qt.IsTrue)
		return result.Connection
	}
	local := register("TTEAM/ULOCAL/one", "local", domain.EngineAgentCLI, domain.CapabilityModelAssisted)
	read := func(actor application.Actor, source domain.SourceConnection) error {
		c.Helper()
		conn, err := e.svc.InstalledSource(c.Context(), actor, e.ws, source.ID())
		if err == nil {
			c.Assert(conn.Record(), qt.CmpEquals(cmpDomain), source.Record())
		}
		return err
	}
	c.Assert(read(e.actor, local), qt.IsNil)
	c.Assert(read(admin, local), qt.ErrorIs, application.ErrForbidden)
	c.Assert(read(e.actor, domain.SourceConnection{}), qt.ErrorIs, application.ErrNotFound)
	c.Assert(read(e.actor, register("TTEAM/UAWAY/one", "away", domain.EngineAgentCLI, domain.CapabilityModelAssisted)),
		qt.ErrorIs, application.ErrForbidden)
	c.Assert(read(e.actor, register("TTEAM/UREAD/one", "local", domain.EngineAgentCLI, domain.CapabilitySearch)),
		qt.ErrorIs, application.ErrForbidden)
	c.Assert(read(e.actor, register("TTEAM/UMCP/one", "local", domain.EngineMCP, domain.CapabilityModelAssisted)),
		qt.ErrorIs, application.ErrForbidden)
}
