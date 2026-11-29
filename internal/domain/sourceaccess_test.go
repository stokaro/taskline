package domain_test

import (
	"errors"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func profileID(c *qt.C, n byte) domain.SourceAccessProfileID {
	c.Helper()
	id, err := domain.ParseSourceAccessProfileID("0f000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

func connectionID(c *qt.C, n byte) domain.SourceConnectionID {
	c.Helper()
	id, err := domain.ParseSourceConnectionID("0d000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

// newProfile is a valid input for an Acme profile on a work laptop.
func newProfile(c *qt.C) domain.NewSourceAccessProfile {
	c.Helper()
	f := fixed(c)
	return domain.NewSourceAccessProfile{
		ID: profileID(c, 1), WorkspaceID: f.workspace, Engine: domain.EngineAgentCLI, Host: " work-laptop ",
		SourceIdentity: "dev@acme.example", Organization: orgID(c, 1),
		Capabilities: []domain.AcquisitionCapability{domain.CapabilitySearch, domain.CapabilityDelta}, At: created, By: f.owner,
	}
}

// newConnection is a valid input for an Acme GitHub connection that the
// profile of newProfile acquires.
func newConnection(c *qt.C) domain.NewSourceConnection {
	c.Helper()
	f := fixed(c)
	return domain.NewSourceConnection{
		ID: connectionID(c, 1), WorkspaceID: f.workspace, Provider: "github", Account: "dev@acme.example",
		Organization: orgID(c, 1), Resources: []string{"acme/web", " acme/api"}, AccessProfile: profileID(c, 1),
		At: created, By: f.owner,
	}
}

func TestCreateSourceAccessProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p, err := domain.CreateSourceAccessProfile(newProfile(c))
	c.Assert(err, qt.IsNil)
	r := p.Record()
	c.Assert(r.Host, qt.Equals, "work-laptop")
	c.Assert(r.Capabilities, qt.DeepEquals, []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilitySearch})
	c.Assert(p.Engine(), qt.Equals, domain.EngineAgentCLI)
	c.Assert(p.Organization(), qt.Equals, orgID(c, 1))
	c.Assert(p.Allows(domain.CapabilitySearch), qt.IsTrue)
	c.Assert(p.Allows(domain.CapabilityFullScan), qt.IsFalse)

	back, err := domain.RestoreSourceAccessProfile(r)
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record().Capabilities, qt.DeepEquals, r.Capabilities)
}

func TestCreateSourceAccessProfileRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*domain.NewSourceAccessProfile)
		field  string
		reason string
	}{
		{"no ID", func(in *domain.NewSourceAccessProfile) { in.ID = domain.SourceAccessProfileID{} }, "id", domain.ReasonRequired},
		{"unknown engine", func(in *domain.NewSourceAccessProfile) { in.Engine = "browser" }, "engine", domain.ReasonInvalidValue},
		{"blank host", func(in *domain.NewSourceAccessProfile) { in.Host = " " }, "host", domain.ReasonRequired},
		{"host too long", func(in *domain.NewSourceAccessProfile) {
			in.Host = strings.Repeat("h", domain.MaxHostLength+1)
		}, "host", domain.ReasonTooLong},
		{"no source identity", func(in *domain.NewSourceAccessProfile) { in.SourceIdentity = "" }, "source_identity", domain.ReasonRequired},
		{"no capability", func(in *domain.NewSourceAccessProfile) { in.Capabilities = nil }, "capabilities", domain.ReasonRequired},
		{"a write capability", func(in *domain.NewSourceAccessProfile) {
			in.Capabilities = []domain.AcquisitionCapability{"write"}
		}, "capabilities", domain.ReasonInvalidValue},
		{"a capability twice", func(in *domain.NewSourceAccessProfile) {
			in.Capabilities = []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilityDelta}
		}, "capabilities", domain.ReasonDuplicate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			in := newProfile(c)
			tc.change(&in)
			_, err := domain.CreateSourceAccessProfile(in)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue)
			c.Assert(fe.Field, qt.Equals, tc.field)
			c.Assert(fe.Reason, qt.Equals, tc.reason)
		})
	}
}

func TestRestoreSourceAccessProfileRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p, err := domain.CreateSourceAccessProfile(newProfile(c))
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		name   string
		change func(*domain.SourceAccessProfileRecord)
		want   string
	}{
		{"revision 0", func(r *domain.SourceAccessProfileRecord) { r.Revision = 0 }, `.*revision 0 is below 1`},
		{"no creator", func(r *domain.SourceAccessProfileRecord) { r.CreatedBy = domain.PrincipalID{} }, `.*acting principal is missing`},
		{"host with a tab", func(r *domain.SourceAccessProfileRecord) { r.Host = "work\tlaptop" }, `.*host contains a control character`},
		{"identity with a control character", func(r *domain.SourceAccessProfileRecord) {
			r.SourceIdentity = "dev\x1b"
		}, `.*source_identity contains a control character`},
		{"no capabilities", func(r *domain.SourceAccessProfileRecord) { r.Capabilities = nil }, `.*capabilities list is empty`},
		{"unknown engine", func(r *domain.SourceAccessProfileRecord) { r.Engine = "" }, `.*unknown acquisition engine ""`},
	} {
		c.Run(tc.name, func(c *qt.C) {
			r := p.Record()
			tc.change(&r)
			_, err := domain.RestoreSourceAccessProfile(r)
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.ErrorMatches, `restore source access profile `+r.ID.String()+`: `+tc.want)
		})
	}
}

func TestCreateSourceConnection(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	conn, err := domain.CreateSourceConnection(newConnection(c))
	c.Assert(err, qt.IsNil)
	r := conn.Record()
	c.Assert(r.Resources, qt.DeepEquals, []string{"acme/api", "acme/web"})
	c.Assert(conn.Selects("acme/api"), qt.IsTrue)
	c.Assert(conn.Selects("acme/infra"), qt.IsFalse)
	c.Assert(conn.Origin(), qt.Equals, domain.OrganizationOrigin(orgID(c, 1)))
	c.Assert(conn.AccessProfile(), qt.Equals, profileID(c, 1))
	c.Assert(conn.Account(), qt.Equals, "dev@acme.example")

	in := newConnection(c)
	in.Organization = domain.OrganizationID{}
	personal, err := domain.CreateSourceConnection(in)
	c.Assert(err, qt.IsNil)
	c.Assert(personal.Origin(), qt.Equals, domain.PersonalOrigin(), qt.Commentf("a personal source collects personal evidence"))

	back, err := domain.RestoreSourceConnection(r)
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record().Resources, qt.DeepEquals, r.Resources)
}

func TestCreateSourceConnectionRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*domain.NewSourceConnection)
		field  string
		reason string
	}{
		{"no provider", func(in *domain.NewSourceConnection) { in.Provider = "" }, "provider", domain.ReasonRequired},
		{"uppercase provider", func(in *domain.NewSourceConnection) { in.Provider = "GitHub" }, "provider", domain.ReasonInvalidText},
		{"provider with a hyphen", func(in *domain.NewSourceConnection) { in.Provider = "git-hub" }, "provider", domain.ReasonInvalidText},
		{"provider too long", func(in *domain.NewSourceConnection) {
			in.Provider = strings.Repeat("p", domain.MaxProviderLength+1)
		}, "provider", domain.ReasonTooLong},
		{"no account", func(in *domain.NewSourceConnection) { in.Account = " " }, "account", domain.ReasonRequired},
		{"no resource", func(in *domain.NewSourceConnection) { in.Resources = []string{} }, "resources", domain.ReasonRequired},
		{"a resource twice", func(in *domain.NewSourceConnection) {
			in.Resources = []string{"acme/web", "acme/web "}
		}, "resources", domain.ReasonDuplicate},
		{"too many resources", func(in *domain.NewSourceConnection) {
			in.Resources = make([]string, domain.MaxSelectedResources+1)
			for i := range in.Resources {
				in.Resources[i] = "repo-" + hex2(byte(i))
			}
		}, "resources", domain.ReasonTooLong},
		{"no access profile", func(in *domain.NewSourceConnection) {
			in.AccessProfile = domain.SourceAccessProfileID{}
		}, "access_profile_id", domain.ReasonRequired},
		{"no workspace", func(in *domain.NewSourceConnection) { in.WorkspaceID = domain.WorkspaceID{} }, "workspace_id", domain.ReasonRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			in := newConnection(c)
			tc.change(&in)
			_, err := domain.CreateSourceConnection(in)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue)
			c.Assert(fe.Field, qt.Equals, tc.field)
			c.Assert(fe.Reason, qt.Equals, tc.reason)
		})
	}
}

func TestRestoreSourceConnectionRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	conn, err := domain.CreateSourceConnection(newConnection(c))
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		name   string
		change func(*domain.SourceConnectionRecord)
		want   string
	}{
		{"revision 0", func(r *domain.SourceConnectionRecord) { r.Revision = 0 }, `.*revision 0 is below 1`},
		{"provider with a space", func(r *domain.SourceConnectionRecord) { r.Provider = "git hub" }, `.*provider may hold only .*`},
		{"account with a control character", func(r *domain.SourceConnectionRecord) {
			r.Account = "dev\x00"
		}, `.*account contains a control character`},
		{"no resources", func(r *domain.SourceConnectionRecord) { r.Resources = nil }, `.*resources list is empty`},
		{"no profile", func(r *domain.SourceConnectionRecord) {
			r.AccessProfile = domain.SourceAccessProfileID{}
		}, `.*access profile is missing`},
	} {
		c.Run(tc.name, func(c *qt.C) {
			r := conn.Record()
			tc.change(&r)
			_, err := domain.RestoreSourceConnection(r)
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.ErrorMatches, `restore source connection `+r.ID.String()+`: `+tc.want)
		})
	}
}

// TestOrganizationChannelEligible checks that an organization's channel
// receives only content wholly of that organization.
func TestOrganizationChannelEligible(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	acme, beta := domain.OrganizationOrigin(o.acme), domain.OrganizationOrigin(o.beta)
	for _, tc := range []struct {
		name string
		set  domain.OriginSet
		want bool
	}{
		{"Acme content", domain.NewOriginSet(acme), true},
		{"Acme content twice", domain.NewOriginSet(acme, acme), true},
		{"Beta content", domain.NewOriginSet(beta), false},
		{"Acme and Beta", domain.NewOriginSet(acme, beta), false},
		{"Acme and personal", domain.NewOriginSet(acme, domain.PersonalOrigin()), false},
		{"Acme and unknown", domain.NewOriginSet(acme, domain.UnknownOrigin()), false},
		{"personal", domain.NewOriginSet(domain.PersonalOrigin()), false},
		{"nothing", domain.NewOriginSet(), false},
	} {
		c.Check(tc.set.OrganizationChannelEligible(o.acme), qt.Equals, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(domain.NewOriginSet(acme).OrganizationChannelEligible(domain.OrganizationID{}), qt.IsFalse)
}
