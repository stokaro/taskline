// Package contracttest is the contract test suite of source adapters
// (docs/quality-and-testing.md §8.1). An adapter's tests hand [Run] a
// fixture server, and the suite scripts that server through every
// scenario a connector must survive: initial import, pagination, an
// incremental cursor, a duplicated event, a reordered event, an edited
// source, a source deletion, a revoked ACL, a revoked token, a partial
// page failure, a rate limit, a cursor expiry and a full
// resynchronization, and with them a restart in the middle of a scan and
// content that tries to give orders.
//
// The suite reads the adapter the way the collector does. It uses the
// contract's own rules for checking a page ([contract.Check]),
// deduplicating ([contract.Apply]) and checkpointing
// ([contract.Progress]), and keeps what it collected in memory, so an
// adapter that passes here meets the same rules in the collector. It
// needs no network and no clock: the fixture's objects carry the source
// times the suite gives them, and every scan is told the time it runs at.
package contracttest

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
)

// Fixture is the fixture server of the adapter under test: a source the
// suite can fill, change and break. A real adapter's fixture is a local
// server that speaks the provider's protocol; the fixture of
// internal/connectors/fake is the in-memory source itself.
type Fixture interface {
	// Adapter returns the adapter under test, connected to the fixture.
	Adapter() contract.Adapter
	// Source names the resource the scenarios read, and Access the
	// profile they read it through, with a capability of the adapter's
	// manifest.
	Source() contract.Source
	Access() contract.Access
	// Put creates the object the key names at the source, or replaces
	// its state, with the object's time as the source's update time. It
	// returns the external ID the adapter reports the object under,
	// which is the same for every state of the object.
	Put(tb testing.TB, o Object) string
	// Delete removes the object the key names from the source at the
	// given source time.
	Delete(tb testing.TB, key string, at time.Time)
	// Arm makes the source fail the given way. [FaultRevokedToken] and
	// [FaultRevokedAccess] last until Disarm; [FaultRateLimit] and
	// [FaultPageFailure] hit the next request only; [FaultExpiredCursor]
	// makes the source refuse every cursor issued before the call.
	Arm(tb testing.TB, f Fault)
	// Disarm ends a lasting fault.
	Disarm(tb testing.TB, f Fault)
	// Writes counts the requests the fixture received that would change
	// the source: a write, a change of read state, a subscription. An
	// adapter only reads, so every scenario ends with none.
	Writes() int
}

// Object is one state of an object the suite puts into a fixture.
type Object struct {
	// Key names the object within the scenario. The fixture maps it to
	// the provider's own ID.
	Key string
	// Title must come back as the item's title.
	Title string
	// Body must come back as the item's body, after the contract's
	// cleaning.
	Body string
	// At is the source's update time of the state.
	At time.Time
}

// Fault is a way the suite makes a fixture fail.
type Fault string

// Faults.
const (
	// FaultRevokedToken makes every request fail as unauthenticated. The
	// adapter reports [contract.ClassNeedsUserAction].
	FaultRevokedToken Fault = "revoked_token"
	// FaultRevokedAccess makes the resource one the identity may no
	// longer read. The adapter reports [contract.ClassAccessDenied].
	FaultRevokedAccess Fault = "revoked_access"
	// FaultRateLimit refuses the next request with the source's rate
	// limit and a wait of [RateLimitHint]. The adapter reports
	// [contract.ClassRateLimited] with that wait.
	FaultRateLimit Fault = "rate_limit"
	// FaultPageFailure breaks off the next request, as a dropped
	// connection or a server error. The adapter reports a class the
	// collector retries, and no part of the page.
	FaultPageFailure Fault = "page_failure"
	// FaultExpiredCursor makes the source refuse every cursor it issued
	// so far. The adapter reports [contract.ClassCursorExpired].
	FaultExpiredCursor Fault = "expired_cursor"
)

// RateLimitHint is the wait a fixture's rate limit asks for.
const RateLimitHint = 90 * time.Second

// Scenario names one scenario of the suite.
type Scenario string

// The scenarios, by the names of docs/quality-and-testing.md §8.1.
const (
	InitialImport         Scenario = "initial_import"
	Pagination            Scenario = "pagination"
	IncrementalCursor     Scenario = "incremental_cursor"
	DuplicatedEvent       Scenario = "duplicated_event"
	ReorderedEvent        Scenario = "reordered_event"
	EditedSource          Scenario = "edited_source"
	SourceDeletion        Scenario = "source_deletion"
	RevokedACL            Scenario = "revoked_acl"
	RevokedToken          Scenario = "revoked_token"
	PartialPageFailure    Scenario = "partial_page_failure"
	RateLimit             Scenario = "rate_limit"
	CursorExpiry          Scenario = "cursor_expiry"
	FullResynchronization Scenario = "full_resynchronization"
	RestartMidPage        Scenario = "restart_mid_page"
	HostileContent        Scenario = "hostile_content"
)

// Scenarios returns every scenario in the order the suite runs them.
func Scenarios() []Scenario {
	all := scenarios()
	out := make([]Scenario, len(all))
	for i := range all {
		out[i] = all[i].name
	}
	return out
}

// Options adjusts a run of the suite.
type Options struct {
	// Limit is the page size the scenarios ask for. Zero means 2, which
	// spreads the five objects of a scenario over three pages.
	Limit int
	// Skip names the scenarios the adapter cannot meet, each with the
	// reason. The suite reports them as skipped with that reason, so a
	// gap in an adapter is written down where its tests are and shows in
	// every run; a scenario is never left out silently.
	Skip []Skip
}

// Skip is a scenario an adapter cannot meet, and why.
type Skip struct {
	Scenario Scenario
	Reason   string
}

// defaultLimit is the page size of a run whose options name none.
const defaultLimit = 2

// Run runs every scenario against a fixture of its own, which
// newFixture makes. The scenarios run in parallel, so the fixtures must
// not share state.
func Run(t *testing.T, newFixture func(t *testing.T) Fixture, opts Options) {
	t.Helper()
	for _, sc := range scenarios() {
		t.Run(string(sc.name), func(t *testing.T) {
			t.Parallel()
			for _, skip := range opts.Skip {
				if skip.Scenario == sc.name {
					t.Skip("the adapter does not meet " + string(sc.name) + ": " + skip.Reason)
				}
			}
			RunScenario(t, sc.name, newFixture(t), opts)
		})
	}
}

// RunScenario runs one scenario against the fixture, whatever the
// options skip. It takes any [testing.TB], so a test of the suite itself
// can watch a scenario fail on an adapter that breaks the contract.
func RunScenario(tb testing.TB, name Scenario, fx Fixture, opts Options) {
	tb.Helper()
	for _, sc := range scenarios() {
		if sc.name != name {
			continue
		}
		s := newSession(tb, fx, opts)
		checkManifest(s)
		sc.run(s)
		s.Assert(s.fx.Writes(), qt.Equals, 0, qt.Commentf("the adapter changed the source"))
		return
	}
	tb.Fatalf("the suite has no scenario %q", name)
}

// checkManifest checks that the adapter declares itself the way the
// contract asks, for the source the fixture names.
func checkManifest(s *session) {
	m := s.col.manifest
	s.Assert(m.Check(), qt.IsNil)
	s.Assert(m.Serves(s.col.src.Provider), qt.IsTrue, qt.Commentf("the manifest does not name the provider %q", s.col.src.Provider))
	s.Assert(m.Engine, qt.Equals, s.col.access.Engine)
	s.Assert(m.Capabilities, qt.Contains, s.col.access.Capability)
	_, err := contract.NewRegistry(s.col.adapter)
	s.Assert(err, qt.IsNil)
}
