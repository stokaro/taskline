package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func credentialID(c *qt.C, n byte) domain.CredentialID {
	c.Helper()
	id, err := domain.ParseCredentialID("0e000000-0000-4000-8000-0000000000" + hex2(n))
	c.Assert(err, qt.IsNil)
	return id
}

// newCredential is a valid input for an organization credential of Acme.
func newCredential(c *qt.C) domain.NewCredentialEligibility {
	c.Helper()
	f := fixed(c)
	return domain.NewCredentialEligibility{
		ID: credentialID(c, 1), WorkspaceID: f.workspace, Scope: domain.CredentialOrganization, Organization: orgID(c, 1),
		Principal: f.owner, Models: []string{" model-b ", "model-a"}, Endpoints: []string{"https://api.example.test/v1"},
		At: created, By: f.owner,
	}
}

func TestCreateCredentialEligibility(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	e, err := domain.CreateCredentialEligibility(newCredential(c))
	c.Assert(err, qt.IsNil)
	r := e.Record()
	c.Assert(r.Revision, qt.Equals, domain.Revision(1))
	c.Assert(r.Models, qt.DeepEquals, []string{"model-a", "model-b"}, qt.Commentf("trimmed and sorted"))
	c.Assert(e.Scope(), qt.Equals, domain.CredentialOrganization)
	c.Assert(e.Organization(), qt.Equals, orgID(c, 1))
	c.Assert(e.AllowsModel("model-b"), qt.IsTrue)
	c.Assert(e.AllowsModel(" model-b "), qt.IsFalse, qt.Commentf("a request names the model exactly"))
	c.Assert(e.AllowsEndpoint("https://api.example.test/v1"), qt.IsTrue)
	c.Assert(e.AllowsEndpoint("https://api.example.test/v2"), qt.IsFalse)

	r.Models[0] = "changed"
	c.Assert(e.AllowsModel("model-a"), qt.IsTrue, qt.Commentf("Record returns a copy"))

	in := newCredential(c)
	in.Scope, in.Organization = domain.CredentialGeneral, domain.OrganizationID{}
	g, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	c.Assert(g.Scope(), qt.Equals, domain.CredentialGeneral)
}

func TestCreateCredentialEligibilityRefuses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*domain.NewCredentialEligibility)
		field  string
		reason string
	}{
		{"no ID", func(in *domain.NewCredentialEligibility) { in.ID = domain.CredentialID{} }, "id", domain.ReasonRequired},
		{"unknown scope", func(in *domain.NewCredentialEligibility) { in.Scope = "team" }, "scope", domain.ReasonInvalidValue},
		{"organization scope without an organization", func(in *domain.NewCredentialEligibility) {
			in.Organization = domain.OrganizationID{}
		}, "organization_id", domain.ReasonInvalidValue},
		{"general scope with an organization", func(in *domain.NewCredentialEligibility) {
			in.Scope = domain.CredentialGeneral
		}, "organization_id", domain.ReasonInvalidValue},
		{"no execution principal", func(in *domain.NewCredentialEligibility) {
			in.Principal = domain.PrincipalID{}
		}, "principal_id", domain.ReasonRequired},
		{"no model", func(in *domain.NewCredentialEligibility) { in.Models = nil }, "models", domain.ReasonRequired},
		{"a blank model", func(in *domain.NewCredentialEligibility) { in.Models = []string{"  "} }, "models", domain.ReasonRequired},
		{"a model twice", func(in *domain.NewCredentialEligibility) {
			in.Models = []string{"model-a", " model-a"}
		}, "models", domain.ReasonDuplicate},
		{"a model too long", func(in *domain.NewCredentialEligibility) {
			in.Models = []string{strings.Repeat("m", domain.MaxModelLength+1)}
		}, "models", domain.ReasonTooLong},
		{"too many models", func(in *domain.NewCredentialEligibility) {
			in.Models = make([]string, domain.MaxCredentialModels+1)
			for i := range in.Models {
				in.Models[i] = "model-" + hex2(byte(i))
			}
		}, "models", domain.ReasonTooLong},
		{"no endpoint", func(in *domain.NewCredentialEligibility) { in.Endpoints = nil }, "endpoints", domain.ReasonRequired},
		{"an endpoint with a control character", func(in *domain.NewCredentialEligibility) {
			in.Endpoints = []string{"https://api.example.test/\x00"}
		}, "endpoints", domain.ReasonInvalidText},
		{"no actor", func(in *domain.NewCredentialEligibility) { in.By = domain.PrincipalID{} }, "actor", domain.ReasonRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			in := newCredential(c)
			tc.change(&in)
			_, err := domain.CreateCredentialEligibility(in)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue)
			c.Assert(fe.Field, qt.Equals, tc.field)
			c.Assert(fe.Reason, qt.Equals, tc.reason)
		})
	}
}

func TestRestoreCredentialEligibility(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e, err := domain.CreateCredentialEligibility(newCredential(c))
	c.Assert(err, qt.IsNil)

	r := e.Record()
	r.Models = []string{"model-b", "model-a"}
	back, err := domain.RestoreCredentialEligibility(r)
	c.Assert(err, qt.IsNil)
	c.Assert(back.Record().Models, qt.DeepEquals, []string{"model-a", "model-b"}, qt.Commentf("stored lists come back sorted"))

	for _, tc := range []struct {
		name   string
		change func(*domain.CredentialEligibilityRecord)
		want   string
	}{
		{"revision 0", func(r *domain.CredentialEligibilityRecord) { r.Revision = 0 }, `.*revision 0 is below 1`},
		{"no scope", func(r *domain.CredentialEligibilityRecord) { r.Scope = "" }, `.*unknown credential scope ""`},
		{"a general key with an organization", func(r *domain.CredentialEligibilityRecord) {
			r.Scope = domain.CredentialGeneral
		}, `.*credential scope general does not go with the organization .*`},
		{"no principal", func(r *domain.CredentialEligibilityRecord) { r.Principal = domain.PrincipalID{} }, `.*execution principal is missing`},
		{"no endpoints", func(r *domain.CredentialEligibilityRecord) { r.Endpoints = nil }, `.*endpoints list is empty`},
		{"a model twice", func(r *domain.CredentialEligibilityRecord) {
			r.Models = []string{"model-a", "model-a"}
		}, `.*models list has "model-a" twice`},
		{"a stored model with a control character", func(r *domain.CredentialEligibilityRecord) {
			r.Models = []string{"model\x7f"}
		}, `.*the models contains a control character`},
	} {
		c.Run(tc.name, func(c *qt.C) {
			r := e.Record()
			tc.change(&r)
			_, err := domain.RestoreCredentialEligibility(r)
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.ErrorMatches, `restore credential eligibility `+r.ID.String()+`: `+tc.want)
		})
	}
}

// TestCredentialAdmitsNotesByScope checks the routing table of
// docs/ai-and-flows.md §2 on single notes: a general key admits every
// note, an organization key only a note wholly its own.
func TestCredentialAdmitsNotesByScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	o := threeOrgs(c)
	in := newCredential(c)
	acmeKey, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	in.ID, in.Scope, in.Organization = credentialID(c, 2), domain.CredentialGeneral, domain.OrganizationID{}
	generalKey, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)

	notes := []struct {
		name string
		note domain.NoteOrigins
		acme bool
	}{
		{"typed note of Acme", typedNote(o.acme), true},
		{"capture from Acme", capturedNote(o.acme, domain.OrganizationOrigin(o.acme)), true},
		{"personal note", typedNote(domain.OrganizationID{}), false},
		{"note of Beta", typedNote(o.beta), false},
		{"Acme note with Beta evidence", typedNote(o.acme, domain.OrganizationOrigin(o.beta)), false},
		{"Acme note with personal evidence", typedNote(o.acme, domain.PersonalOrigin()), false},
		{"Acme note with unknown evidence", typedNote(o.acme, domain.UnknownOrigin()), false},
		{"capture from Acme moved to Inbox", capturedNote(domain.OrganizationID{}, domain.OrganizationOrigin(o.acme)), false},
		{"capture from Acme assigned to Beta", capturedNote(o.beta, domain.OrganizationOrigin(o.acme)), false},
		{"note with no content", domain.NoteOrigins{Effective: o.acme}, false},
	}
	for _, n := range notes {
		c.Check(acmeKey.Admits(n.note), qt.Equals, n.acme, qt.Commentf("Acme key, %s", n.name))
		c.Check(generalKey.Admits(n.note), qt.IsTrue, qt.Commentf("general key, %s", n.name))
		c.Check(domain.CredentialEligibility{}.Admits(n.note), qt.IsFalse, qt.Commentf("zero credential, %s", n.name))
	}
	c.Assert(slices.Equal(domain.CredentialScopes(), []domain.CredentialScope{"general", "organization"}), qt.IsTrue)
}
