package collector

import (
	"context"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/domain"
)

type managedStore struct {
	contract.SecretStore
	reads   []string
	failure error
}

func (s *managedStore) Get(_ context.Context, ref string) ([]byte, error) {
	s.reads = append(s.reads, ref)
	return nil, s.failure
}

func TestManagedCollectionDoesNotBypassADamagedRegistration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id, err := domain.ParseSourceConnectionID("aaaaaaaa-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	const account = "TACME/UONE/acme"
	r := contract.Request{
		Source: contract.Source{Connection: id, Provider: "slack", Account: account, Resource: "CPLAN"},
		Access: contract.Access{Host: "local", Engine: domain.EngineMCP, Identity: account, Capability: domain.CapabilitySearch},
		Limit:  1, Until: time.Unix(100, 0).UTC(),
	}
	managed, err := contract.SecretRef(id, "mcp")
	c.Assert(err, qt.IsNil)
	pinned, err := contract.SecretRef(id, "profile")
	c.Assert(err, qt.IsNil)
	keys := &managedStore{failure: contract.ErrSecretUnavailable}
	adapter := ManagedExternal(keys, nil, mcpaccess.New(keys))
	_, err = adapter.Acquire(c.Context(), r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassNeedsUserAction)
	c.Assert(keys.reads, qt.DeepEquals, []string{managed})

	keys.reads, keys.failure = nil, contract.ErrSecretNotFound
	_, err = adapter.Acquire(c.Context(), r)
	c.Assert(err, qt.IsNotNil)
	c.Assert(keys.reads, qt.DeepEquals, []string{managed, pinned})
	a := &external{engine: domain.EngineMCP}
	_, err = a.collected(r, nil, mcpaccess.ErrUnavailable)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassUnavailable)
	data := []byte(`{"version":1,"account":"TACME/UONE/acme","resource":"CPLAN","truncated":false,"items":[]}`)
	page, err := a.collected(r, data, nil)
	c.Assert(err, qt.IsNil)
	c.Assert(page.Truncated, qt.IsFalse)
	r.Source.Resource = "COTHER"
	_, err = a.collected(r, data, nil)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
}

// An exact-limit request is allowed to reach the pinned profile. Loading
// that profile can fail without implying invalid credentials or cancellation.
func TestPinnedCollectionLimitsBeforeReadingTheProfile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	id, err := domain.ParseSourceConnectionID("aaaaaaaa-0000-4000-8000-000000000002")
	c.Assert(err, qt.IsNil)
	const account = "TACME/UONE/acme"
	keys := &managedStore{failure: contract.ErrSecretUnavailable}
	adapter := External(keys, domain.EngineMCP, nil)
	r := contract.Request{
		Source: contract.Source{Connection: id, Provider: "slack", Account: account, Resource: "CPLAN"},
		Access: contract.Access{Host: "local", Engine: domain.EngineMCP, Identity: account, Capability: domain.CapabilitySearch},
		Limit:  adapter.Manifest().MaxPage + 1, Until: time.Unix(1796116000, 0).UTC(),
	}
	_, err = adapter.Acquire(c.Context(), r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	c.Assert(keys.reads, qt.HasLen, 0)
	r.Limit--
	_, err = adapter.Acquire(c.Context(), r)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassUnavailable)
	pinned, err := contract.SecretRef(id, "profile")
	c.Assert(err, qt.IsNil)
	c.Assert(keys.reads, qt.DeepEquals, []string{pinned})
	keys.failure = context.Canceled
	_, err = adapter.Acquire(c.Context(), r)
	c.Assert(err, qt.ErrorIs, context.Canceled)

	// A full result has no proof of completeness, even if the server
	// claims the page was not truncated. One spare slot changes that.
	data := []byte(`{"version":1,"account":"TACME/UONE/acme","resource":"CPLAN","truncated":false,"items":[
		{"id":"CPLAN:1796115900.000000","revision":"r1","url":"https://acme.slack.com/archives/CPLAN/p1796115900000000",
		"title":"Review","updated_at":"2026-12-01T09:05:00Z"}]}`)
	a := &external{engine: domain.EngineMCP}
	for _, limit := range []int{1, 2} {
		r.Limit = limit
		page, readErr := a.collected(r, data, nil)
		c.Assert(readErr, qt.IsNil)
		c.Assert(page.Items, qt.HasLen, 1)
		c.Assert(page.Items[0].ExternalID, qt.Equals, "CPLAN:1796115900.000000")
		c.Assert(page.Truncated, qt.Equals, limit == 1)
	}
}
