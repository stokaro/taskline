package fake_test

import (
	"context"
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	account  = "ada@example.org"
	resource = "inbox"
)

func at(n int) time.Time {
	return time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Minute)
}

func src(tb testing.TB) contract.Source {
	tb.Helper()
	id, err := domain.ParseSourceConnectionID("5c000000-0000-4000-8000-000000000001")
	if err != nil {
		tb.Fatal(err)
	}
	return contract.Source{Connection: id, Provider: fake.Provider, Account: account, Resource: resource}
}

func req(tb testing.TB, cursor contract.Cursor, limit int) contract.Request {
	tb.Helper()
	return contract.Request{Source: src(tb), Cursor: cursor, Until: at(100), Limit: limit}
}

func ids(p contract.Page) []string {
	out := make([]string, len(p.Items))
	for i := range p.Items {
		out[i] = p.Items[i].ExternalID
	}
	return out
}

func seeded(cfg fake.Config) *fake.Source {
	s := fake.New(cfg)
	for i, id := range []string{"c", "a", "b"} {
		s.Put(account, resource, fake.Object{ID: id, Title: "Task " + id, Body: "Body " + id, At: at(i + 1)})
	}
	return s
}

func TestManifest(t *testing.T) {
	t.Parallel()
	delta, search, full := domain.CapabilityDelta, domain.CapabilitySearch, domain.CapabilityFullScan
	for name, tc := range map[string]struct {
		cfg  fake.Config
		want contract.Manifest
	}{
		"the default is a change log": {fake.Config{}, contract.Manifest{
			Engine: domain.EngineAPI, Providers: []string{"fake"}, Capabilities: []domain.AcquisitionCapability{delta, full},
			Exhaustive: []domain.AcquisitionCapability{delta, full}, Tombstones: true, MaxPage: fake.DefaultPage,
		}},
		"a listing": {fake.Config{Mode: fake.ModeWindow, Provider: "tracker", MaxPage: 7}, contract.Manifest{
			Engine: domain.EngineAPI, Providers: []string{"tracker"}, Capabilities: []domain.AcquisitionCapability{search, full},
			Exhaustive: []domain.AcquisitionCapability{search, full}, MaxPage: 7,
		}},
		"a selective source": {fake.Config{Mode: fake.ModeWindow, Selective: true}, contract.Manifest{
			Engine: domain.EngineAPI, Providers: []string{"fake"}, Capabilities: []domain.AcquisitionCapability{search, full},
			MaxPage: fake.DefaultPage,
		}},
		"a model-backed source": {fake.Config{ModelBacked: true}, contract.Manifest{
			Engine: domain.EngineAPI, Providers: []string{"fake"}, Capabilities: []domain.AcquisitionCapability{delta, full},
			Exhaustive: []domain.AcquisitionCapability{delta, full}, Tombstones: true, ModelBacked: true, MaxPage: fake.DefaultPage,
		}},
		"an installed CLI": {fake.Config{Engine: domain.EngineAgentCLI, Selective: true}, contract.Manifest{
			Engine: domain.EngineAgentCLI, Providers: []string{"fake"},
			Capabilities: []domain.AcquisitionCapability{domain.CapabilityModelAssisted}, ModelBacked: true, MaxPage: fake.DefaultPage,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := fake.New(tc.cfg).Manifest()
			qt.Assert(t, m, qt.DeepEquals, tc.want)
			qt.Assert(t, m.Check(), qt.IsNil)
		})
	}
}

func TestURLPrefixes(t *testing.T) {
	t.Parallel()
	s := fake.New(fake.Config{})
	odd := contract.Source{Account: "a b/c", Resource: "x?y#z"}
	qt.Assert(t, s.URLPrefixes(odd), qt.DeepEquals, []string{"https://fake.example/a%20b%2Fc/x%3Fy%23z/"})
	qt.Assert(t, s.URLPrefixes(src(t)), qt.DeepEquals, []string{"https://fake.example/ada@example.org/inbox/"})
}

// A change log lists what is there on the first scan, by ID, and the
// changes after its cursor on every later one, deletions included.
func TestDeltaMode(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	first, err := s.Acquire(t.Context(), req(t, "", 2))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(first), qt.DeepEquals, []string{"a", "b"})
	qt.Assert(t, first.More, qt.IsTrue)
	// A change made while the listing runs is read by the scan after it.
	s.Put(account, resource, fake.Object{ID: "a", Title: "Task a again", At: at(10)})
	second, err := s.Acquire(t.Context(), req(t, first.Next, 2))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(second), qt.DeepEquals, []string{"c"})
	qt.Assert(t, second.More, qt.IsFalse)
	qt.Assert(t, second.Next, qt.Not(qt.Equals), contract.Cursor(""))

	s.Delete(account, resource, "b", at(11))
	s.Delete(account, resource, "never there", at(11))
	changes, err := s.Acquire(t.Context(), req(t, second.Next, 1))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(changes), qt.DeepEquals, []string{"a"})
	qt.Assert(t, changes.Items[0].Title, qt.Equals, "Task a again")
	qt.Assert(t, changes.Items[0].Version, qt.Equals, "r2")
	qt.Assert(t, changes.Items[0].UpdatedAt, qt.Equals, at(10))
	qt.Assert(t, changes.Items[0].CreatedAt, qt.Equals, at(2))
	qt.Assert(t, changes.More, qt.IsTrue)
	rest, err := s.Acquire(t.Context(), req(t, changes.Next, 1))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, rest.Items, qt.DeepEquals, []contract.Item{
		{ExternalID: "b", Version: "r2", Deleted: true, UpdatedAt: at(11), CreatedAt: at(3)},
	})
	qt.Assert(t, rest.More, qt.IsFalse)
	// With nothing new the scan ends where it started.
	none, err := s.Acquire(t.Context(), req(t, rest.Next, 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, none.Items, qt.HasLen, 0)
	qt.Assert(t, none.Next, qt.Equals, rest.Next)
	qt.Assert(t, none.More, qt.IsFalse)
}

// The first scan of a change log honors the start of its window.
func TestDeltaModeListsFromTheStartOfTheWindow(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	r := req(t, "", 5)
	r.Since = at(2)
	p, err := s.Acquire(t.Context(), r)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"a", "b"})
}

// A listing returns what changed at or after the start of the window, in
// the order of the update times, keeps no cursor between scans and tells
// of no deletion.
func TestWindowMode(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{Mode: fake.ModeWindow})
	s.Put(account, resource, fake.Object{ID: "d", Title: "Task d", At: at(1)})
	first, err := s.Acquire(t.Context(), req(t, "", 2))
	qt.Assert(t, err, qt.IsNil)
	// Two objects share a time; the ID breaks the tie.
	qt.Assert(t, ids(first), qt.DeepEquals, []string{"c", "d"})
	qt.Assert(t, first.More, qt.IsTrue)
	second, err := s.Acquire(t.Context(), req(t, first.Next, 2))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(second), qt.DeepEquals, []string{"a", "b"})
	qt.Assert(t, second.More, qt.IsFalse)
	qt.Assert(t, second.Next, qt.Equals, contract.Cursor(""))

	s.Delete(account, resource, "a", at(20))
	r := req(t, "", 5)
	r.Since = at(2)
	later, err := s.Acquire(t.Context(), r)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(later), qt.DeepEquals, []string{"b"})
	qt.Assert(t, later.Items[0], qt.DeepEquals, contract.Item{
		ExternalID: "b", Version: "r1", Kind: "note", URL: "https://fake.example/ada@example.org/inbox/b", Title: "Task b",
		Body: "Body b", Status: contract.StatusOpen, Attributes: []contract.Attribute{{Name: "resource", Value: "inbox"}},
		CreatedAt: at(3), UpdatedAt: at(3),
	})
}

// A timestamp can span several pages. Resume after the last ID at that
// timestamp, even if an earlier page ended at exactly the same instant.
func TestWindowPagesThroughTies(t *testing.T) {
	t.Parallel()
	s := fake.New(fake.Config{Mode: fake.ModeWindow})
	for _, id := range []string{"c", "a", "b"} {
		s.Put(account, resource, fake.Object{ID: id, Title: id, At: at(1)})
	}
	var cursor contract.Cursor
	for _, id := range []string{"a", "b", "c"} {
		p, err := s.Acquire(t.Context(), req(t, cursor, 1))
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, ids(p), qt.DeepEquals, []string{id})
		qt.Assert(t, p.More, qt.Equals, id != "c")
		qt.Assert(t, p.Next == "", qt.Equals, !p.More)
		cursor = p.Next
	}
}

func TestItems(t *testing.T) {
	t.Parallel()
	s := fake.New(fake.Config{NoVersions: true})
	s.Put(account, resource, fake.Object{ID: "x/y z", Title: "Done", Done: true, At: at(1)})
	p, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, p.Items[0].Version, qt.Equals, "")
	qt.Assert(t, p.Items[0].Status, qt.Equals, contract.StatusDone)
	qt.Assert(t, p.Items[0].URL, qt.Equals, "https://fake.example/ada@example.org/inbox/x%2Fy%20z")
	// What the fake returns passes the contract's checks.
	checked, err := contract.Check(s.URLPrefixes(src(t)), req(t, "", 5), p)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, checked.Holes, qt.HasLen, 0)
	qt.Assert(t, checked.Observations, qt.HasLen, 1)
}

func TestAccountsAndResourcesAreApart(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	s.Put(account, "archive", fake.Object{ID: "z", Title: "Task z", At: at(1)})
	s.Put("bob@example.org", resource, fake.Object{ID: "y", Title: "Task y", At: at(1)})
	other := req(t, "", 5)
	other.Source.Resource = "archive"
	p, err := s.Acquire(t.Context(), other)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"z"})
	bob := req(t, "", 5)
	bob.Source.Account = "bob@example.org"
	p, err = s.Acquire(t.Context(), bob)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"y"})
}

// The page never exceeds the request's limit or the source's own.
func TestPageLimit(t *testing.T) {
	t.Parallel()
	for _, mode := range []fake.Mode{fake.ModeDelta, fake.ModeWindow} {
		s := seeded(fake.Config{Mode: mode, MaxPage: 2})
		p, err := s.Acquire(t.Context(), req(t, "", 3))
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, p.Items, qt.HasLen, 2)
		qt.Assert(t, p.More, qt.IsTrue)
		p, err = s.Acquire(t.Context(), req(t, "", 1))
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, p.Items, qt.HasLen, 1)
	}
}

func TestFaults(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fault   fake.Fault
		class   contract.Class
		lasting bool
	}{
		"revoked token": {fake.RevokedToken, contract.ClassNeedsUserAction, true},
		"unavailable":   {fake.Unavailable, contract.ClassUnavailable, true},
		"rate limit":    {fake.RateLimit, contract.ClassRateLimited, false},
		"page failure":  {fake.PageFailure, contract.ClassTransient, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := seeded(fake.Config{})
			s.Fail(tc.fault)
			p, err := s.Acquire(t.Context(), req(t, "", 5))
			qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
			qt.Assert(t, p, qt.DeepEquals, contract.Page{})
			_, err = s.Acquire(t.Context(), req(t, "", 5))
			if tc.lasting {
				qt.Assert(t, contract.ClassOf(err), qt.Equals, tc.class)
				s.Clear(tc.fault)
				_, err = s.Acquire(t.Context(), req(t, "", 5))
			}
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, s.Writes(), qt.Equals, 0)
		})
	}
}

func TestRateLimitHint(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	s.Fail(fake.RateLimit)
	_, err := s.Acquire(t.Context(), req(t, "", 5))
	wait, ok := contract.RetryAfter(err)
	qt.Assert(t, ok, qt.IsTrue)
	qt.Assert(t, wait, qt.Equals, fake.RateLimitHint)
}

// A fault that was cleared before any request never fires.
func TestClearedFault(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	s.Fail(fake.RateLimit)
	s.Clear(fake.RateLimit)
	_, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
}

// A denied resource fails on its own; the other resources read on.
func TestDeny(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	s.Put(account, "archive", fake.Object{ID: "z", Title: "Task z", At: at(1)})
	s.Deny(account, resource)
	_, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	other := req(t, "", 5)
	other.Source.Resource = "archive"
	_, err = s.Acquire(t.Context(), other)
	qt.Assert(t, err, qt.IsNil)
	s.Allow(account, resource)
	_, err = s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	// A revoked token is reported before a denied resource.
	s.Deny(account, resource)
	s.Fail(fake.RevokedToken)
	_, err = s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassNeedsUserAction)
}

func TestExpireCursors(t *testing.T) {
	t.Parallel()
	for _, mode := range []fake.Mode{fake.ModeDelta, fake.ModeWindow} {
		s := seeded(fake.Config{Mode: mode})
		first, err := s.Acquire(t.Context(), req(t, "", 2))
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, first.Next, qt.Not(qt.Equals), contract.Cursor(""))
		s.ExpireCursors()
		_, err = s.Acquire(t.Context(), req(t, first.Next, 2))
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired)
		// A scan from the start gets cursors that work.
		again, err := s.Acquire(t.Context(), req(t, "", 2))
		qt.Assert(t, err, qt.IsNil)
		_, err = s.Acquire(t.Context(), req(t, again.Next, 2))
		qt.Assert(t, err, qt.IsNil)
	}
}

// A cursor the source did not issue, or issued for the other way of
// reading, is refused as expired rather than read as something else.
func TestForeignCursors(t *testing.T) {
	t.Parallel()
	log, listing := seeded(fake.Config{}), seeded(fake.Config{Mode: fake.ModeWindow})
	fromLog, err := log.Acquire(t.Context(), req(t, "", 2))
	qt.Assert(t, err, qt.IsNil)
	fromListing, err := listing.Acquire(t.Context(), req(t, "", 2))
	qt.Assert(t, err, qt.IsNil)
	for _, tc := range []struct {
		source *fake.Source
		cursor contract.Cursor
	}{
		{log, fromListing.Next},
		{listing, fromLog.Next},
		{log, "nonsense"},
		{listing, "win:0:x:a"},
		{log, "delta:x:1:"},
		{log, "delta:0:x:"},
		{log, "snap:9:1:a"},
	} {
		_, err := tc.source.Acquire(t.Context(), req(t, tc.cursor, 2))
		qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassCursorExpired, qt.Commentf("cursor %q", tc.cursor))
	}
}

// PutRaw hands the collector a record exactly as given, once.
func TestPutRaw(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	poison := contract.Item{ExternalID: "poison", URL: "https://attacker.example/x"}
	s.PutRaw(account, resource, poison)
	p, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"a", "b", "c", "poison"})
	qt.Assert(t, p.Items[3], qt.DeepEquals, poison)
	p, err = s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"a", "b", "c"})
}

func TestUsageAndRequests(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	p, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, p.Usage, qt.Equals, contract.Usage{Requests: 1})
	s.Fail(fake.RateLimit)
	_, err = s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNotNil)
	qt.Assert(t, s.Requests(), qt.Equals, 2)

	// A model-backed acquisition counts its call; its tokens are unknown,
	// which is not zero.
	cli := seeded(fake.Config{Engine: domain.EngineAgentCLI})
	p, err = cli.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, p.Usage, qt.Equals, contract.Usage{Requests: 1, ModelCalls: 1})
	qt.Assert(t, p.Usage.InputTokens.Known, qt.IsFalse)
}

func TestAcquireRefusesWithoutReading(t *testing.T) {
	t.Parallel()
	s := seeded(fake.Config{})
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("the core stops"))
	_, err := s.Acquire(ctx, req(t, "", 5))
	qt.Assert(t, err, qt.ErrorMatches, "the core stops")
	bad := req(t, "", 0)
	_, err = s.Acquire(t.Context(), bad)
	qt.Assert(t, contract.ClassOf(err), qt.Equals, contract.ClassMalformed)
	// Neither counts as a request to the source.
	qt.Assert(t, s.Requests(), qt.Equals, 0)
}

// An object made again after its deletion goes on from the version of its
// tombstone: a version names one state of the object, so a version the
// store saw before the deletion never comes back with other content.
func TestRecreatedObjectNeverRepeatsAVersion(t *testing.T) {
	t.Parallel()
	s := fake.New(fake.Config{})
	s.Put(account, resource, fake.Object{ID: "a", Title: "Task a", At: at(1)})
	s.Delete(account, resource, "a", at(2))
	s.Put(account, resource, fake.Object{ID: "a", Title: "Task a made again", At: at(3)})
	p, err := s.Acquire(t.Context(), req(t, "", 5))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, ids(p), qt.DeepEquals, []string{"a"})
	qt.Assert(t, p.Items[0].Version, qt.Equals, "r3")
	qt.Assert(t, p.Items[0].Title, qt.Equals, "Task a made again")
}
