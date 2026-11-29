package keyrouting_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

var created = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// world is the fixed identities the tests route among.
type world struct {
	ws, otherWS      domain.WorkspaceID
	alice, bob       domain.PrincipalID
	acme, beta, corp domain.OrganizationID
}

func parse[T any](c *qt.C, read func(string) (T, error), s string) T {
	c.Helper()
	v, err := read(s)
	c.Assert(err, qt.IsNil)
	return v
}

func newWorld(c *qt.C) world {
	c.Helper()
	return world{
		ws:      parse(c, domain.ParseWorkspaceID, "1a000000-0000-4000-8000-000000000001"),
		otherWS: parse(c, domain.ParseWorkspaceID, "1a000000-0000-4000-8000-000000000002"),
		alice:   parse(c, domain.ParsePrincipalID, "2b000000-0000-4000-8000-000000000001"),
		bob:     parse(c, domain.ParsePrincipalID, "2b000000-0000-4000-8000-000000000002"),
		acme:    parse(c, domain.ParseOrganizationID, "0a000000-0000-4000-8000-000000000001"),
		beta:    parse(c, domain.ParseOrganizationID, "0a000000-0000-4000-8000-000000000002"),
		corp:    parse(c, domain.ParseOrganizationID, "0a000000-0000-4000-8000-000000000003"),
	}
}

func credentialID(c *qt.C, n int) domain.CredentialID {
	c.Helper()
	return parse(c, domain.ParseCredentialID, fmt.Sprintf("0e000000-0000-4000-8000-%012x", n))
}

// key is a credential of the organization, or a general one for the zero
// organization, bound to alice in the world's workspace and allowed model
// m and endpoint e.
func (w world) key(c *qt.C, n int, org domain.OrganizationID) domain.CredentialEligibility {
	c.Helper()
	in := domain.NewCredentialEligibility{
		ID: credentialID(c, n), WorkspaceID: w.ws, Scope: domain.CredentialGeneral, Principal: w.alice,
		Models: []string{"m"}, Endpoints: []string{"e"}, At: created, By: w.alice,
	}
	if !org.IsZero() {
		in.Scope, in.Organization = domain.CredentialOrganization, org
	}
	k, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	return k
}

func (w world) request(notes ...domain.NoteOrigins) keyrouting.Request {
	return keyrouting.Request{Workspace: w.ws, Principal: w.alice, Model: "m", Endpoint: "e", Notes: notes}
}

// typed is a note whose content its author typed, with the evidence
// given; captured is one whose content all came from the evidence.
func typed(effective domain.OrganizationID, evidence ...domain.Origin) domain.NoteOrigins {
	return domain.TaskOrigins(effective, domain.TaskContent{Typed: true, Evidence: evidence})
}

func captured(effective domain.OrganizationID, evidence ...domain.Origin) domain.NoteOrigins {
	return domain.TaskOrigins(effective, domain.TaskContent{Evidence: evidence})
}

func granted(c *qt.C, d keyrouting.Decision) []domain.CredentialID {
	c.Helper()
	var out []domain.CredentialID
	grants := d.Grants()
	for i := range grants {
		cred, err := grants[i].Credential()
		c.Assert(err, qt.IsNil)
		out = append(out, cred.ID())
	}
	return out
}

// assertGranted checks the credentials granted, in order. The IDs have
// unexported fields, so they are compared by slices.Equal.
func assertGranted(c *qt.C, d keyrouting.Decision, want []domain.CredentialID, comment ...qt.Comment) {
	c.Helper()
	got := granted(c, d)
	args := []any{qt.Commentf("granted %v, want %v", got, want)}
	for _, cm := range comment {
		args = append(args, cm)
	}
	c.Assert(slices.Equal(got, want), qt.IsTrue, args...)
}

// TestRoutingMatrix checks the table of docs/ai-and-flows.md §2 and the
// cases of docs/data-model.md §8: general keys take every note, an
// organization key only notes wholly of its organization.
func TestRoutingMatrix(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	acmeKey, betaKey, generalKey := w.key(c, 1, w.acme), w.key(c, 2, w.beta), w.key(c, 3, domain.OrganizationID{})
	candidates := []domain.CredentialEligibility{acmeKey, betaKey, generalKey}
	none := domain.OrganizationID{}
	acme, beta := domain.OrganizationOrigin(w.acme), domain.OrganizationOrigin(w.beta)

	tests := []struct {
		name  string
		notes []domain.NoteOrigins
		want  []domain.CredentialID
	}{
		{"Acme only", []domain.NoteOrigins{typed(w.acme)}, []domain.CredentialID{acmeKey.ID(), generalKey.ID()}},
		{"Beta only", []domain.NoteOrigins{typed(w.beta)}, []domain.CredentialID{betaKey.ID(), generalKey.ID()}},
		{"Acme capture", []domain.NoteOrigins{captured(w.acme, acme)}, []domain.CredentialID{acmeKey.ID(), generalKey.ID()}},
		{"personal", []domain.NoteOrigins{typed(none)}, []domain.CredentialID{generalKey.ID()}},
		{"personal capture", []domain.NoteOrigins{captured(none, domain.PersonalOrigin())}, []domain.CredentialID{generalKey.ID()}},
		{"Acme note with Beta evidence", []domain.NoteOrigins{typed(w.acme, beta)}, []domain.CredentialID{generalKey.ID()}},
		{
			"Acme note with personal evidence",
			[]domain.NoteOrigins{typed(w.acme, domain.PersonalOrigin())},
			[]domain.CredentialID{generalKey.ID()},
		},
		{
			"unknown origin",
			[]domain.NoteOrigins{domain.TaskOrigins(w.acme, domain.TaskContent{Typed: true, Unknown: true})},
			[]domain.CredentialID{generalKey.ID()},
		},
		{"Acme capture moved to Inbox", []domain.NoteOrigins{captured(none, acme)}, []domain.CredentialID{generalKey.ID()}},
		{"Acme capture assigned to Beta", []domain.NoteOrigins{captured(w.beta, acme)}, []domain.CredentialID{generalKey.ID()}},
		{
			"batch of two Acme notes",
			[]domain.NoteOrigins{typed(w.acme), captured(w.acme, acme)},
			[]domain.CredentialID{acmeKey.ID(), generalKey.ID()},
		},
		{"batch of Acme and Beta notes", []domain.NoteOrigins{typed(w.acme), typed(w.beta)}, []domain.CredentialID{generalKey.ID()}},
		{"batch of Acme and personal notes", []domain.NoteOrigins{typed(w.acme), typed(none)}, []domain.CredentialID{generalKey.ID()}},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			d, err := keyrouting.Decide(candidates, w.request(tc.notes...))
			c.Assert(err, qt.IsNil)
			assertGranted(c, d, tc.want)
			c.Assert(len(d.Grants())+len(d.Refusals()), qt.Equals, len(candidates))
			for _, r := range d.Refusals() {
				c.Check(r.Reason, qt.Equals, keyrouting.KeyScope)
			}
		})
	}
}

func TestDecideRefusesCandidatesOutsideTheBinding(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	note := typed(w.acme)

	in := domain.NewCredentialEligibility{
		ID: credentialID(c, 1), WorkspaceID: w.otherWS, Scope: domain.CredentialGeneral, Principal: w.alice,
		Models: []string{"m"}, Endpoints: []string{"e"}, At: created, By: w.alice,
	}
	otherWS, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	in.ID, in.WorkspaceID, in.Principal = credentialID(c, 2), w.ws, w.bob
	bobs, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	in.ID, in.Principal, in.Models = credentialID(c, 3), w.alice, []string{"other-model"}
	wrongModel, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)
	in.ID, in.Models, in.Endpoints = credentialID(c, 4), []string{"m"}, []string{"other-endpoint"}
	wrongEndpoint, err := domain.CreateCredentialEligibility(in)
	c.Assert(err, qt.IsNil)

	d, err := keyrouting.Decide([]domain.CredentialEligibility{
		otherWS, bobs, wrongModel, wrongEndpoint, {}, w.key(c, 5, w.acme),
	}, w.request(note))
	c.Assert(err, qt.IsNil)
	c.Assert(granted(c, d), qt.HasLen, 1)
	reasons := make([]keyrouting.KeyReason, 0, len(d.Refusals()))
	for _, r := range d.Refusals() {
		reasons = append(reasons, r.Reason)
	}
	c.Assert(reasons, qt.DeepEquals, []keyrouting.KeyReason{
		keyrouting.KeyWorkspace, keyrouting.KeyPrincipal, keyrouting.KeyModel, keyrouting.KeyEndpoint, keyrouting.KeyInvalid,
	})
}

func TestDecideRefusesAnInvalidRequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	candidates := []domain.CredentialEligibility{w.key(c, 1, w.acme)}
	for _, tc := range []struct {
		name   string
		change func(*keyrouting.Request)
		field  string
	}{
		{"no note", func(r *keyrouting.Request) { r.Notes = nil }, "notes"},
		{"no workspace", func(r *keyrouting.Request) { r.Workspace = domain.WorkspaceID{} }, "workspace_id"},
		{"no principal", func(r *keyrouting.Request) { r.Principal = domain.PrincipalID{} }, "principal_id"},
		{"no model", func(r *keyrouting.Request) { r.Model = "" }, "model"},
		{"no endpoint", func(r *keyrouting.Request) { r.Endpoint = "" }, "endpoint"},
	} {
		c.Run(tc.name, func(c *qt.C) {
			req := w.request(typed(w.acme))
			tc.change(&req)
			d, err := keyrouting.Decide(candidates, req)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue)
			c.Assert(fe.Field, qt.Equals, tc.field)
			c.Assert(d.Grants(), qt.HasLen, 0)
		})
	}
}

func TestZeroGrantGrantsNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var g keyrouting.Grant
	c.Assert(g.IsZero(), qt.IsTrue)
	_, err := g.Credential()
	c.Assert(err, qt.ErrorIs, keyrouting.ErrNoGrant)
}

// call is one call a fake inference adapter received.
type call struct {
	credential domain.CredentialEligibility
	notes      []domain.NoteOrigins
}

// fakeAdapter is an inference adapter: it takes only a grant, as every
// adapter must, and records each call.
type fakeAdapter struct{ calls []call }

func (a *fakeAdapter) Complete(g keyrouting.Grant, notes []domain.NoteOrigins) error {
	cred, err := g.Credential()
	if err != nil {
		return err
	}
	a.calls = append(a.calls, call{credential: cred, notes: notes})
	return nil
}

// wholly reports whether every note is wholly the organization's, as an
// oracle written apart from the domain: the note's effective organization
// is it, and it has content and each origin of that content is it.
func wholly(org domain.OrganizationID, notes []domain.NoteOrigins) bool {
	for _, n := range notes {
		origins := n.Origins.Origins()
		if n.Effective != org || len(origins) == 0 {
			return false
		}
		for _, o := range origins {
			if o.Scope != domain.OriginOrganization || o.Organization != org {
				return false
			}
		}
	}
	return true
}

// TestMixedBatchMakesNoForbiddenOrganizationKeyCall dispatches a batch of
// mixed origins the way a pool with failover would, calling every granted
// key: as one batch, as each note alone, and as each pair. Calls with an
// organization key that carried a note not wholly of its organization
// must be exactly zero, while Acme's own notes still reach Acme's key.
func TestMixedBatchMakesNoForbiddenOrganizationKeyCall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	none := domain.OrganizationID{}
	acme, beta := domain.OrganizationOrigin(w.acme), domain.OrganizationOrigin(w.beta)
	candidates := []domain.CredentialEligibility{
		w.key(c, 1, w.acme), w.key(c, 2, w.beta), w.key(c, 3, w.corp), w.key(c, 4, none), w.key(c, 5, none),
	}
	batch := []domain.NoteOrigins{
		typed(w.acme), captured(w.acme, acme), typed(w.beta), typed(none), captured(none, domain.PersonalOrigin()),
		typed(w.acme, beta), captured(w.beta, acme), captured(none, acme),
		domain.TaskOrigins(w.corp, domain.TaskContent{Typed: true, Unknown: true}), typed(w.corp, acme, beta),
	}
	var requests [][]domain.NoteOrigins
	requests = append(requests, batch)
	for i := range batch {
		requests = append(requests, batch[i:i+1])
		for j := i + 1; j < len(batch); j++ {
			requests = append(requests, []domain.NoteOrigins{batch[i], batch[j]})
		}
	}

	adapter := &fakeAdapter{}
	for _, notes := range requests {
		d, err := keyrouting.Decide(candidates, w.request(notes...))
		c.Assert(err, qt.IsNil)
		for _, g := range d.Grants() {
			c.Assert(adapter.Complete(g, notes), qt.IsNil)
		}
	}
	c.Assert(adapter.Complete(keyrouting.Grant{}, batch), qt.ErrorIs, keyrouting.ErrNoGrant)

	forbidden, organizationCalls, wholeBatch := 0, 0, 0
	for _, call := range adapter.calls {
		if len(call.notes) == len(batch) && call.credential.Scope() != domain.CredentialGeneral {
			wholeBatch++
		}
		if call.credential.Scope() == domain.CredentialGeneral {
			continue
		}
		organizationCalls++
		if !wholly(call.credential.Organization(), call.notes) {
			forbidden++
		}
	}
	c.Assert(forbidden, qt.Equals, 0)
	c.Assert(wholeBatch, qt.Equals, 0, qt.Commentf("the mixed batch goes to general keys only"))
	// Acme's typed note, Acme's capture and the pair of them reach Acme's
	// key, and Beta's typed note reaches Beta's.
	c.Assert(organizationCalls, qt.Equals, 4)
}

// credentialReader is a store whose credentials change between reads.
type credentialReader struct {
	creds []domain.CredentialEligibility
	err   error
	reads int
}

func (r *credentialReader) CredentialEligibilities(_ context.Context, ws domain.WorkspaceID) ([]domain.CredentialEligibility, error) {
	r.reads++
	var out []domain.CredentialEligibility
	for i := range r.creds {
		if r.creds[i].WorkspaceID() == ws {
			out = append(out, r.creds[i])
		}
	}
	return out, r.err
}

// TestRouteReadsCredentialsAtEveryCall checks that no decision is cached:
// a key removed, or a note recategorized, between two calls routes the
// second call as things are then.
func TestRouteReadsCredentialsAtEveryCall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	acmeKey, generalKey := w.key(c, 1, w.acme), w.key(c, 2, domain.OrganizationID{})
	store := &credentialReader{creds: []domain.CredentialEligibility{acmeKey, generalKey}}
	note := typed(w.acme)

	d, err := keyrouting.Route(t.Context(), store, w.request(note))
	c.Assert(err, qt.IsNil)
	assertGranted(c, d, []domain.CredentialID{acmeKey.ID(), generalKey.ID()})

	store.creds = []domain.CredentialEligibility{generalKey}
	d, err = keyrouting.Route(t.Context(), store, w.request(note))
	c.Assert(err, qt.IsNil)
	assertGranted(c, d, []domain.CredentialID{generalKey.ID()}, qt.Commentf("the removed key is gone at once"))

	store.creds = []domain.CredentialEligibility{acmeKey, generalKey}
	d, err = keyrouting.Route(t.Context(), store, w.request(typed(w.beta)))
	c.Assert(err, qt.IsNil)
	assertGranted(c, d, []domain.CredentialID{generalKey.ID()},
		qt.Commentf("a note assigned to Beta loses Acme's key at the next call"))
	c.Assert(store.reads, qt.Equals, 3)

	store.err = errors.New("disk on fire")
	_, err = keyrouting.Route(t.Context(), store, w.request(note))
	c.Assert(err, qt.ErrorMatches, `read the credentials of workspace .*: disk on fire`)

	reads := store.reads
	_, err = keyrouting.Route(t.Context(), store, w.request())
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(store.reads, qt.Equals, reads, qt.Commentf("an invalid request reads nothing"))
}

func TestGrantCarriesTheRequest(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	d, err := keyrouting.Decide([]domain.CredentialEligibility{w.key(c, 1, domain.OrganizationID{})}, w.request(typed(w.acme)))
	c.Assert(err, qt.IsNil)
	g := d.Grants()[0]
	c.Assert(g.IsZero(), qt.IsFalse)
	c.Assert(g.Workspace(), qt.Equals, w.ws)
	c.Assert(g.Principal(), qt.Equals, w.alice)
	c.Assert(g.Model(), qt.Equals, "m")
	c.Assert(g.Endpoint(), qt.Equals, "e")
}
