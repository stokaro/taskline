package keyrouting_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	return w.profileWith(c, n, org, identity, domain.CapabilityDelta, domain.CapabilitySearch)
}

func (w world) profileWith(
	c *qt.C, n int, org domain.OrganizationID, identity string, caps ...domain.AcquisitionCapability,
) domain.SourceAccessProfile {
	c.Helper()
	return w.profileOn(c, n, domain.EngineAPI, org, identity, caps...)
}

// profileOn is a profile of the engine.
func (w world) profileOn(
	c *qt.C, n int, engine domain.AcquisitionEngine, org domain.OrganizationID, identity string, caps ...domain.AcquisitionCapability,
) domain.SourceAccessProfile {
	c.Helper()
	p, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: profileID(c, n), WorkspaceID: w.ws, Engine: engine, Host: "work-laptop", SourceIdentity: identity,
		Organization: org, Capabilities: caps, At: created, By: w.alice,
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

// acquire is a delta acquisition through the connection that sends one
// note of the connection's organization with the content origins given,
// or no content without them.
func (w world) acquire(conn domain.SourceConnection, content ...domain.Origin) keyrouting.AcquisitionRequest {
	req := keyrouting.AcquisitionRequest{
		Workspace: w.ws, Connection: conn.ID(), Resource: acmeRepo, Capability: domain.CapabilityDelta,
	}
	if len(content) > 0 {
		req.Content = []domain.NoteOrigins{{Effective: conn.Organization(), Origins: domain.NewOriginSet(content...)}}
	}
	return req
}

func refusalReason(c *qt.C, err error) keyrouting.AcquisitionReason {
	c.Helper()
	c.Assert(err, qt.ErrorIs, keyrouting.ErrAcquisitionRefused)
	r, ok := errors.AsType[*keyrouting.AcquisitionRefusedError](err)
	c.Assert(ok, qt.IsTrue)
	for _, part := range []string{strconv.Quote(r.Resource), r.Connection.String(), string(r.Reason)} {
		c.Assert(err.Error(), qt.Contains, part, qt.Commentf("the refusal names the resource, the connection and the reason"))
	}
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
	// profilesErr and orgsErr, when set, fail the read of the profiles
	// and of the organizations.
	profilesErr, orgsErr error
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
	return s.profiles, s.profilesErr
}

func (s *sourceStore) Organizations(context.Context, domain.WorkspaceID) ([]domain.Organization, error) {
	return s.orgs, s.orgsErr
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
		if len(req.Content) > 0 {
			req.Content[0].Effective = rapid.SampledFrom([]domain.OrganizationID{{}, w.acme, w.beta}).Draw(t, "effective")
		}
		req.Capability = rapid.SampledFrom(domain.AcquisitionCapabilities()).Draw(t, "capability")

		gr, err := keyrouting.SelectProfile(keyrouting.AcquisitionState{
			Connection: conn, Profiles: present, PersonalSourcesAllowed: func(id domain.OrganizationID) bool { return allowed[id] },
		}, req)
		if want := acquisitionAllowed(conn, present, req, allowed); (err == nil) != want {
			t.Fatalf("granted %v, want %v: %v", err == nil, want, err)
		}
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

// acquisitionAllowed is the oracle of the acquisition rules, written apart
// from the router: the connection's own profile is present, of its owner,
// authorized as its account and allowed the capability, and the source may
// receive every note: an organization's source only content wholly its
// own, and for a model-assisted job or an agent CLI profile only notes
// that belong to it now; a personal source no unknown content and no
// content of an organization that does not allow personal sources.
func acquisitionAllowed(
	conn domain.SourceConnection, present []domain.SourceAccessProfile, req keyrouting.AcquisitionRequest,
	allowed map[domain.OrganizationID]bool,
) bool {
	i := slices.IndexFunc(present, func(p domain.SourceAccessProfile) bool { return p.ID() == conn.AccessProfile() })
	if i < 0 {
		return false
	}
	p, org := present[i], conn.Organization()
	if p.Organization() != org || p.SourceIdentity() != conn.Account() || !p.Allows(req.Capability) {
		return false
	}
	for _, n := range req.Content {
		modelRuns := req.Capability == domain.CapabilityModelAssisted || p.Engine() == domain.EngineAgentCLI
		if !org.IsZero() && modelRuns && n.Effective != org {
			return false
		}
		origins := n.Origins.Origins()
		if len(origins) == 0 || slices.ContainsFunc(origins, func(o domain.Origin) bool { return !originReaches(o, org, allowed) }) {
			return false
		}
	}
	return true
}

// originReaches reports whether content of origin o may reach the source
// of org, personal for the zero org.
func originReaches(o domain.Origin, org domain.OrganizationID, allowed map[domain.OrganizationID]bool) bool {
	switch {
	case !org.IsZero():
		return o == domain.OrganizationOrigin(org)
	case o.Scope == domain.OriginUnknown:
		return false
	case o.Scope == domain.OriginOrganization:
		return allowed[o.Organization]
	default:
		return true
	}
}

// TestModelAcquisitionFollowsTheNote checks rule 5 where a model on the
// organization's credentials processes what the source receives: a
// model-assisted job, and any job of an installed agent CLI profile,
// which runs a model for every job. A note captured from Acme and then
// assigned to Beta belongs to Beta, so neither receives it, while a
// search of an API profile that only sends Acme's own content to Acme's
// source still runs.
func TestModelAcquisitionFollowsTheNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	caps := []domain.AcquisitionCapability{domain.CapabilityModelAssisted, domain.CapabilitySearch, domain.CapabilityDelta}
	api := w.profileWith(c, 9, w.acme, acmeAccount, caps...)
	cli := w.profileOn(c, 10, domain.EngineAgentCLI, w.acme, acmeAccount, caps...)
	acme := domain.NewOriginSet(domain.OrganizationOrigin(w.acme))

	for _, tc := range []struct {
		name       string
		profile    domain.SourceAccessProfile
		capability domain.AcquisitionCapability
		effective  domain.OrganizationID
		ok         bool
	}{
		{"model-assisted, the note is Acme's", api, domain.CapabilityModelAssisted, w.acme, true},
		{"model-assisted, the note moved to Beta", api, domain.CapabilityModelAssisted, w.beta, false},
		{"model-assisted, the note moved to Inbox", api, domain.CapabilityModelAssisted, domain.OrganizationID{}, false},
		{"API search, the note moved to Beta", api, domain.CapabilitySearch, w.beta, true},
		{"agent CLI search, the note is Acme's", cli, domain.CapabilitySearch, w.acme, true},
		{"agent CLI search, the note moved to Beta", cli, domain.CapabilitySearch, w.beta, false},
		{"agent CLI search, the note moved to Inbox", cli, domain.CapabilitySearch, domain.OrganizationID{}, false},
		{"agent CLI delta, the note moved to Beta", cli, domain.CapabilityDelta, w.beta, false},
	} {
		c.Run(tc.name, func(c *qt.C) {
			conn := w.connection(c, 9, w.acme, acmeAccount, tc.profile.ID())
			state := keyrouting.AcquisitionState{Connection: conn, Profiles: []domain.SourceAccessProfile{tc.profile}}
			req := w.acquire(conn)
			req.Capability = tc.capability
			req.Content = []domain.NoteOrigins{{Effective: w.acme, Origins: acme}, {Effective: tc.effective, Origins: acme}}
			g, err := keyrouting.SelectProfile(state, req)
			if tc.ok {
				c.Assert(err, qt.IsNil)
				c.Assert(g.IsZero(), qt.IsFalse)
				return
			}
			c.Assert(refusalReason(c, err), qt.Equals, keyrouting.RefusedContent)
		})
	}
}

// propertySources returns a profile for each owner and account, with the
// delta, search and model-assisted capabilities, and an Acme-account
// connection for each owner on each of those profiles.
func propertySources(c *qt.C, w world) ([]domain.SourceAccessProfile, []domain.SourceConnection) {
	owners := []domain.OrganizationID{{}, w.acme, w.beta}
	accounts := []string{acmeAccount, personalAccount}
	engines := []domain.AcquisitionEngine{domain.EngineAPI, domain.EngineAgentCLI}
	profiles := make([]domain.SourceAccessProfile, 0, len(owners)*len(accounts)*len(engines))
	for _, org := range owners {
		for _, acc := range accounts {
			for _, engine := range engines {
				profiles = append(profiles, w.profileOn(c, len(profiles)+1, engine, org, acc,
					domain.CapabilityDelta, domain.CapabilitySearch, domain.CapabilityModelAssisted))
			}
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

// TestSelectAcquisitionFailsOnAStoreError checks that a failed read of the
// profiles or the organizations grants nothing and returns the store's
// error, with the workspace it read.
func TestSelectAcquisitionFailsOnAStoreError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	profile := w.profile(c, 1, domain.OrganizationID{}, personalAccount)
	conn := w.connection(c, 1, domain.OrganizationID{}, personalAccount, profile.ID())
	errRead := errors.New("the store is closed")
	for _, tc := range []struct {
		name string
		fail func(*sourceStore)
		what string
	}{
		{"profiles", func(s *sourceStore) { s.profilesErr = errRead }, "source access profiles"},
		{"organizations", func(s *sourceStore) { s.orgsErr = errRead }, "organizations"},
	} {
		c.Run(tc.name, func(c *qt.C) {
			store := &sourceStore{
				conns:    map[domain.SourceConnectionID]domain.SourceConnection{conn.ID(): conn},
				profiles: []domain.SourceAccessProfile{profile},
				orgs:     []domain.Organization{w.organization(c, w.acme, true)},
			}
			tc.fail(store)
			g, err := keyrouting.SelectAcquisition(c.Context(), store, w.acquire(conn))
			c.Assert(err, qt.ErrorIs, errRead)
			c.Assert(err, qt.Not(qt.ErrorIs), keyrouting.ErrAcquisitionRefused)
			c.Assert(err.Error(), qt.Contains, tc.what+" of workspace "+w.ws.String())
			c.Assert(g.IsZero(), qt.IsTrue)
		})
	}
}
