package keyrouting_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// routingGen draws credentials, notes and requests over a small world, so
// that bindings match often enough to exercise grants.
type routingGen struct {
	w    world
	orgs []domain.OrganizationID
}

func (g routingGen) org(t *rapid.T, label string) domain.OrganizationID {
	return rapid.SampledFrom(g.orgs).Draw(t, label)
}

func (g routingGen) origin(t *rapid.T, label string) domain.Origin {
	switch rapid.IntRange(0, 2).Draw(t, label+" scope") {
	case 0:
		return domain.PersonalOrigin()
	case 1:
		return domain.OrganizationOrigin(g.org(t, label+" organization"))
	default:
		return domain.UnknownOrigin()
	}
}

func (g routingGen) note(t *rapid.T, label string) domain.NoteOrigins {
	effective := domain.OrganizationID{}
	if rapid.Bool().Draw(t, label+" has an organization") {
		effective = g.org(t, label+" effective")
	}
	n := rapid.IntRange(0, 3).Draw(t, label+" origins")
	origins := make([]domain.Origin, n)
	for i := range origins {
		origins[i] = g.origin(t, fmt.Sprintf("%s origin %d", label, i))
	}
	return domain.NoteOrigins{Effective: effective, Origins: domain.NewOriginSet(origins...)}
}

func (g routingGen) credential(t *rapid.T, n int) domain.CredentialEligibility {
	label := fmt.Sprintf("credential %d", n)
	id, err := domain.ParseCredentialID(fmt.Sprintf("0e000000-0000-4000-8000-%012x", n+1))
	if err != nil {
		t.Fatal(err)
	}
	in := domain.NewCredentialEligibility{
		ID: id, WorkspaceID: rapid.SampledFrom([]domain.WorkspaceID{g.w.ws, g.w.ws, g.w.otherWS}).Draw(t, label+" workspace"),
		Scope:     domain.CredentialGeneral,
		Principal: rapid.SampledFrom([]domain.PrincipalID{g.w.alice, g.w.alice, g.w.bob}).Draw(t, label+" principal"),
		Models:    nonEmptySubset(t, label+" models", []string{"m1", "m2"}),
		Endpoints: nonEmptySubset(t, label+" endpoints", []string{"e1", "e2"}),
		At:        created, By: g.w.alice,
	}
	if rapid.Bool().Draw(t, label+" is an organization's") {
		in.Scope, in.Organization = domain.CredentialOrganization, g.org(t, label+" organization")
	}
	c, err := domain.CreateCredentialEligibility(in)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func nonEmptySubset(t *rapid.T, label string, from []string) []string {
	var out []string
	for _, s := range from {
		if rapid.Bool().Draw(t, label+" "+s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		out = append(out, rapid.SampledFrom(from).Draw(t, label+" fallback"))
	}
	return out
}

// TestDecideProperties checks the router against oracles written apart
// from the domain, over random candidates and batches: every grant is
// bound to the request and allowed its model and endpoint; an
// organization grant only ever covers notes wholly of its organization;
// every general candidate within the binding is granted; every
// organization candidate within the binding whose organization holds the
// whole batch is granted; and each candidate is granted or refused once,
// in order.
func TestDecideProperties(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	g := routingGen{w: w, orgs: []domain.OrganizationID{w.acme, w.beta, w.corp}}

	rapid.Check(t, func(t *rapid.T) {
		candidates := make([]domain.CredentialEligibility, rapid.IntRange(0, 6).Draw(t, "candidates"))
		for i := range candidates {
			candidates[i] = g.credential(t, i)
		}
		notes := make([]domain.NoteOrigins, rapid.IntRange(1, 4).Draw(t, "notes"))
		for i := range notes {
			notes[i] = g.note(t, fmt.Sprintf("note %d", i))
		}
		req := keyrouting.Request{
			Workspace: w.ws, Principal: w.alice, Notes: notesOf(notes...),
			Model:    rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(t, "model"),
			Endpoint: rapid.SampledFrom([]string{"e1", "e2", "e3"}).Draw(t, "endpoint"),
		}
		d, err := keyrouting.Decide(candidates, req)
		if err != nil {
			t.Fatalf("a valid request is refused: %v", err)
		}
		order := checkGrants(t, d, req, candidates)
		if len(order)+len(d.Refusals()) != len(candidates) {
			t.Fatalf("%d grants and %d refusals for %d candidates", len(order), len(d.Refusals()), len(candidates))
		}
		checkCompleteness(t, candidates, req, order)
	})
}

// inBinding reports whether the candidate is bound to the request's
// workspace and principal and allows its model and endpoint.
func inBinding(cand domain.CredentialEligibility, req keyrouting.Request) bool {
	r := cand.Record()
	return r.WorkspaceID == req.Workspace && r.Principal == req.Principal &&
		slices.Contains(r.Models, req.Model) && slices.Contains(r.Endpoints, req.Endpoint)
}

// checkGrants checks each grant against the request, redeems it once with
// the request's notes, and returns the granted credentials in order.
func checkGrants(
	t *rapid.T, d keyrouting.Decision, req keyrouting.Request, candidates []domain.CredentialEligibility,
) []domain.CredentialID {
	grants := d.Grants()
	order := make([]domain.CredentialID, 0, len(grants))
	notes := originsOf(req.Notes)
	for i := range grants {
		redeemed, err := grants[i].Redeem(req.Notes)
		if err != nil {
			t.Fatalf("a grant does not serve the notes it was decided for: %v", err)
		}
		if _, err := grants[i].Redeem(req.Notes); !errors.Is(err, keyrouting.ErrGrantSpent) {
			t.Fatalf("a grant serves a second dispatch: %v", err)
		}
		k := slices.IndexFunc(candidates, func(cand domain.CredentialEligibility) bool { return cand.ID() == redeemed.ID() })
		if k < 0 {
			t.Fatalf("credential %v is granted but was no candidate", redeemed.ID())
		}
		if redeemed.Workspace() != req.Workspace || redeemed.Principal() != req.Principal ||
			redeemed.Model() != req.Model || redeemed.Endpoint() != req.Endpoint {
			t.Fatalf("credential %v is redeemed for another call: %+v", redeemed.ID(), redeemed)
		}
		cred := candidates[k]
		order = append(order, cred.ID())
		if !inBinding(cred, req) {
			t.Fatalf("credential %v is granted outside its binding, model or endpoint", cred.ID())
		}
		if cred.Scope() == domain.CredentialOrganization && !wholly(cred.Organization(), notes) {
			t.Fatalf("organization credential %v takes a note that is not wholly %v: %+v", cred.ID(), cred.Organization(), notes)
		}
	}
	return order
}

// checkCompleteness checks that exactly the candidates the oracle admits
// are granted, that a batch with a mixed note reaches no organization
// credential, and that grants keep candidate order.
func checkCompleteness(t *rapid.T, candidates []domain.CredentialEligibility, req keyrouting.Request, order []domain.CredentialID) {
	notes := originsOf(req.Notes)
	mixed := slices.ContainsFunc(notes, func(n domain.NoteOrigins) bool { return n.Origins.Mixed() })
	next := 0
	for i := range candidates {
		cand := candidates[i]
		want := inBinding(cand, req) && (cand.Scope() == domain.CredentialGeneral || wholly(cand.Organization(), notes))
		got := next < len(order) && order[next] == cand.ID()
		if got {
			next++
		}
		if got != want {
			t.Fatalf("credential %v (scope %s) granted %v in order, want %v", cand.ID(), cand.Scope(), got, want)
		}
		if got && mixed && cand.Scope() == domain.CredentialOrganization {
			t.Fatalf("a batch with a mixed note reaches organization credential %v", cand.ID())
		}
	}
}
