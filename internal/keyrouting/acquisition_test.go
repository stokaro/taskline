package keyrouting_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

const (
	acmeAccount     = "dev@acme.example"
	personalAccount = "me@example.test"
	acmeRepo        = "acme/web"
)

func profileID(c *qt.C, n int) domain.SourceAccessProfileID {
	c.Helper()
	return parse(c, domain.ParseSourceAccessProfileID, fmt.Sprintf("0f000000-0000-4000-8000-%012x", n))
}

func connectionID(c *qt.C, n int) domain.SourceConnectionID {
	c.Helper()
	return parse(c, domain.ParseSourceConnectionID, fmt.Sprintf("0d000000-0000-4000-8000-%012x", n))
}

func (w world) profile(c *qt.C, n int, org domain.OrganizationID, identity string) domain.SourceAccessProfile {
	c.Helper()
	p, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: profileID(c, n), WorkspaceID: w.ws, Engine: domain.EngineAPI, Host: "work-laptop", SourceIdentity: identity,
		Organization: org, Capabilities: []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilitySearch},
		At: created, By: w.alice,
	})
	c.Assert(err, qt.IsNil)
	return p
}

func (w world) connection(
	c *qt.C, n int, org domain.OrganizationID, account string, profile domain.SourceAccessProfileID,
) domain.SourceConnection {
	c.Helper()
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: connectionID(c, n), WorkspaceID: w.ws, Provider: "github", Account: account, Organization: org,
		Resources: []string{acmeRepo, "acme/api"}, AccessProfile: profile, At: created, By: w.alice,
	})
	c.Assert(err, qt.IsNil)
	return conn
}

func (w world) acquire(conn domain.SourceConnection, content ...domain.Origin) keyrouting.AcquisitionRequest {
	return keyrouting.AcquisitionRequest{
		Workspace: w.ws, Connection: conn.ID(), Resource: acmeRepo, Capability: domain.CapabilityDelta,
		Content: domain.NewOriginSet(content...),
	}
}

func refusalReason(c *qt.C, err error) keyrouting.AcquisitionReason {
	c.Helper()
	c.Assert(err, qt.ErrorIs, keyrouting.ErrAcquisitionRefused)
	r, ok := errors.AsType[*keyrouting.AcquisitionRefusedError](err)
	c.Assert(ok, qt.IsTrue)
	return r.Reason
}

// TestAcquisitionMatrix checks the acquisition half of the routing
// matrix (docs/security-and-policy.md §1): an organization's resource is
// acquired only through that organization's own profile, a personal
// resource through a personal profile, and nothing is substituted when
// that profile cannot serve, not even a profile with the same source
// identity.
func TestAcquisitionMatrix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	none := domain.OrganizationID{}
	acmeProfile := w.profile(c, 1, w.acme, acmeAccount)
	betaProfile := w.profile(c, 2, w.beta, acmeAccount)
	personalProfile := w.profile(c, 3, none, personalAccount)
	generalLike := w.profile(c, 4, none, acmeAccount)
	profiles := []domain.SourceAccessProfile{betaProfile, personalProfile, generalLike, acmeProfile}

	acmeConn := w.connection(c, 1, w.acme, acmeAccount, acmeProfile.ID())
	personalConn := w.connection(c, 2, none, personalAccount, personalProfile.ID())
	acmeOnBeta := w.connection(c, 3, w.acme, acmeAccount, betaProfile.ID())
	acmeOnPersonal := w.connection(c, 4, w.acme, acmeAccount, generalLike.ID())
	personalOnAcme := w.connection(c, 5, none, acmeAccount, acmeProfile.ID())
	acmeMissing := w.connection(c, 6, w.acme, acmeAccount, profileID(c, 99))
	acmeOtherAccount := w.connection(c, 7, w.acme, "ops@acme.example", acmeProfile.ID())

	tests := []struct {
		name string
		conn domain.SourceConnection
		req  func(keyrouting.AcquisitionRequest) keyrouting.AcquisitionRequest
		want domain.SourceAccessProfileID
		why  keyrouting.AcquisitionReason
	}{
		{name: "Acme resource through Acme's profile", conn: acmeConn, want: acmeProfile.ID()},
		{name: "personal resource through a personal profile", conn: personalConn, want: personalProfile.ID()},
		{name: "Acme connection naming Beta's profile", conn: acmeOnBeta, why: keyrouting.RefusedProfileOwner},
		{name: "Acme connection naming a personal profile", conn: acmeOnPersonal, why: keyrouting.RefusedProfileOwner},
		{name: "personal connection naming Acme's profile", conn: personalOnAcme, why: keyrouting.RefusedProfileOwner},
		{name: "Acme profile gone, others with the identity remain", conn: acmeMissing, why: keyrouting.RefusedProfileMissing},
		{name: "profile authorized as another account", conn: acmeOtherAccount, why: keyrouting.RefusedIdentity},
		{
			name: "resource not selected", conn: acmeConn, why: keyrouting.RefusedResource,
			req: func(r keyrouting.AcquisitionRequest) keyrouting.AcquisitionRequest {
				r.Resource = "acme/infra"
				return r
			},
		},
		{
			name: "capability not allowed", conn: acmeConn, why: keyrouting.RefusedCapability,
			req: func(r keyrouting.AcquisitionRequest) keyrouting.AcquisitionRequest {
				r.Capability = domain.CapabilityModelAssisted
				return r
			},
		},
		{
			name: "another connection than requested", conn: acmeConn, why: keyrouting.RefusedConnection,
			req: func(r keyrouting.AcquisitionRequest) keyrouting.AcquisitionRequest {
				r.Connection = personalConn.ID()
				return r
			},
		},
		{
			name: "connection of another workspace", conn: acmeConn, why: keyrouting.RefusedConnection,
			req: func(r keyrouting.AcquisitionRequest) keyrouting.AcquisitionRequest {
				r.Workspace = w.otherWS
				return r
			},
		},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			req := w.acquire(tc.conn)
			if tc.req != nil {
				req = tc.req(req)
			}
			g, err := keyrouting.SelectProfile(keyrouting.AcquisitionState{Connection: tc.conn, Profiles: profiles}, req)
			if tc.why != "" {
				c.Assert(refusalReason(c, err), qt.Equals, tc.why)
				c.Assert(g.IsZero(), qt.IsTrue)
				return
			}
			c.Assert(err, qt.IsNil)
			p, err := g.Profile()
			c.Assert(err, qt.IsNil)
			c.Assert(p.ID(), qt.Equals, tc.want)
			c.Assert(p.Organization(), qt.Equals, tc.conn.Organization())
			c.Assert(g.Origin(), qt.Equals, tc.conn.Origin(), qt.Commentf("evidence keeps the source's origin"))
			c.Assert(g.Connection().ID(), qt.Equals, tc.conn.ID())
			c.Assert(g.Resource(), qt.Equals, acmeRepo)
			c.Assert(g.Capability(), qt.Equals, domain.CapabilityDelta)
		})
	}
}

// TestAcquisitionContent checks what content a source may receive: an
// organization's source only content wholly of that organization; a
// personal source personal content, and an organization's content only
// while every organization in it allows personal sources; unknown content
// reaches no personal source.
func TestAcquisitionContent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	none := domain.OrganizationID{}
	acmeProfile, personalProfile := w.profile(c, 1, w.acme, acmeAccount), w.profile(c, 2, none, personalAccount)
	profiles := []domain.SourceAccessProfile{acmeProfile, personalProfile}
	acmeConn := w.connection(c, 1, w.acme, acmeAccount, acmeProfile.ID())
	personalConn := w.connection(c, 2, none, personalAccount, personalProfile.ID())
	acme, beta := domain.OrganizationOrigin(w.acme), domain.OrganizationOrigin(w.beta)
	allowAcme := func(id domain.OrganizationID) bool { return id == w.acme }

	for _, tc := range []struct {
		name    string
		conn    domain.SourceConnection
		allows  func(domain.OrganizationID) bool
		content []domain.Origin
		ok      bool
	}{
		{"Acme source, no content", acmeConn, nil, nil, true},
		{"Acme source, Acme content", acmeConn, nil, []domain.Origin{acme}, true},
		{"Acme source, Acme and Beta content", acmeConn, nil, []domain.Origin{acme, beta}, false},
		{"Acme source, personal content", acmeConn, nil, []domain.Origin{domain.PersonalOrigin()}, false},
		{"Acme source, Acme and unknown content", acmeConn, allowAcme, []domain.Origin{acme, domain.UnknownOrigin()}, false},
		{"personal source, no content", personalConn, nil, nil, true},
		{"personal source, personal content", personalConn, nil, []domain.Origin{domain.PersonalOrigin()}, true},
		{"personal source, Acme content, setting off", personalConn, nil, []domain.Origin{acme}, false},
		{"personal source, Acme content, setting on", personalConn, allowAcme, []domain.Origin{acme}, true},
		{
			"personal source, Acme and personal content, setting on", personalConn, allowAcme,
			[]domain.Origin{acme, domain.PersonalOrigin()},
			true,
		},
		{"personal source, Acme and Beta content, only Acme on", personalConn, allowAcme, []domain.Origin{acme, beta}, false},
		{"personal source, unknown content", personalConn, allowAcme, []domain.Origin{domain.UnknownOrigin()}, false},
	} {
		c.Run(tc.name, func(c *qt.C) {
			_, err := keyrouting.SelectProfile(keyrouting.AcquisitionState{
				Connection: tc.conn, Profiles: profiles, PersonalSourcesAllowed: tc.allows,
			}, w.acquire(tc.conn, tc.content...))
			if tc.ok {
				c.Assert(err, qt.IsNil)
				return
			}
			c.Assert(refusalReason(c, err), qt.Equals, keyrouting.RefusedContent)
		})
	}
}

func TestSelectProfileRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	p := w.profile(c, 1, w.acme, acmeAccount)
	conn := w.connection(c, 1, w.acme, acmeAccount, p.ID())
	for _, tc := range []struct {
		name   string
		change func(*keyrouting.AcquisitionRequest)
		field  string
	}{
		{"no workspace", func(r *keyrouting.AcquisitionRequest) { r.Workspace = domain.WorkspaceID{} }, "workspace_id"},
		{"no connection", func(r *keyrouting.AcquisitionRequest) { r.Connection = domain.SourceConnectionID{} }, "connection_id"},
		{"no resource", func(r *keyrouting.AcquisitionRequest) { r.Resource = "" }, "resource"},
		{"a write capability", func(r *keyrouting.AcquisitionRequest) { r.Capability = "write" }, "capability"},
	} {
		c.Run(tc.name, func(c *qt.C) {
			req := w.acquire(conn)
			tc.change(&req)
			_, err := keyrouting.SelectProfile(keyrouting.AcquisitionState{Connection: conn, Profiles: []domain.SourceAccessProfile{p}}, req)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue)
			c.Assert(fe.Field, qt.Equals, tc.field)
		})
	}

	var g keyrouting.AcquisitionGrant
	_, err := g.Profile()
	c.Assert(err, qt.ErrorIs, keyrouting.ErrNoGrant)
}

// sourceStore is a store whose source records change between reads.
type sourceStore struct {
	conns    map[domain.SourceConnectionID]domain.SourceConnection
	profiles []domain.SourceAccessProfile
	orgs     []domain.Organization
	reads    int
}

var errNoConnection = errors.New("no such connection")

func (s *sourceStore) SourceConnection(
	_ context.Context, _ domain.WorkspaceID, id domain.SourceConnectionID,
) (domain.SourceConnection, error) {
	s.reads++
	conn, ok := s.conns[id]
	if !ok {
		return domain.SourceConnection{}, errNoConnection
	}
	return conn, nil
}

func (s *sourceStore) SourceAccessProfiles(context.Context, domain.WorkspaceID) ([]domain.SourceAccessProfile, error) {
	return s.profiles, nil
}

func (s *sourceStore) Organizations(context.Context, domain.WorkspaceID) ([]domain.Organization, error) {
	return s.orgs, nil
}

func (w world) organization(c *qt.C, id domain.OrganizationID, allowed bool) domain.Organization {
	c.Helper()
	o, err := domain.RestoreOrganization(domain.OrganizationRecord{
		ID: id, WorkspaceID: w.ws, Revision: 1, Name: "Acme", NameKey: "acme", PersonalSourcesAllowed: allowed,
		CreatedAt: created, CreatedBy: w.alice, UpdatedAt: created, UpdatedBy: w.alice,
	})
	c.Assert(err, qt.IsNil)
	return o
}

// TestSelectAcquisitionReadsStateAtEveryCall checks that no decision is
// cached: turning an organization's personal sources setting off, or
// removing the profile, refuses the next call.
func TestSelectAcquisitionReadsStateAtEveryCall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	ctx := t.Context()
	personalProfile := w.profile(c, 1, domain.OrganizationID{}, personalAccount)
	personalConn := w.connection(c, 1, domain.OrganizationID{}, personalAccount, personalProfile.ID())
	store := &sourceStore{
		conns:    map[domain.SourceConnectionID]domain.SourceConnection{personalConn.ID(): personalConn},
		profiles: []domain.SourceAccessProfile{personalProfile},
		orgs:     []domain.Organization{w.organization(c, w.acme, true)},
	}
	req := w.acquire(personalConn, domain.OrganizationOrigin(w.acme))

	g, err := keyrouting.SelectAcquisition(ctx, store, req)
	c.Assert(err, qt.IsNil)
	c.Assert(g.IsZero(), qt.IsFalse)

	store.orgs = []domain.Organization{w.organization(c, w.acme, false)}
	_, err = keyrouting.SelectAcquisition(ctx, store, req)
	c.Assert(refusalReason(c, err), qt.Equals, keyrouting.RefusedContent, qt.Commentf("the setting turned off applies at once"))

	_, err = keyrouting.SelectAcquisition(ctx, store, w.acquire(personalConn))
	c.Assert(err, qt.IsNil, qt.Commentf("a scan that sends no content still runs"))

	store.profiles = nil
	_, err = keyrouting.SelectAcquisition(ctx, store, w.acquire(personalConn))
	c.Assert(refusalReason(c, err), qt.Equals, keyrouting.RefusedProfileMissing)
	c.Assert(store.reads, qt.Equals, 4)

	req.Connection = connectionID(c, 9)
	_, err = keyrouting.SelectAcquisition(ctx, store, req)
	c.Assert(err, qt.ErrorIs, errNoConnection)
}

// TestSelectProfileProperties checks over random connections and
// profiles that a grant always uses the connection's own profile, with
// the connection's organization and account, and that any content it
// lets through is content the source may receive.
func TestSelectProfileProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	g := routingGen{w: w, orgs: []domain.OrganizationID{w.acme, w.beta}}
	profiles, conns := propertySources(c, w)

	rapid.Check(t, func(t *rapid.T) {
		conn := rapid.SampledFrom(conns).Draw(t, "connection")
		present := make([]domain.SourceAccessProfile, 0, len(profiles))
		for i := range profiles {
			if rapid.Bool().Draw(t, fmt.Sprintf("profile %d present", i)) {
				present = append(present, profiles[i])
			}
		}
		allowed := map[domain.OrganizationID]bool{w.acme: rapid.Bool().Draw(t, "Acme allows"), w.beta: rapid.Bool().Draw(t, "Beta allows")}
		content := make([]domain.Origin, rapid.IntRange(0, 3).Draw(t, "content"))
		for i := range content {
			content[i] = g.origin(t, fmt.Sprintf("content %d", i))
		}
		req := w.acquire(conn, content...)
		req.Capability = rapid.SampledFrom(domain.AcquisitionCapabilities()).Draw(t, "capability")

		gr, err := keyrouting.SelectProfile(keyrouting.AcquisitionState{
			Connection: conn, Profiles: present, PersonalSourcesAllowed: func(id domain.OrganizationID) bool { return allowed[id] },
		}, req)
		if err != nil {
			if !errors.Is(err, keyrouting.ErrAcquisitionRefused) {
				t.Fatalf("a valid request fails without a refusal: %v", err)
			}
			return
		}
		checkAcquisitionGrant(t, gr, req)
		for _, o := range content {
			checkReceived(t, conn, o, allowed)
		}
	})
}

// propertySources returns a profile for each owner and account, and an
// Acme-account connection for each owner on each of those profiles.
func propertySources(c *qt.C, w world) ([]domain.SourceAccessProfile, []domain.SourceConnection) {
	owners := []domain.OrganizationID{{}, w.acme, w.beta}
	accounts := []string{acmeAccount, personalAccount}
	profiles := make([]domain.SourceAccessProfile, 0, len(owners)*len(accounts))
	for _, org := range owners {
		for _, acc := range accounts {
			profiles = append(profiles, w.profile(c, len(profiles)+1, org, acc))
		}
	}
	conns := make([]domain.SourceConnection, 0, len(owners)*len(profiles))
	for _, org := range owners {
		for i := range profiles {
			conns = append(conns, w.connection(c, len(conns)+1, org, acmeAccount, profiles[i].ID()))
		}
	}
	return profiles, conns
}

// checkAcquisitionGrant checks that the grant uses the connection's own
// profile, of its owner, authorized as its account and allowed the
// capability.
func checkAcquisitionGrant(t *rapid.T, gr keyrouting.AcquisitionGrant, req keyrouting.AcquisitionRequest) {
	conn := gr.Connection()
	p, err := gr.Profile()
	if err != nil {
		t.Fatal(err)
	}
	if conn.ID() != req.Connection || p.ID() != conn.AccessProfile() || p.Organization() != conn.Organization() ||
		p.SourceIdentity() != conn.Account() {
		t.Fatalf("connection %v is served by profile %v of %v", conn.ID(), p.ID(), p.Organization())
	}
	if !p.Allows(req.Capability) {
		t.Fatalf("profile %v is granted capability %s", p.ID(), req.Capability)
	}
}

// checkReceived checks one origin of content a source received: an
// organization's source only its own content; a personal source no
// unknown content and no content of an organization that does not allow
// personal sources.
func checkReceived(t *rapid.T, conn domain.SourceConnection, o domain.Origin, allowed map[domain.OrganizationID]bool) {
	org := conn.Organization()
	switch {
	case !org.IsZero() && o != domain.OrganizationOrigin(org):
		t.Fatalf("the source of %v receives %+v", org, o)
	case org.IsZero() && o.Scope == domain.OriginUnknown:
		t.Fatal("a personal source receives content of unknown origin")
	case org.IsZero() && o.Scope == domain.OriginOrganization && !allowed[o.Organization]:
		t.Fatalf("a personal source receives content of %v, which does not allow it", o.Organization)
	}
}
