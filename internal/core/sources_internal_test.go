package core

// These are white-box tests: the source scheduler is unexported wiring of
// the serving core, and its passes run on the core's clock every minute,
// which the exported ServeLocal cannot step without waiting for real
// minutes.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/keyrouting"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// manualClock is a clock the test moves; its timers fire when it passes
// their instant.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.timers = slices.DeleteFunc(c.timers, func(t *manualTimer) bool {
		if t.at.After(c.now) {
			return false
		}
		t.ch <- c.now
		return true
	})
}

func (c *manualClock) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &manualTimer{c: c, at: c.now.Add(d), ch: make(chan time.Time, 1)}
	c.timers = append(c.timers, t)
	return t
}

type manualTimer struct {
	c  *manualClock
	at time.Time
	ch chan time.Time
}

func (t *manualTimer) C() <-chan time.Time { return t.ch }

func (t *manualTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	n := len(t.c.timers)
	t.c.timers = slices.DeleteFunc(t.c.timers, func(x *manualTimer) bool { return x == t })
	return len(t.c.timers) < n
}

// sourcesEnv is a store with a personal source connection that a fake
// source serves, and the service and scheduler of a core.
type sourcesEnv struct {
	c      *qt.C
	clock  *manualClock
	store  *sqlite.Store
	svc    *application.Service
	info   sqlite.Info
	conn   domain.SourceConnection
	source *fake.Source
}

const (
	sourcesAccount  = "dev@example.org"
	sourcesResource = "inbox"
)

func newSourcesEnv(c *qt.C) *sourcesEnv {
	clk := &manualClock{now: time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)}
	idSrc := ids.NewSequence("sources")
	store, err := sqlite.Open(c.Context(), sqlite.Options{
		Path: filepath.Join(c.TempDir(), StoreFile), BuildID: "test-build", Clock: clk, IDs: idSrc,
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(store.Close(), qt.IsNil) })
	info := store.Info()
	svc := application.New(application.Config{
		Store: store, Clock: clk, IDs: idSrc, Lineage: info.AuthorityLineage, Zones: tz.Database{},
	})
	c.Cleanup(svc.Close)
	e := &sourcesEnv{c: c, clock: clk, store: store, svc: svc, info: info, source: fake.New(fake.Config{Provider: "github"})}
	e.conn = e.addConnection(idSrc)
	return e
}

func (e *sourcesEnv) addConnection(idSrc ids.Source) domain.SourceConnection {
	u, err := idSrc.NewUUID()
	e.c.Assert(err, qt.IsNil)
	pid, err := domain.SourceAccessProfileIDFrom(u)
	e.c.Assert(err, qt.IsNil)
	p, err := domain.CreateSourceAccessProfile(domain.NewSourceAccessProfile{
		ID: pid, WorkspaceID: e.info.Workspace, Engine: domain.EngineAPI, Host: "work-laptop", SourceIdentity: sourcesAccount,
		Capabilities: []domain.AcquisitionCapability{domain.CapabilityDelta, domain.CapabilityFullScan},
		At:           e.clock.Now(), By: e.info.Owner,
	})
	e.c.Assert(err, qt.IsNil)
	u, err = idSrc.NewUUID()
	e.c.Assert(err, qt.IsNil)
	cid, err := domain.SourceConnectionIDFrom(u)
	e.c.Assert(err, qt.IsNil)
	conn, err := domain.CreateSourceConnection(domain.NewSourceConnection{
		ID: cid, WorkspaceID: e.info.Workspace, Provider: "github", Account: sourcesAccount, Resources: []string{sourcesResource},
		AccessProfile: pid, At: e.clock.Now(), By: e.info.Owner,
	})
	e.c.Assert(err, qt.IsNil)
	err = e.store.Update(e.c.Context(), func(ctx context.Context, tx application.Tx) error {
		if ierr := tx.InsertSourceAccessProfile(ctx, p); ierr != nil {
			return ierr
		}
		return tx.InsertSourceConnection(ctx, conn)
	})
	e.c.Assert(err, qt.IsNil)
	return conn
}

// withFake returns the adapters of the env's fake source.
func (e *sourcesEnv) withFake() collector.Adapters {
	e.c.Helper()
	r, err := contract.NewRegistry(e.source)
	e.c.Assert(err, qt.IsNil)
	return r
}

func (e *sourcesEnv) scheduler(adapters collector.Adapters) *sourceScheduler {
	e.c.Helper()
	s, err := newSourceScheduler(e.svc, adapters, e.info.Owner, e.clock, slog.New(slog.DiscardHandler))
	e.c.Assert(err, qt.IsNil)
	return s
}

func (e *sourcesEnv) setHourly() {
	e.c.Helper()
	_, err := e.svc.SetSourceSchedule(e.c.Context(), e.info.Owner, application.SetSourceSchedule{
		Workspace: e.info.Workspace, Connection: e.conn.ID(), Resource: sourcesResource,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, Capability: domain.CapabilityDelta, Enabled: true,
	})
	e.c.Assert(err, qt.IsNil)
}

func (e *sourcesEnv) runs() []application.SourceRun {
	e.c.Helper()
	runs, err := e.svc.SourceRuns(e.c.Context(), e.info.Owner, e.info.Workspace, e.conn.ID(), sourcesResource, 10)
	e.c.Assert(err, qt.IsNil)
	return runs
}

func (e *sourcesEnv) put(id string) {
	e.source.Put(sourcesAccount, sourcesResource, fake.Object{ID: id, Title: "Task " + id, At: e.clock.Now().Add(-time.Minute)})
}

// A pass runs what is due through the collector and finishes it; the
// next slot runs after the interval, and nothing runs before it.
func TestSourcePassRunsDueSchedules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	for _, id := range []string{"a", "b", "c"} {
		e.put(id)
	}
	e.setHourly()
	s := e.scheduler(e.withFake())
	c.Assert(s.pass(c.Context()), qt.Equals, sourcePoll)
	runs := e.runs()
	c.Assert(runs, qt.HasLen, 1)
	c.Assert(runs[0].State, qt.Equals, application.RunStateSucceeded)
	c.Assert(runs[0].Coverage, qt.Equals, application.CoverageComplete)
	c.Assert(runs[0].Changes, qt.Equals, 3)

	e.clock.advance(30 * time.Minute)
	c.Assert(s.pass(c.Context()), qt.Equals, sourceMinWait)
	c.Assert(e.runs(), qt.HasLen, 1)
	e.clock.advance(59 * time.Minute)
	e.put("d")
	// The second scan can commit while the first is being reconciled.
	c.Assert(s.pass(c.Context()), qt.Equals, sourceMinWait)
	c.Assert(s.pass(c.Context()), qt.Equals, sourcePoll)
	runs = e.runs()
	c.Assert(runs, qt.HasLen, 2)
	c.Assert(runs[0].Trigger, qt.Equals, application.RunScheduled)
	c.Assert(runs[0].Changes, qt.Equals, 1)
}

// A rescan after a long outage can only reach the most recent 30 days.
// The stored gap must outlive the collector that saw the expired cursor.
func TestBoundedRescanKeepsTheLastCompleteCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.put("old")
	e.setHourly()
	first := e.clock.Now()
	e.scheduler(e.withFake()).pass(t.Context())
	c.Assert(e.runs()[0].Coverage, qt.Equals, application.CoverageComplete)

	e.clock.advance(24 * time.Hour)
	e.put("outside")
	e.clock.advance(31 * 24 * time.Hour)
	e.put("inside")
	e.source.ExpireCursors()
	actor := application.Actor{Principal: e.info.Owner}
	s := e.scheduler(e.withFake())
	col, err := collector.New(collector.Config{
		Core: e.svc, Adapters: e.withFake(), Owner: actor, Clock: e.clock, MaxPages: 1,
	})
	c.Assert(err, qt.IsNil)
	s.collector = col
	ran, err := s.runOne(t.Context(), e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(ran, qt.IsTrue)
	rebuild := e.runs()[0]
	c.Assert(rebuild.Expirations, qt.Equals, 1)
	c.Assert(rebuild.InFlight, qt.IsTrue)

	e.clock.advance(time.Minute)
	e.scheduler(e.withFake()).pass(t.Context())
	done := e.runs()[0]
	c.Assert(done.Trigger, qt.Equals, application.RunContinue)
	c.Assert(done.Occurrence, qt.Equals, rebuild.Occurrence)
	c.Assert(done.Changes, qt.Equals, 1)
	c.Assert(done.Coverage, qt.Equals, application.CoveragePartial)
	overview, err := e.svc.ListSourceOverview(t.Context(), actor, e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	scope := overview.Scopes[0]
	c.Assert(scope.Schedule.LastCompleteAt, qt.Equals, first)
	shown := ipc.SourceScopeOf(scope)
	c.Assert(shown.Progress, qt.IsNotNil)
	c.Assert(shown.Progress.Truncated, qt.IsTrue)
	c.Assert(shown.Progress.AttemptedFrom, qt.Equals, rebuild.StartedAt.Add(-30*24*time.Hour))
	c.Assert(shown.Progress.ReadThrough, qt.Equals, rebuild.StartedAt)
}

func TestSelectiveDeltaNeverAdvancesLastComplete(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.source = fake.New(fake.Config{Provider: "github", Selective: true})
	e.put("a")
	e.setHourly()
	e.scheduler(e.withFake()).pass(c.Context())
	runs := e.runs()
	c.Assert(runs, qt.HasLen, 1)
	c.Check(runs[0].Coverage, qt.Equals, application.CoveragePartial)
	overview, err := e.svc.ListSourceOverview(t.Context(), application.Actor{Principal: e.info.Owner}, e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	c.Check(overview.Scopes[0].Schedule.LastCompleteAt.IsZero(), qt.IsTrue)
}

func TestReplayedWindowDoesNotSignalAChange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.source = fake.New(fake.Config{Provider: "github", Mode: fake.ModeWindow, Selective: true})
	e.put("a")
	_, err := e.svc.SetSourceSchedule(t.Context(), e.info.Owner, application.SetSourceSchedule{
		Workspace: e.info.Workspace, Connection: e.conn.ID(), Resource: sourcesResource,
		Schedule:   schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
		Adaptive:   application.AdaptiveBounds{Minimum: 5 * time.Minute, Maximum: 2 * time.Hour},
		Capability: domain.CapabilityFullScan, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	s := e.scheduler(e.withFake())
	s.pass(c.Context())
	// The second scan includes the same object in its overlap.
	e.clock.advance(6 * time.Minute)
	s.pass(c.Context())
	runs := e.runs()
	c.Assert(runs, qt.HasLen, 2)
	c.Assert(runs[1].Changes, qt.Equals, 1)
	c.Check(runs[0].Changes, qt.Equals, 0)
	overview, err := e.svc.ListSourceOverview(t.Context(), application.Actor{Principal: e.info.Owner}, e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	c.Check(overview.Scopes[0].Schedule.Cadence.Reason, qt.Equals, application.CadencePartial)
}

func TestSourceOverviewSeparatesAttemptedWindowAndReadWatermark(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.put("request")
	e.setHourly()
	e.scheduler(e.withFake()).pass(c.Context())
	actor := application.Actor{Principal: e.info.Owner}
	overview, err := e.svc.ListSourceOverview(t.Context(), actor, e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Connections, qt.HasLen, 1)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	completed := overview.Scopes[0].Progress
	c.Assert(completed.Through, qt.Equals, e.clock.Now())

	e.clock.advance(time.Hour)
	incomplete := completed.Begin(e.clock.Now(), contract.DefaultWindow())
	err = e.svc.MoveSourceProgress(t.Context(), e.info.Owner, application.MoveSourceProgress{
		Workspace: e.info.Workspace, Connection: e.conn.ID(), Resource: sourcesResource, From: completed, To: incomplete,
	})
	c.Assert(err, qt.IsNil)
	overview, err = e.svc.ListSourceOverview(t.Context(), actor, e.info.Workspace)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	shown := ipc.SourceScopeOf(overview.Scopes[0])
	c.Assert(shown.Progress, qt.IsNotNil)
	c.Assert(shown.Progress.InFlight, qt.IsTrue)
	c.Assert(shown.Progress.ReadThrough, qt.Equals, completed.Through)
	c.Assert(shown.Progress.AttemptedFrom, qt.Equals, completed.Through.Add(-10*time.Minute))
	c.Assert(shown.Progress.AttemptedUntil, qt.Equals, e.clock.Now())
	c.Assert(shown.Progress.Pages, qt.Equals, 0)
}

// After a restart the run that the ended process left is fenced and its
// occurrence runs again in the first pass.
func TestSourceSchedulerResumesAfterARestart(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.put("a")
	e.setHourly()
	left, ok, err := e.svc.ClaimSourceRun(c.Context(), e.info.Owner, application.ClaimSourceRun{Workspace: e.info.Workspace})
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsTrue)

	s := e.scheduler(e.withFake())
	s.recover(c.Context())
	s.pass(c.Context())
	runs := e.runs()
	c.Assert(runs, qt.HasLen, 2)
	c.Assert(runs[1].ID, qt.Equals, left.Run.ID)
	c.Assert(runs[1].State, qt.Equals, application.RunStateFenced)
	c.Assert(runs[0].Trigger, qt.Equals, application.RunContinue)
	c.Assert(runs[0].Occurrence, qt.Equals, left.Run.Occurrence)
	c.Assert(runs[0].State, qt.Equals, application.RunStateSucceeded)
}

// Without an adapter a run fails as blocked and backs off; the source is
// never read.
func TestSourceRunWithoutAnAdapterIsBlocked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSourcesEnv(c)
	e.setHourly()
	e.scheduler((*contract.Registry)(nil)).pass(c.Context())
	runs := e.runs()
	c.Assert(runs, qt.HasLen, 1)
	c.Assert(runs[0].State, qt.Equals, application.RunStateFailed)
	c.Assert(runs[0].Failure, qt.Equals, "no_adapter")
	c.Assert(runs[0].Coverage, qt.Equals, application.CoverageBlocked)
	c.Assert(e.source.Requests(), qt.Equals, 0)
}

func TestOutcomeCountsOnlyMaterialChangesAndReportsMissingLimit(t *testing.T) {
	t.Parallel()
	result := collector.Result{
		Pages: []application.SourcePage{{MissingTruncated: true}},
		Changes: []application.EvidenceChange{
			{Change: contract.ChangeNone},
			{Change: contract.ChangeTouched},
			{Change: contract.ChangeStale},
			{Change: contract.ChangeNew},
			{Change: contract.ChangeChanged},
			{Change: contract.ChangeDeleted},
			{Change: contract.ChangeRestored},
			{Change: contract.ChangeMissing},
		},
	}
	out := outcomeOf(result, nil)
	qt.Assert(t, out.Changes, qt.Equals, 5)
	qt.Assert(t, out.Truncated, qt.IsTrue)
}

// A failure of the source is classified, and a rate limit's wait is
// honored.
func TestOutcomeOfAFailedScan(t *testing.T) {
	t.Parallel()
	limited := contract.RateLimited(2*time.Hour, nil)
	out := outcomeOf(collector.Result{}, limited)
	qt.Assert(t, out.Failure, qt.Equals, string(contract.ClassRateLimited))
	qt.Assert(t, out.RetryAfter, qt.Equals, 2*time.Hour)
	qt.Assert(t, out.Blocked, qt.IsFalse)
	denied := outcomeOf(collector.Result{}, contract.Fail(contract.ClassAccessDenied, nil))
	qt.Assert(t, denied.Blocked, qt.IsTrue)
	qt.Assert(t, denied.Failure, qt.Equals, "access_denied")
}

// fakeWorkspaces is a command layer with no workspaces: the loop's passes
// then only sleep.
type fakeWorkspaces struct {
	sourceCore
	passes *atomic.Int32
}

func (f fakeWorkspaces) Workspaces(context.Context, application.Actor) ([]domain.WorkspaceID, error) {
	f.passes.Add(1)
	return nil, nil
}

func TestRefreshWakesTheIdleSchedulerWithoutSpinning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		owner, err := domain.ParsePrincipalID("00000000-0000-4000-8000-000000000001")
		qt.Assert(t, err, qt.IsNil)
		s, err := newSourceScheduler(fakeWorkspaces{passes: &calls}, (*contract.Registry)(nil), owner,
			clock.Real{}, slog.New(slog.DiscardHandler))
		qt.Assert(t, err, qt.IsNil)
		wake := make(chan struct{}, 1)
		s.wake = wake
		stop := runSources(t.Context(), s)
		defer stop()
		synctest.Wait()
		qt.Assert(t, calls.Load(), qt.Equals, int32(2))
		wake <- struct{}{}
		synctest.Wait()
		qt.Assert(t, calls.Load(), qt.Equals, int32(2))
		qt.Assert(t, clock.Sleep(t.Context(), clock.Real{}, sourceMinWait), qt.IsNil)
		synctest.Wait()
		qt.Assert(t, calls.Load(), qt.Equals, int32(3))
		qt.Assert(t, clock.Sleep(t.Context(), clock.Real{}, sourcePoll/2), qt.IsNil)
		synctest.Wait()
		qt.Assert(t, calls.Load(), qt.Equals, int32(3))
	})
}

// The loop runs a pass each poll interval and ends at once when stopped
// or when its context ends.
func TestRunSourcesLoopStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		owner, err := domain.ParsePrincipalID("00000000-0000-4000-8000-000000000001")
		qt.Assert(t, err, qt.IsNil)
		s, err := newSourceScheduler(fakeWorkspaces{passes: &calls}, (*contract.Registry)(nil), owner, clock.Real{},
			slog.New(slog.DiscardHandler))
		qt.Assert(t, err, qt.IsNil)
		stop := runSources(t.Context(), s)
		qt.Assert(t, clock.Sleep(t.Context(), clock.Real{}, 3*sourcePoll+time.Second), qt.IsNil)
		synctest.Wait()
		// One list for the recovery, then one per pass: at 0, 1, 2 and 3 polls.
		qt.Check(t, calls.Load(), qt.Equals, int32(5))
		stop()

		ctx, cancel := context.WithCancel(t.Context())
		stop = runSources(ctx, s)
		cancel()
		synctest.Wait()
		stop()
	})
}

// scriptedCore is a command layer whose answers a test sets, for what a
// real store does not do on demand: endless due runs and failing calls.
// Acquisition is refused, so each run ends at once without a source.
type scriptedCore struct {
	processed     int
	processingErr error
	sourceCore
	due       int
	claims    int
	finished  application.RunState
	recovered int
	pruned    int
	prunes    int
	next      time.Time

	claimErr, finishErr, recoverErr, pruneErr, schedulesErr error
	onClaim                                                 func()
}

func (*scriptedCore) Workspaces(context.Context, application.Actor) ([]domain.WorkspaceID, error) {
	return make([]domain.WorkspaceID, 1), nil
}

func (s *scriptedCore) RecoverSourceRuns(context.Context, domain.PrincipalID, domain.WorkspaceID) (int, error) {
	return s.recovered, s.recoverErr
}

func (s *scriptedCore) ClaimSourceRun(
	context.Context, domain.PrincipalID, application.ClaimSourceRun,
) (application.SourceRunClaim, bool, error) {
	s.claims++
	if s.onClaim != nil {
		s.onClaim()
	}
	if s.claimErr != nil || s.claims > s.due {
		return application.SourceRunClaim{}, false, s.claimErr
	}
	return application.SourceRunClaim{}, true, nil
}

func (*scriptedCore) RouteAcquisition(
	context.Context, application.Actor, application.RouteAcquisition,
) (keyrouting.AcquisitionGrant, error) {
	return keyrouting.AcquisitionGrant{}, application.ErrForbidden
}

func (s *scriptedCore) FinishSourceRun(
	context.Context, domain.PrincipalID, application.FinishSourceRun,
) (application.SourceRun, error) {
	return application.SourceRun{State: s.finished}, s.finishErr
}

func (s *scriptedCore) PruneEvidence(context.Context, domain.PrincipalID, application.PruneEvidence) (int, error) {
	s.prunes++
	return s.pruned, s.pruneErr
}

func (s *scriptedCore) SourceSchedules(
	context.Context, domain.PrincipalID, domain.WorkspaceID,
) ([]application.SourceSchedule, error) {
	return []application.SourceSchedule{{Enabled: true, NextAt: s.next}}, s.schedulesErr
}

// scripted returns a scheduler over the core with its log.
func scripted(c *qt.C, core *scriptedCore) (*sourceScheduler, *manualClock, *bytes.Buffer) {
	c.Helper()
	clk := &manualClock{now: time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)}
	log, out := jsonLog()
	owner, err := domain.ParsePrincipalID("00000000-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	s, err := newSourceScheduler(core, (*contract.Registry)(nil), owner, clk, log)
	c.Assert(err, qt.IsNil)
	return s, clk, out
}

// TestSourcePassIsBounded: a pass ends after [maxRunsPerPass] runs, and
// the next one follows at once, however many are due.
func TestSourcePassIsBounded(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := &scriptedCore{due: maxRunsPerPass + 5, finished: application.RunStateSucceeded}
	s, _, log := scripted(c, core)
	c.Assert(s.pass(c.Context()), qt.Equals, sourceMinWait)
	c.Assert(core.claims, qt.Equals, maxRunsPerPass)
	c.Assert(log.String(), qt.Equals, "", qt.Commentf("a run that succeeds is not news"))

	core = &scriptedCore{due: maxRunsPerPass - 1, finished: application.RunStateSucceeded}
	s, clk, _ := scripted(c, core)
	core.next = clk.now.Add(20 * time.Second)
	c.Assert(s.pass(c.Context()), qt.Equals, 20*time.Second, qt.Commentf("nothing more is due before the next slot"))
	c.Assert(core.claims, qt.Equals, maxRunsPerPass)
	core.schedulesErr = errors.New("no schedules")
	c.Assert(s.pass(c.Context()), qt.Equals, sourcePoll)
}

// TestSourcePassReportsFailures: a failed run is a warning, and a failed
// command ends the pass with an error in the log, unless the core stops.
func TestSourcePassReportsFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	run := func(ctx context.Context, core *scriptedCore) string {
		s, _, log := scripted(c, core)
		s.pass(ctx)
		return log.String()
	}
	c.Check(run(c.Context(), &scriptedCore{due: 1, finished: application.RunStateFailed}), qt.Contains,
		`{"level":"WARN","msg":"finished a source run"`)
	broken := errors.New("the disk is full")
	for _, core := range []*scriptedCore{{claimErr: broken}, {due: 3, finishErr: broken}} {
		log := run(c.Context(), core)
		c.Check(log, qt.Contains, `"msg":"the source scheduler stopped a pass"`)
		c.Check(log, qt.Contains, "the disk is full")
		c.Check(core.claims, qt.Equals, 1)
	}
	ctx, cancel := context.WithCancel(c.Context())
	c.Check(run(ctx, &scriptedCore{claimErr: broken, onClaim: cancel}), qt.Equals, "", qt.Commentf("the core stops"))
}

func TestSourceRecoveryIsLogged(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, tc := range []struct {
		core scriptedCore
		want string
	}{
		{scriptedCore{}, ""},
		{scriptedCore{recovered: 2}, `"msg":"resumed source runs that an ended process left","runs":2`},
		{scriptedCore{recoverErr: errors.New("no store")}, `"msg":"could not recover the source runs"`},
	} {
		s, _, log := scripted(c, &tc.core)
		s.recover(c.Context())
		c.Check(log.String() == "", qt.Equals, tc.want == "", qt.Commentf("%s", log))
		c.Check(log.String(), qt.Contains, tc.want)
	}
}

// TestExpiredEvidenceIsClearedHourly: once at start, then again when an
// hour has passed or the clock was set back.
func TestExpiredEvidenceIsClearedHourly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := &scriptedCore{}
	s, clk, log := scripted(c, core)
	for _, step := range []struct {
		advance time.Duration
		prunes  int
	}{
		{0, 1}, {evidencePruneEvery - time.Second, 1}, {time.Second, 2}, {time.Minute, 2}, {-2 * time.Minute, 3},
	} {
		clk.advance(step.advance)
		s.pass(c.Context())
		c.Check(core.prunes, qt.Equals, step.prunes, qt.Commentf("after %v", step.advance))
	}
	c.Assert(log.String(), qt.Equals, "", qt.Commentf("nothing was cleared"))
	core.pruned = 4
	clk.advance(evidencePruneEvery)
	s.pass(c.Context())
	c.Assert(log.String(), qt.Contains, `"msg":"cleared the content of expired evidence","evidence":4`)
	log.Reset()
	core.pruneErr = errors.New("no store")
	clk.advance(evidencePruneEvery)
	s.pass(c.Context())
	c.Assert(log.String(), qt.Contains, `"msg":"could not clear expired evidence"`)
	c.Assert(log.String(), qt.Not(qt.Contains), `"msg":"cleared`)
}

func (s *scriptedCore) AdvanceEvidence(context.Context, domain.PrincipalID, domain.WorkspaceID) (int, error) {
	return s.processed, s.processingErr
}

func TestEvidenceProcessingSharesOnePassAndBacksOffOnFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	core := &scriptedCore{processed: 1}
	scheduler, _, log := scripted(c, core)
	c.Assert(scheduler.pass(c.Context()), qt.Equals, sourceMinWait)
	core.processingErr = errors.New("private error details")
	c.Assert(scheduler.pass(c.Context()), qt.Equals, sourcePoll)
	c.Assert(log.String(), qt.Contains, "could not process source changes")
	c.Assert(log.String(), qt.Not(qt.Contains), "private error details")
}
