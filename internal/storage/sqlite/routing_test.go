package sqlite_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// newRoutingID returns a fresh identifier of the kind parse reads.
func newRoutingID[T any](f *fixture, parse func(string) (T, error)) T {
	f.c.Helper()
	id, err := parse(f.taskID().String())
	f.c.Assert(err, qt.IsNil)
	return id
}

// routingRecords are a profile and a connection of Acme, a personal
// profile and connection, and a general and an Acme credential, all valid
// for the environment's workspace.
type routingRecords struct {
	acmeProfile, personalProfile domain.SourceAccessProfile
	acmeConn, personalConn       domain.SourceConnection
	general, acmeKey             domain.CredentialEligibility
}

func (e *provenanceEnv) profile(c *qt.C, org domain.OrganizationID, identity string) domain.SourceAccessProfile {
	c.Helper()
	p, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: newRoutingID(e.f, domain.ParseSourceAccessProfileID), WorkspaceID: e.ws, Engine: domain.EngineMCP,
		Host: "work-laptop", SourceIdentity: identity, Organization: org,
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch, domain.CapabilityDelta},
		At:           e.f.clock.Now(), By: e.owner.Principal,
	})
	c.Assert(err, qt.IsNil)
	return p
}

func (e *provenanceEnv) connection(
	c *qt.C, org domain.OrganizationID, account string, profile domain.SourceAccessProfileID,
) domain.SourceConnection {
	c.Helper()
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: newRoutingID(e.f, domain.ParseSourceConnectionID), WorkspaceID: e.ws, Provider: "slack", Account: account,
		Organization: org, Resources: []string{"C042", "C001"}, AccessProfile: profile, At: e.f.clock.Now(), By: e.owner.Principal,
	})
	c.Assert(err, qt.IsNil)
	return conn
}

func (e *provenanceEnv) credential(c *qt.C, org domain.OrganizationID, principal domain.PrincipalID) domain.CredentialEligibility {
	c.Helper()
	in := domain.NewCredentialEligibility{
		ID: newRoutingID(e.f, domain.ParseCredentialID), WorkspaceID: e.ws, Scope: domain.CredentialGeneral, Principal: principal,
		Models: []string{"model-b", "model-a"}, Endpoints: []string{"https://api.example.test/v1", "https://eu.example.test/v1"},
		At: e.f.clock.Now(), By: e.owner.Principal,
	}
	if !org.IsZero() {
		in.Scope, in.Organization = domain.CredentialOrganization, org
	}
	k, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	return k
}

func (e *provenanceEnv) routingRecords(c *qt.C) routingRecords {
	c.Helper()
	var r routingRecords
	r.acmeProfile = e.profile(c, e.acme, "dev@acme.example")
	r.personalProfile = e.profile(c, domain.OrganizationID{}, "me@example.test")
	r.acmeConn = e.connection(c, e.acme, "dev@acme.example", r.acmeProfile.ID())
	r.personalConn = e.connection(c, domain.OrganizationID{}, "me@example.test", r.personalProfile.ID())
	r.general = e.credential(c, domain.OrganizationID{}, e.owner.Principal)
	r.acmeKey = e.credential(c, e.acme, e.owner.Principal)
	return r
}

func (e *provenanceEnv) insertRouting(c *qt.C, r routingRecords) {
	c.Helper()
	err := e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
		return errors.Join(
			tx.InsertSourceAccessProfile(ctx, r.acmeProfile), tx.InsertSourceAccessProfile(ctx, r.personalProfile),
			tx.InsertSourceConnection(ctx, r.acmeConn), tx.InsertSourceConnection(ctx, r.personalConn),
			tx.InsertCredentialEligibility(ctx, r.general), tx.InsertCredentialEligibility(ctx, r.acmeKey),
		)
	})
	c.Assert(err, qt.IsNil)
}

// same compares records by their printed fields: the IDs inside them
// have unexported fields, so the records are not compared directly.
func same(c *qt.C, got, want any) {
	c.Helper()
	c.Assert(fmt.Sprintf("%+v", got), qt.Equals, fmt.Sprintf("%+v", want))
}

func TestRoutingRecordsRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)

	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		profiles, err := tx.SourceAccessProfiles(ctx, e.ws)
		c.Assert(err, qt.IsNil)
		want := []domain.SourceAccessProfile{r.acmeProfile, r.personalProfile}
		slices.SortFunc(want, func(a, b domain.SourceAccessProfile) int { return compareIDs(a.ID().String(), b.ID().String()) })
		c.Assert(profiles, qt.HasLen, 2)
		for i := range want {
			same(c, profiles[i].Record(), want[i].Record())
		}

		for _, conn := range []domain.SourceConnection{r.acmeConn, r.personalConn} {
			got, getErr := tx.SourceConnection(ctx, e.ws, conn.ID())
			c.Assert(getErr, qt.IsNil)
			same(c, got.Record(), conn.Record())
		}

		creds, err := tx.CredentialEligibilities(ctx, e.ws)
		c.Assert(err, qt.IsNil)
		wantCreds := []domain.CredentialEligibility{r.general, r.acmeKey}
		slices.SortFunc(wantCreds, func(a, b domain.CredentialEligibility) int { return compareIDs(a.ID().String(), b.ID().String()) })
		c.Assert(creds, qt.HasLen, 2)
		for i := range wantCreds {
			same(c, creds[i].Record(), wantCreds[i].Record())
		}
		c.Assert(creds[0].Record().Models, qt.DeepEquals, []string{"model-a", "model-b"})
		return nil
	})
	c.Assert(err, qt.IsNil)
}

func compareIDs(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// routeAcme routes a call of the owner over the task with the model and
// endpoint of the environment's credentials.
func (e *provenanceEnv) routeAcme(c *qt.C, svc *application.Service, id domain.TaskID) application.TaskRoute {
	c.Helper()
	route, err := svc.RouteTasks(bounded(c), e.owner, application.RouteTasks{
		Workspace: e.ws, Tasks: []domain.TaskID{id}, Principal: e.owner.Principal,
		Model: "model-a", Endpoint: "https://api.example.test/v1",
	})
	c.Assert(err, qt.IsNil)
	return route
}

// byID returns the credential IDs in the order the store lists them.
func byID(ids ...domain.CredentialID) []domain.CredentialID {
	slices.SortFunc(ids, func(a, b domain.CredentialID) int { return compareIDs(a.String(), b.String()) })
	return ids
}

// grantedIDs returns the credentials a decision grants, in order.
func grantedIDs(d keyrouting.Decision) []domain.CredentialID {
	grants := d.Grants()
	out := make([]domain.CredentialID, 0, len(grants))
	for i := range grants {
		out = append(out, grants[i].CredentialID())
	}
	return out
}

// TestRoutersReadTheStoreAtEveryCall routes real tasks through the core
// and selects a profile through the store's read transaction: a key and a
// profile that the store holds are granted, and the decision follows a
// task's organization at the next call.
func TestRoutersReadTheStoreAtEveryCall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Renew the contract",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme},
	})
	c.Assert(err, qt.IsNil)

	route := e.routeAcme(c, e.svc, id)
	c.Assert(slices.Equal(grantedIDs(route.Decision), byID(r.general.ID(), r.acmeKey.ID())), qt.IsTrue,
		qt.Commentf("granted %v", grantedIDs(route.Decision)))
	c.Assert(route.Notes, qt.HasLen, 1)
	c.Assert(route.Notes[0].ID, qt.Equals, id.String())
	c.Assert(route.Notes[0].Content, qt.Equals, "Renew the contract\n\n\n")

	e.assign(c, id, 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	route = e.routeAcme(c, e.svc, id)
	c.Assert(slices.Equal(grantedIDs(route.Decision), []domain.CredentialID{r.general.ID()}), qt.IsTrue,
		qt.Commentf("a task assigned to Beta loses Acme's key at the next call"))

	acmeTask := e.f.taskID()
	_, err = e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: acmeTask, Title: "Find the contract",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme},
	})
	c.Assert(err, qt.IsNil)
	acquire := func(conn domain.SourceConnectionID) (keyrouting.AcquisitionGrant, error) {
		return e.svc.RouteAcquisition(bounded(c), e.owner, application.RouteAcquisition{
			Workspace: e.ws, Connection: conn, Resource: "C042", Capability: domain.CapabilitySearch, Tasks: []domain.TaskID{acmeTask},
		})
	}
	g, err := acquire(r.acmeConn.ID())
	c.Assert(err, qt.IsNil)
	p, err := g.Profile()
	c.Assert(err, qt.IsNil)
	c.Assert(p.ID(), qt.Equals, r.acmeProfile.ID())
	_, err = acquire(r.personalConn.ID())
	c.Assert(err, qt.ErrorIs, keyrouting.ErrAcquisitionRefused, qt.Commentf("Acme does not allow personal sources"))
}

// hookStore is the store with a hook that runs in each read transaction
// just before the credentials or a source connection are read, with the
// read it precedes.
type hookStore struct {
	*sqlite.Store
	hook func(read string)
}

// The reads a hook of [hookStore] precedes.
const (
	readCredentials = "credentials"
	readConnection  = "connection"
)

func (h hookStore) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	return h.Store.View(ctx, func(ctx context.Context, tx application.ReadTx) error {
		return fn(ctx, hookTx{ReadTx: tx, hook: h.hook})
	})
}

type hookTx struct {
	application.ReadTx
	hook func(read string)
}

func (t hookTx) CredentialEligibilities(ctx context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error) {
	t.hook(readCredentials)
	return t.ReadTx.CredentialEligibilities(ctx, ws)
}

func (t hookTx) SourceConnection(
	ctx context.Context, ws domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	t.hook(readConnection)
	return t.ReadTx.SourceConnection(ctx, ws, id)
}

// hookedService is a service over the store with hook.
func (e *provenanceEnv) hookedService(c *qt.C, hook func(read string)) *application.Service {
	c.Helper()
	svc := application.New(application.Config{
		Store: hookStore{Store: e.s, hook: hook},
		Clock: e.f.clock, IDs: e.f.ids, Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{},
	})
	c.Cleanup(svc.Close)
	return svc
}

// TestRouteTasksReadsOneSnapshot commits a new Acme key from inside
// RouteTasks, after it read the task and before it reads the credentials.
// In one read transaction the decision cannot include that key, while a
// RouteTasks that read the credentials in a transaction of their own
// would see it. The next call grants it.
func TestRouteTasksReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Renew the contract", Group: e.work,
	})
	c.Assert(err, qt.IsNil)

	late := e.credential(c, e.acme, e.owner.Principal)
	committed := false
	hooked := e.hookedService(c, func(read string) {
		if read != readCredentials || committed {
			return
		}
		committed = true
		c.Assert(e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
			return tx.InsertCredentialEligibility(ctx, late)
		}), qt.IsNil)
	})

	route := e.routeAcme(c, hooked, id)
	c.Assert(committed, qt.IsTrue)
	c.Assert(route.Notes[0].Origins.Effective, qt.Equals, e.acme)
	c.Assert(slices.Equal(grantedIDs(route.Decision), byID(r.general.ID(), r.acmeKey.ID())), qt.IsTrue,
		qt.Commentf("a key committed after the snapshot began is no candidate: granted %v", grantedIDs(route.Decision)))
	next := e.routeAcme(c, hooked, id)
	c.Assert(slices.Equal(grantedIDs(next.Decision), byID(r.general.ID(), r.acmeKey.ID(), late.ID())), qt.IsTrue,
		qt.Commentf("the next call reads the key: granted %v", grantedIDs(next.Decision)))
}

// TestRouteAcquisitionReadsOneSnapshot lets Acme allow personal sources
// from inside RouteAcquisition, after it read the task's origins and
// before it reads the connection. In one read transaction the personal
// connection is still refused the Acme task, while a RouteAcquisition that
// read the sources in a transaction of their own would see the setting
// and grant the personal profile. The next call grants it. A
// reassignment of the task at that point would not tell the two apart:
// the second transaction reads no task.
func TestRouteAcquisitionReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	id := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Find the contract", Group: e.work,
	})
	c.Assert(err, qt.IsNil)

	allowed := false
	hooked := e.hookedService(c, func(read string) {
		if read != readConnection || allowed {
			return
		}
		allowed = true
		_, updateErr := e.svc.UpdateOrganization(bounded(c), e.owner, application.UpdateOrganization{
			Workspace: e.ws, Key: e.f.key(), ID: e.acme, ExpectedRevision: 1,
			Patch: domain.OrganizationPatch{PersonalSourcesAllowed: domain.Set(true)},
		})
		c.Assert(updateErr, qt.IsNil)
	})
	acquire := func() (keyrouting.AcquisitionGrant, error) {
		return hooked.RouteAcquisition(bounded(c), e.owner, application.RouteAcquisition{
			Workspace: e.ws, Connection: r.personalConn.ID(), Resource: "C042", Capability: domain.CapabilitySearch,
			Tasks: []domain.TaskID{id},
		})
	}
	_, err = acquire()
	c.Assert(allowed, qt.IsTrue)
	c.Assert(err, qt.ErrorIs, keyrouting.ErrAcquisitionRefused,
		qt.Commentf("a setting committed after the snapshot began does not apply"))
	g, err := acquire()
	c.Assert(err, qt.IsNil, qt.Commentf("the next call reads the setting"))
	p, err := g.Profile()
	c.Assert(err, qt.IsNil)
	c.Assert(p.ID(), qt.Equals, r.personalProfile.ID())
}

func TestSourceConnectionNotFound(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		_, err := tx.SourceConnection(ctx, e.ws, newRoutingID(e.f, domain.ParseSourceConnectionID))
		c.Assert(err, qt.ErrorIs, application.ErrNotFound)
		_, err = tx.SourceConnection(ctx, newRoutingID(e.f, domain.ParseWorkspaceID), r.acmeConn.ID())
		c.Assert(err, qt.ErrorIs, application.ErrNotFound, qt.Commentf("another workspace does not see the connection"))
		profiles, err := tx.SourceAccessProfiles(ctx, newRoutingID(e.f, domain.ParseWorkspaceID))
		c.Assert(err, qt.IsNil)
		c.Assert(profiles, qt.HasLen, 0)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

// TestStoreRefusesRoutingRecordsThatBreakTheSchema writes through the
// store records the domain accepts but the schema refuses, because only
// the schema sees the other rows: a taken ID, a connection whose profile
// is missing or has another owner, an execution principal that is not a
// member, and an organization of no record. A refused write leaves
// nothing behind.
func TestStoreRefusesRoutingRecordsThatBreakTheSchema(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	stranger := newRoutingID(e.f, domain.ParsePrincipalID)
	ghostOrg := newRoutingID(e.f, domain.ParseOrganizationID)

	tests := []struct {
		name  string
		write func(context.Context, application.Tx) error
		want  string
		dup   bool
	}{
		{"a taken profile ID", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceAccessProfile(ctx, r.acmeProfile)
		}, "", true},
		{"a taken connection ID", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceConnection(ctx, r.acmeConn)
		}, "", true},
		{"a taken credential ID", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertCredentialEligibility(ctx, r.general)
		}, "", true},
		{"an Acme connection on a personal profile", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceConnection(ctx, e.connection(c, e.acme, "dev@acme.example", r.personalProfile.ID()))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a personal connection on Acme's profile", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceConnection(ctx, e.connection(c, domain.OrganizationID{}, "dev@acme.example", r.acmeProfile.ID()))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a Beta connection on Acme's profile", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceConnection(ctx, e.connection(c, e.beta, "dev@acme.example", r.acmeProfile.ID()))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a connection on a missing profile", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceConnection(ctx,
				e.connection(c, e.acme, "dev@acme.example", newRoutingID(e.f, domain.ParseSourceAccessProfileID)))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a credential of a principal that is not a member", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertCredentialEligibility(ctx, e.credential(c, domain.OrganizationID{}, stranger))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a credential of an organization of no record", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertCredentialEligibility(ctx, e.credential(c, ghostOrg, e.owner.Principal))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
		{"a profile of an organization of no record", func(ctx context.Context, tx application.Tx) error {
			return tx.InsertSourceAccessProfile(ctx, e.profile(c, ghostOrg, "dev@ghost.example"))
		}, "(?s).*FOREIGN KEY constraint failed.*", false},
	}
	for _, tc := range tests {
		err := e.s.Update(bounded(c), tc.write)
		if tc.dup {
			c.Check(err, qt.ErrorIs, application.ErrDuplicate, qt.Commentf("%s", tc.name))
			continue
		}
		c.Check(err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}

	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		profiles, err := tx.SourceAccessProfiles(ctx, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(profiles, qt.HasLen, 2)
		creds, err := tx.CredentialEligibilities(ctx, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(creds, qt.HasLen, 2)
		return nil
	})
	c.Assert(err, qt.IsNil)
	for table, want := range map[string]int{
		"source_connections": 2, "source_connection_resources": 4, "source_access_profile_capabilities": 4,
		"credential_models": 4, "credential_endpoints": 4,
	} {
		c.Check(column[int](c, e.f.raw(), `SELECT count(*) FROM `+table), qt.DeepEquals, []int{want}, qt.Commentf("%s", table))
	}
}

// TestRawSQLCannotBreakRoutingRecords writes routing rows with plain SQL,
// as another tool could, and checks that the schema refuses each row that
// breaks a rule of docs/data-model.md §8 without the core.
func TestRawSQLCannotBreakRoutingRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	r := e.routingRecords(c)
	e.insertRouting(c, r)
	db := foreignKeys(c, e.f)
	ws, owner, at := e.ws.String(), e.owner.Principal.String(), "2026-11-29T08:00:00.000000Z"
	acme, profile, conn, cred := e.acme.String(), r.acmeProfile.ID().String(), r.acmeConn.ID().String(), r.general.ID().String()
	fresh := func() string { return e.f.taskID().String() }

	const (
		insertProfile = `INSERT INTO source_access_profiles (workspace_id, id, revision, engine, host, source_identity,
			organization_id, owner, created_at, created_by, updated_at, updated_by) VALUES (?, ?, 1, ?, ?, 'id', ?, ?, ?, ?, ?, ?)`
		insertConnection = `INSERT INTO source_connections (workspace_id, id, revision, provider, account, organization_id, owner,
			access_profile_id, created_at, created_by, updated_at, updated_by) VALUES (?, ?, 1, ?, 'acct', ?, ?, ?, ?, ?, ?, ?)`
		insertCredential = `INSERT INTO credential_eligibilities (workspace_id, id, revision, scope, organization_id, principal_id,
			created_at, created_by, updated_at, updated_by) VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?)`
	)
	tests := []struct {
		name  string
		query string
		args  []any
	}{
		{
			"a profile whose owner is not its organization", insertProfile,
			[]any{ws, fresh(), "api", "h", acme, "personal", at, owner, at, owner},
		},
		{
			"a personal profile owned by an organization", insertProfile,
			[]any{ws, fresh(), "api", "h", nil, acme, at, owner, at, owner},
		},
		{"a profile of an unknown engine", insertProfile, []any{ws, fresh(), "browser", "h", nil, "personal", at, owner, at, owner}},
		{"a profile without a host", insertProfile, []any{ws, fresh(), "api", "", nil, "personal", at, owner, at, owner}},
		{
			"a profile with an uppercase ID", insertProfile,
			[]any{ws, "AAAAAAAA-0000-4000-8000-000000000001", "api", "h", nil, "personal", at, owner, at, owner},
		},
		{"a write capability", `INSERT INTO source_access_profile_capabilities VALUES (?, ?, 'write')`, []any{ws, profile}},
		{"a capability of no profile", `INSERT INTO source_access_profile_capabilities VALUES (?, ?, 'delta')`, []any{ws, fresh()}},
		{"an uppercase provider", insertConnection, []any{ws, fresh(), "Slack", acme, acme, profile, at, owner, at, owner}},
		{
			"a connection whose owner is not its organization", insertConnection,
			[]any{ws, fresh(), "slack", acme, "personal", profile, at, owner, at, owner},
		},
		{
			"a personal connection on Acme's profile", insertConnection,
			[]any{ws, fresh(), "slack", nil, "personal", profile, at, owner, at, owner},
		},
		{"an empty resource", `INSERT INTO source_connection_resources VALUES (?, ?, '')`, []any{ws, conn}},
		{"a resource of no connection", `INSERT INTO source_connection_resources VALUES (?, ?, 'C1')`, []any{ws, fresh()}},
		{
			"a general credential with an organization", insertCredential,
			[]any{ws, fresh(), "general", acme, owner, at, owner, at, owner},
		},
		{"an organization credential without one", insertCredential, []any{ws, fresh(), "organization", nil, owner, at, owner, at, owner}},
		{"a credential of an unknown scope", insertCredential, []any{ws, fresh(), "team", nil, owner, at, owner, at, owner}},
		{"a credential of a stranger", insertCredential, []any{ws, fresh(), "general", nil, fresh(), at, owner, at, owner}},
		{"a model of no credential", `INSERT INTO credential_models VALUES (?, ?, 'm')`, []any{ws, fresh()}},
		{"an empty endpoint", `INSERT INTO credential_endpoints VALUES (?, ?, '')`, []any{ws, cred}},
	}
	for _, tc := range tests {
		_, err := db.ExecContext(bounded(c), tc.query, tc.args...)
		c.Check(err, qt.ErrorMatches, "(?s).*(CHECK|FOREIGN KEY) constraint failed.*", qt.Commentf("%s", tc.name))
	}
	_, err := db.ExecContext(bounded(c), insertProfile, ws, fresh(), "api", "h", acme, acme, at, owner, at, owner)
	c.Assert(err, qt.IsNil, qt.Commentf("a well-formed row passes, so the refusals above are not about the statement"))
}

// TestCorruptRoutingRecordsAreRefused reads records that another tool
// stored without a list the domain requires: each read reports corrupt
// data and names the record.
func TestCorruptRoutingRecordsAreRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ws, owner, at := e.ws.String(), e.owner.Principal.String(), "2026-11-29T08:00:00.000000Z"
	profile, conn, cred := e.f.taskID().String(), e.f.taskID().String(), e.f.taskID().String()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{
			`INSERT INTO source_access_profiles (workspace_id, id, revision, engine, host, source_identity, owner, created_at,
			created_by, updated_at, updated_by) VALUES (?, ?, 1, 'api', 'h', 'me', 'personal', ?, ?, ?, ?)`,
			[]any{ws, profile, at, owner, at, owner},
		},
		{
			`INSERT INTO source_connections (workspace_id, id, revision, provider, account, owner, access_profile_id, created_at,
			created_by, updated_at, updated_by) VALUES (?, ?, 1, 'slack', 'me', 'personal', ?, ?, ?, ?, ?)`,
			[]any{ws, conn, profile, at, owner, at, owner},
		},
		{`INSERT INTO credential_eligibilities (workspace_id, id, revision, scope, principal_id, created_at, created_by,
			updated_at, updated_by) VALUES (?, ?, 1, 'general', ?, ?, ?, ?, ?)`, []any{ws, cred, owner, at, owner, at, owner}},
		{`INSERT INTO credential_models VALUES (?, ?, 'm')`, []any{ws, cred}},
	} {
		_, err := e.f.raw().ExecContext(bounded(c), q.sql, q.args...)
		c.Assert(err, qt.IsNil)
	}
	connID, err := domain.ParseSourceConnectionID(conn)
	c.Assert(err, qt.IsNil)
	for _, r := range []struct {
		name string
		read func(context.Context, application.ReadTx) error
		msg  string
	}{
		{"a profile", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.SourceAccessProfiles(ctx, e.ws)
			return err
		}, `read a source access profile: restore source access profile ` + profile + `: capabilities: .* list is empty`},
		{"a connection", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.SourceConnection(ctx, e.ws, connID)
			return err
		}, `read a source connection: restore source connection ` + conn + `: resources: .* list is empty`},
		{"a credential", func(ctx context.Context, tx application.ReadTx) (err error) {
			_, err = tx.CredentialEligibilities(ctx, e.ws)
			return err
		}, `read a credential eligibility: restore credential eligibility ` + cred + `: endpoints: .* list is empty`},
	} {
		err = e.s.View(bounded(c), r.read)
		assertCorrupt(c, err)
		c.Check(err, qt.ErrorMatches, `(?s).*`+r.msg+`.*`, qt.Commentf("%s", r.name))
	}
}
