// Package faketest makes the in-memory source of internal/connectors/fake
// a fixture of the connector contract suite
// (internal/connectors/contract/contracttest), for the tests of the fake
// itself and of everything that collects through it. Only tests import
// it, which keeps the testing packages out of the fake that a core links.
package faketest

import (
	"testing"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/contract/contracttest"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

// The source every fixture reads.
const (
	// Account is the provider account of the fixture's source.
	Account = "ada@example.org"
	// Resource is the resource the scenarios read.
	Resource = "inbox"
	// ConnectionID is the source connection of the fixture's source.
	ConnectionID = "5c000000-0000-4000-8000-000000000001"
	// ProfileID is the access profile the fixture reads through.
	ProfileID = "5a000000-0000-4000-8000-000000000001"
)

// Fixture is a [fake.Source] as a fixture of the contract suite.
type Fixture struct {
	// Fake is the source behind the fixture.
	Fake *fake.Source
	src  contract.Source
}

// New returns a fixture over an empty source with the config.
func New(tb testing.TB, cfg fake.Config) *Fixture {
	tb.Helper()
	conn, err := domain.ParseSourceConnectionID(ConnectionID)
	if err != nil {
		tb.Fatal(err)
	}
	s := fake.New(cfg)
	return &Fixture{
		Fake: s,
		src:  contract.Source{Connection: conn, Provider: s.Manifest().Providers[0], Account: Account, Resource: Resource},
	}
}

// Adapter returns the source, which is its own adapter.
func (f *Fixture) Adapter() contract.Adapter { return f.Fake }

// Source names the fixture's resource.
func (f *Fixture) Source() contract.Source { return f.src }

// Access returns a profile with the first capability of the source's
// manifest.
func (f *Fixture) Access() contract.Access {
	m := f.Fake.Manifest()
	profile, err := domain.ParseSourceAccessProfileID(ProfileID)
	if err != nil {
		// The constant is a valid ID.
		return contract.Access{}
	}
	return contract.Access{
		Profile: profile, Engine: m.Engine, Host: "localhost", Identity: Account, Capability: m.Capabilities[0],
	}
}

// Put creates or edits the object. The key is its external ID.
func (f *Fixture) Put(tb testing.TB, o contracttest.Object) string {
	tb.Helper()
	f.Fake.Put(Account, Resource, fake.Object{ID: o.Key, Title: o.Title, Body: o.Body, At: o.At})
	return o.Key
}

// Delete removes the object.
func (f *Fixture) Delete(tb testing.TB, key string, at time.Time) {
	tb.Helper()
	f.Fake.Delete(Account, Resource, key, at)
}

// Arm makes the source fail the given way.
func (f *Fixture) Arm(tb testing.TB, fault contracttest.Fault) {
	tb.Helper()
	switch fault {
	case contracttest.FaultRevokedToken:
		f.Fake.Fail(fake.RevokedToken)
	case contracttest.FaultRevokedAccess:
		f.Fake.Deny(Account, Resource)
	case contracttest.FaultRateLimit:
		f.Fake.Fail(fake.RateLimit)
	case contracttest.FaultPageFailure:
		f.Fake.Fail(fake.PageFailure)
	case contracttest.FaultExpiredCursor:
		f.Fake.ExpireCursors()
	default:
		tb.Fatalf("the fake has no fault %q", fault)
	}
}

// Disarm ends a lasting fault.
func (f *Fixture) Disarm(tb testing.TB, fault contracttest.Fault) {
	tb.Helper()
	switch fault {
	case contracttest.FaultRevokedToken:
		f.Fake.Clear(fake.RevokedToken)
	case contracttest.FaultRevokedAccess:
		f.Fake.Allow(Account, Resource)
	case contracttest.FaultRateLimit, contracttest.FaultPageFailure, contracttest.FaultExpiredCursor:
		// These hit once and need no disarming.
	default:
		tb.Fatalf("the fake has no fault %q", fault)
	}
}

// Writes counts the requests that changed the source.
func (f *Fixture) Writes() int { return f.Fake.Writes() }
