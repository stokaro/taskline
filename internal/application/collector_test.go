package application_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
)

// A job that acquisition routing refuses reads nothing: the collector
// asks for the profile first and never calls the adapter, and the
// position stays where it was.
func TestCollectorReadsNothingWithoutAGrant(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	k.put("a", "Task a", 1)
	// The profile may not use the capability the job asks for.
	k.access.Capability = domain.CapabilityConditionalRead
	got := k.scan(run{})
	c.Assert(got.err, qt.ErrorIs, keyrouting.ErrAcquisitionRefused)
	c.Assert(k.source.Requests(), qt.Equals, 0)
	c.Assert(k.position(), qt.Equals, contract.Progress{})
	c.Assert(e.store.snapshot().collection.evidence, qt.HasLen, 0)
}

// A granted engine and provider with no adapter in the build reads
// nothing either.
func TestCollectorWithoutAnAdapter(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	other := fake.New(fake.Config{Provider: "gitlab"})
	adapters, err := contract.NewRegistry(other)
	c.Assert(err, qt.IsNil)
	col, err := collector.New(collector.Config{
		Core: e.svc, Adapters: adapters, Owner: e.actor, Clock: fixedClock(minute(1)),
	})
	c.Assert(err, qt.IsNil)
	_, err = col.Scan(t.Context(), collector.Job{
		Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource, Capability: domain.CapabilityDelta,
	})
	c.Assert(err, qt.ErrorIs, collector.ErrNoAdapter)
	c.Assert(other.Requests(), qt.Equals, 0)
}

// A scan that uses up its page budget stays in flight, and the next run
// goes on from the stored position instead of beginning again: the pages
// read before are not read twice.
func TestCollectorLeavesAScanInFlight(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c", "d", "e"} {
		k.put(id, "Task "+id, i+1)
	}
	k.maxPages = 2
	first := k.ok(run{})
	c.Assert(first.inFlight, qt.IsTrue)
	c.Assert(first.pages, qt.HasLen, 2)
	held := k.position()
	c.Assert(held.Scanning, qt.IsTrue)

	k.maxPages = 0
	rest := k.ok(run{})
	c.Assert(rest.inFlight, qt.IsFalse)
	c.Assert(k.position().Scanning, qt.IsFalse)
	var ids []string
	for _, ch := range append(first.changes, rest.changes...) {
		c.Assert(ch.Change, qt.Equals, contract.ChangeNew)
		ids = append(ids, ch.ExternalID)
	}
	c.Assert(ids, qt.DeepEquals, []string{"a", "b", "c", "d", "e"})
	// The second run began at the position held, not a new window.
	c.Assert(rest.pages[0].Progress.Generation, qt.Equals, held.Generation)
}

// An expired cursor is counted and restarts the scan from its window.
func TestCollectorCountsExpiredCursors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i, id := range []string{"a", "b", "c"} {
		k.put(id, "Task "+id, i+1)
	}
	k.maxPages = 1
	k.ok(run{})
	k.source.ExpireCursors()
	k.maxPages = 0
	got := k.ok(run{})
	c.Assert(got.expirations, qt.Equals, 1)
	c.Assert(k.position().Expirations, qt.Equals, int64(1))
}

func TestNewCollectorRefusesAnIncompleteConfig(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	adapters, err := contract.NewRegistry(fake.New(fake.Config{Provider: "github"}))
	c.Assert(err, qt.IsNil)
	valid := collector.Config{Core: e.svc, Adapters: adapters, Owner: e.actor, Clock: fixedClock(minute(1))}
	_, err = collector.New(valid)
	c.Assert(err, qt.IsNil)
	for name, change := range map[string]func(*collector.Config){
		"no core":           func(cfg *collector.Config) { cfg.Core = nil },
		"no adapters":       func(cfg *collector.Config) { cfg.Adapters = nil },
		"no clock":          func(cfg *collector.Config) { cfg.Clock = nil },
		"no owner":          func(cfg *collector.Config) { cfg.Owner = application.Actor{} },
		"negative limit":    func(cfg *collector.Config) { cfg.PageLimit = -1 },
		"limit too large":   func(cfg *collector.Config) { cfg.PageLimit = contract.MaxPageItems + 1 },
		"negative max page": func(cfg *collector.Config) { cfg.MaxPages = -1 },
	} {
		cfg := valid
		change(&cfg)
		_, err = collector.New(cfg)
		c.Assert(err, qt.IsNotNil, qt.Commentf(name))
	}
}
