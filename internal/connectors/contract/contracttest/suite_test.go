package contracttest_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/contract/contracttest"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/fake/faketest"
)

// recorder is a [testing.TB] that records a failure instead of failing
// the test that runs it, so a test can watch a scenario fail.
type recorder struct {
	testing.TB
	mu     sync.Mutex
	failed bool
	log    []string
}

// Helper does nothing: the recorder reports no source lines.
func (*recorder) Helper() {}

func (r *recorder) fail(args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = true
	r.log = append(r.log, fmt.Sprint(args...))
}

// Fail, Error and Errorf record a failure and let the scenario go on.
func (r *recorder) Fail() { r.fail("Fail") }

func (r *recorder) Error(args ...any) { r.fail(args...) }

func (r *recorder) Errorf(format string, args ...any) { r.fail(fmt.Sprintf(format, args...)) }

// FailNow, Fatal and Fatalf record a failure and end the scenario's
// goroutine, as the testing package ends a test's.
func (r *recorder) FailNow() {
	r.fail("FailNow")
	runtime.Goexit()
}

func (r *recorder) Fatal(args ...any) {
	r.fail(args...)
	runtime.Goexit()
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.fail(fmt.Sprintf(format, args...))
	runtime.Goexit()
}

// Log and Logf drop what a scenario logs.
func (*recorder) Log(...any) {}

func (*recorder) Logf(string, ...any) {}

func (r *recorder) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *recorder) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// watch runs the scenario on a recorder in a goroutine of its own, which
// a fatal failure ends, and reports whether the scenario failed.
func watch(t *testing.T, name contracttest.Scenario, fx contracttest.Fixture) (failed bool, messages []string) {
	t.Helper()
	rec := &recorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		contracttest.RunScenario(rec, name, fx, contracttest.Options{})
	}()
	<-done
	return rec.Failed(), rec.messages()
}

// broken is a fixture whose adapter breaks the contract in one way.
type broken struct {
	contracttest.Fixture
	adapter contract.Adapter
	writes  int
}

func (b *broken) Adapter() contract.Adapter { return b.adapter }

func (b *broken) Writes() int { return b.writes }

// mutant is an adapter that changes what another one declares or returns.
type mutant struct {
	contract.Adapter
	manifest func(contract.Manifest) contract.Manifest
	prefixes func([]string) []string
	acquire  func(ctx context.Context, inner contract.Adapter, req contract.Request) (contract.Page, error)
}

func (m *mutant) Manifest() contract.Manifest {
	if m.manifest == nil {
		return m.Adapter.Manifest()
	}
	return m.manifest(m.Adapter.Manifest())
}

func (m *mutant) URLPrefixes(src contract.Source) []string {
	if m.prefixes == nil {
		return m.Adapter.URLPrefixes(src)
	}
	return m.prefixes(m.Adapter.URLPrefixes(src))
}

func (m *mutant) Acquire(ctx context.Context, req contract.Request) (contract.Page, error) {
	if m.acquire == nil {
		return m.Adapter.Acquire(ctx, req)
	}
	return m.acquire(ctx, m.Adapter, req)
}

// page changes the pages of an adapter that reads without failing.
func page(change func(req contract.Request, p contract.Page) contract.Page) func(contract.Adapter) contract.Adapter {
	return func(inner contract.Adapter) contract.Adapter {
		return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
			p, err := a.Acquire(ctx, req)
			if err != nil {
				return p, err
			}
			return change(req, p), nil
		}}
	}
}

// failure changes the errors of an adapter.
func failure(change func(err error) error) func(contract.Adapter) contract.Adapter {
	return func(inner contract.Adapter) contract.Adapter {
		return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
			p, err := a.Acquire(ctx, req)
			if err != nil {
				return contract.Page{}, change(err)
			}
			return p, nil
		}}
	}
}

// reclass reports failures of the class from as failures of the class to.
func reclass(from, to contract.Class) func(contract.Adapter) contract.Adapter {
	return failure(func(err error) error {
		if contract.ClassOf(err) != from {
			return err
		}
		return contract.Fail(to, errors.New("reclassified"))
	})
}

// breakage is one way to break the contract and the scenarios that must
// catch it.
type breakage struct {
	name  string
	mode  fake.Mode
	wrap  func(contract.Adapter) contract.Adapter
	wrote bool
	fails []contracttest.Scenario
}

func breakages() []breakage {
	return []breakage{
		{
			name: "loses the last item of a page", mode: fake.ModeDelta,
			wrap: page(func(_ contract.Request, p contract.Page) contract.Page {
				if len(p.Items) > 1 {
					p.Items = p.Items[:len(p.Items)-1]
				}
				return p
			}),
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.Pagination, contracttest.RestartMidPage},
		},
		{
			name: "ignores the cursor", mode: fake.ModeWindow,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
					req.Cursor = ""
					return a.Acquire(ctx, req)
				}}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.Pagination},
		},
		{
			name: "never ends the scan", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				n := 0
				return &mutant{Adapter: inner, acquire: func(context.Context, contract.Adapter, contract.Request) (contract.Page, error) {
					n++
					return contract.Page{More: true, Next: contract.Cursor(fmt.Sprintf("again-%d", n))}, nil
				}}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport},
		},
		{
			name: "returns more than the limit", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
					req.Limit++
					return a.Acquire(ctx, req)
				}}
			},
			fails: []contracttest.Scenario{contracttest.Pagination},
		},
		{
			name: "lists an object on two pages", mode: fake.ModeWindow,
			wrap: func(inner contract.Adapter) contract.Adapter {
				var last *contract.Item
				return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
					limit := req.Limit
					if last != nil && req.Cursor != "" {
						req.Limit--
					}
					p, err := a.Acquire(ctx, req)
					if err != nil || len(p.Items) == 0 {
						return p, err
					}
					if req.Limit < limit {
						p.Items = append([]contract.Item{*last}, p.Items...)
					}
					last = &p.Items[len(p.Items)-1]
					return p, nil
				}}
			},
			fails: []contracttest.Scenario{contracttest.Pagination},
		},
		{
			name: "gives an edited object another ID", mode: fake.ModeDelta,
			wrap: page(func(_ contract.Request, p contract.Page) contract.Page {
				for i := range p.Items {
					p.Items[i].ExternalID += "@" + p.Items[i].Version
				}
				return p
			}),
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.EditedSource},
		},
		{
			name: "gives every state the same version", mode: fake.ModeWindow,
			wrap: page(func(_ contract.Request, p contract.Page) contract.Page {
				for i := range p.Items {
					p.Items[i].Version = "v"
				}
				return p
			}),
			fails: []contracttest.Scenario{contracttest.EditedSource},
		},
		{
			name: "stamps every state with the time of the scan", mode: fake.ModeDelta,
			wrap: page(func(req contract.Request, p contract.Page) contract.Page {
				for i := range p.Items {
					p.Items[i].UpdatedAt = req.Until
				}
				return p
			}),
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.ReorderedEvent, contracttest.EditedSource},
		},
		{
			name: "keeps deletions to itself", mode: fake.ModeDelta,
			wrap: page(func(_ contract.Request, p contract.Page) contract.Page {
				p.Items = slices.DeleteFunc(p.Items, func(it contract.Item) bool { return it.Deleted })
				return p
			}),
			fails: []contracttest.Scenario{contracttest.SourceDeletion},
		},
		{
			name: "links outside the source", mode: fake.ModeDelta,
			wrap: page(func(_ contract.Request, p contract.Page) contract.Page {
				for i := range p.Items {
					if !p.Items[i].Deleted {
						p.Items[i].URL = "https://attacker.example/" + p.Items[i].ExternalID
					}
				}
				return p
			}),
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.HostileContent},
		},
		{
			name: "drops the wait of a rate limit", mode: fake.ModeDelta,
			wrap:  reclass(contract.ClassRateLimited, contract.ClassRateLimited),
			fails: []contracttest.Scenario{contracttest.RateLimit},
		},
		{
			name: "reports a rate limit as a transient failure", mode: fake.ModeDelta,
			wrap:  reclass(contract.ClassRateLimited, contract.ClassTransient),
			fails: []contracttest.Scenario{contracttest.RateLimit},
		},
		{
			name: "reports a revoked token as a transient failure", mode: fake.ModeDelta,
			wrap:  reclass(contract.ClassNeedsUserAction, contract.ClassTransient),
			fails: []contracttest.Scenario{contracttest.RevokedToken},
		},
		{
			name: "reports a denied resource as a revoked token", mode: fake.ModeWindow,
			wrap:  reclass(contract.ClassAccessDenied, contract.ClassNeedsUserAction),
			fails: []contracttest.Scenario{contracttest.RevokedACL},
		},
		{
			name: "reports an expired cursor as a transient failure", mode: fake.ModeDelta,
			wrap:  reclass(contract.ClassCursorExpired, contract.ClassTransient),
			fails: []contracttest.Scenario{contracttest.CursorExpiry},
		},
		{
			name: "reports a broken page as a revoked token", mode: fake.ModeDelta,
			wrap:  reclass(contract.ClassTransient, contract.ClassNeedsUserAction),
			fails: []contracttest.Scenario{contracttest.PartialPageFailure},
		},
		{
			name: "returns a short page for one that broke off", mode: fake.ModeWindow,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, acquire: func(ctx context.Context, a contract.Adapter, req contract.Request) (contract.Page, error) {
					p, err := a.Acquire(ctx, req)
					if contract.ClassOf(err) == contract.ClassTransient {
						return contract.Page{}, nil
					}
					return p, err
				}}
			},
			fails: []contracttest.Scenario{contracttest.PartialPageFailure},
		},
		{
			name: "names another provider", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, manifest: func(m contract.Manifest) contract.Manifest {
					m.Providers = []string{"other"}
					return m
				}}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.RateLimit},
		},
		{
			name: "declares a capability it lists as exhaustive without implementing it", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, manifest: func(m contract.Manifest) contract.Manifest {
					m.Exhaustive = append(m.Exhaustive, "search")
					return m
				}}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport},
		},
		{
			name: "claims the whole web as its source", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, prefixes: func([]string) []string { return []string{"https://"} }}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport},
		},
		{
			name: "names a prefix that admits a sibling path", mode: fake.ModeDelta,
			wrap: func(inner contract.Adapter) contract.Adapter {
				return &mutant{Adapter: inner, prefixes: func(p []string) []string {
					return []string{strings.TrimSuffix(p[0], "/")}
				}}
			},
			fails: []contracttest.Scenario{contracttest.InitialImport, contracttest.HostileContent},
		},
		{
			name: "changes the source", mode: fake.ModeDelta, wrote: true,
			wrap:  func(inner contract.Adapter) contract.Adapter { return inner },
			fails: contracttest.Scenarios(),
		},
	}
}

// The suite must fail where an adapter breaks the contract: a suite that
// passes whatever it is given proves nothing about the adapters that plug
// into it.
func TestSuiteCatchesBrokenAdapters(t *testing.T) {
	t.Parallel()
	for _, b := range breakages() {
		for _, name := range b.fails {
			t.Run(b.name+"/"+string(name), func(t *testing.T) {
				t.Parallel()
				inner := faketest.New(t, fake.Config{Mode: b.mode})
				fx := &broken{Fixture: inner, adapter: b.wrap(inner.Adapter())}
				if b.wrote {
					fx.writes = 1
				}
				failed, messages := watch(t, name, fx)
				qt.Assert(t, failed, qt.IsTrue, qt.Commentf("the scenario passed an adapter that %s", b.name))
				qt.Assert(t, len(messages) > 0, qt.IsTrue)
				t.Logf("the scenario failed with: %s", messages[0])
			})
		}
	}
}

// The same watcher sees every scenario pass on the fake as it is, so a
// failure above comes from the breakage and not from the watcher.
func TestSuitePassesTheFakeUnderTheWatcher(t *testing.T) {
	t.Parallel()
	for _, mode := range []fake.Mode{fake.ModeDelta, fake.ModeWindow} {
		for _, name := range contracttest.Scenarios() {
			t.Run(fmt.Sprintf("mode %d/%s", mode, name), func(t *testing.T) {
				t.Parallel()
				failed, messages := watch(t, name, faketest.New(t, fake.Config{Mode: mode}))
				qt.Assert(t, failed, qt.IsFalse, qt.Commentf("%v", messages))
			})
		}
	}
}

func TestScenariosCoverTheConnectorMatrix(t *testing.T) {
	t.Parallel()
	// The thirteen scenarios of docs/quality-and-testing.md §8.1, and the
	// two the suite adds: a restart in the middle of a scan, which the
	// same section asks for, and hostile content.
	want := []contracttest.Scenario{
		"initial_import", "pagination", "incremental_cursor", "duplicated_event", "reordered_event", "edited_source",
		"source_deletion", "revoked_acl", "revoked_token", "partial_page_failure", "rate_limit", "cursor_expiry",
		"full_resynchronization", "restart_mid_page", "hostile_content",
	}
	qt.Assert(t, contracttest.Scenarios(), qt.DeepEquals, want)
}

func TestRunScenarioRefusesAnUnknownScenario(t *testing.T) {
	t.Parallel()
	failed, messages := watch(t, "no_such_scenario", faketest.New(t, fake.Config{}))
	qt.Assert(t, failed, qt.IsTrue)
	qt.Assert(t, messages, qt.DeepEquals, []string{`the suite has no scenario "no_such_scenario"`})
}

// A skipped scenario is reported as skipped with its reason and never
// reaches the fixture; the suite leaves none out silently.
func TestRunReportsSkippedScenarios(t *testing.T) {
	t.Parallel()
	var skipped []contracttest.Skip
	for _, name := range contracttest.Scenarios() {
		skipped = append(skipped, contracttest.Skip{Scenario: name, Reason: "the test skips it"})
	}
	var made atomic.Int32
	// The scenarios run in parallel, after this function returns.
	t.Cleanup(func() { qt.Assert(t, made.Load(), qt.Equals, int32(0)) })
	contracttest.Run(t, func(t *testing.T) contracttest.Fixture {
		t.Helper()
		made.Add(1)
		return faketest.New(t, fake.Config{})
	}, contracttest.Options{Skip: skipped})
}
