package application_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// cmpRun compares the identifiers of source runs by value.
var cmpRun = cmpopts.EquateComparable(domain.SourceRunID{})

func every(d time.Duration) schedule.Schedule {
	return schedule.Schedule{Kind: schedule.KindInterval, Every: d}
}

func (e schedEnv) setAdaptive(
	expected domain.Revision, s schedule.Schedule, jitter time.Duration, bounds application.AdaptiveBounds,
) (application.SourceSchedule, error) {
	return e.svc.SetSourceSchedule(e.c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, ExpectedRevision: expected, Schedule: s,
		Capability: domain.CapabilityDelta, Jitter: jitter, Enabled: true, Adaptive: bounds,
	})
}

func (e schedEnv) setPriority(r application.CadenceReason) {
	e.store.mu.Lock()
	defer e.store.mu.Unlock()
	e.store.state.priority = r
}

func TestAdaptiveBoundsSurroundTheInterval(t *testing.T) {
	t.Parallel()
	bounds := func(low, high time.Duration) application.AdaptiveBounds {
		return application.AdaptiveBounds{Minimum: low, Maximum: high}
	}
	for name, tc := range map[string]struct {
		s      schedule.Schedule
		jitter time.Duration
		bounds application.AdaptiveBounds
		ok     bool
	}{
		"none":                     {hourly(), 0, bounds(0, 0), true},
		"around it":                {hourly(), 0, bounds(30*time.Minute, 2*time.Hour), true},
		"from it":                  {hourly(), 0, bounds(time.Hour, 2*time.Hour), true},
		"up to it":                 {hourly(), 0, bounds(30*time.Minute, time.Hour), true},
		"the widest":               {hourly(), 0, bounds(schedule.MinInterval, schedule.MaxInterval), true},
		"above it":                 {hourly(), 0, bounds(time.Hour+time.Second, 2*time.Hour), false},
		"below it":                 {hourly(), 0, bounds(30*time.Minute, time.Hour-time.Second), false},
		"one value":                {hourly(), 0, bounds(time.Hour, time.Hour), false},
		"too short":                {hourly(), 0, bounds(schedule.MinInterval-time.Second, 2*time.Hour), false},
		"too long":                 {hourly(), 0, bounds(time.Hour, schedule.MaxInterval+time.Second), false},
		"no whole second below":    {hourly(), 0, bounds(30*time.Minute+time.Millisecond, 2*time.Hour), false},
		"no whole second above":    {hourly(), 0, bounds(30*time.Minute, 2*time.Hour+time.Millisecond), false},
		"of a cron schedule":       {schedule.Schedule{Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "UTC"}, 0, bounds(1, 2), false},
		"half the shortest jitter": {hourly(), 15 * time.Minute, bounds(30*time.Minute, 2*time.Hour), true},
		"more jitter than that":    {hourly(), 15*time.Minute + time.Second, bounds(30*time.Minute, 2*time.Hour), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newSchedEnv(c)
			got, err := e.setAdaptive(0, tc.s, tc.jitter, tc.bounds)
			if !tc.ok {
				c.Assert(err, qt.ErrorIs, domain.ErrValidation)
				return
			}
			c.Assert(err, qt.IsNil)
			c.Assert(got.Cadence.AdaptiveBounds, qt.Equals, tc.bounds)
		})
	}
}

// TestCadenceFollowsWhatTheRunsFind: changes, a request and the tasks of a
// source bring the next scan to the shortest interval, and quiet scans
// double it up to the longest.
func TestCadenceFollowsWhatTheRunsFind(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	low, high := 10*time.Minute, 90*time.Minute
	_, err := e.setAdaptive(0, every(20*time.Minute), 0, application.AdaptiveBounds{Minimum: low, Maximum: high})
	c.Assert(err, qt.IsNil)
	step := func(o application.RunOutcome, want time.Duration, reason application.CadenceReason) {
		c.Helper()
		s := e.schedule()
		if s.NextAt.After(e.clock.Now()) {
			e.clock.set(s.NextAt)
		}
		run := e.mustClaim()
		e.mustFinish(run, o)
		s = e.schedule()
		c.Assert(s.Cadence.Interval, qt.Equals, want)
		c.Assert(s.Cadence.Reason, qt.Equals, reason)
		c.Assert(s.Cadence.Changed, qt.IsFalse)
		c.Assert(s.NextAt, qt.Equals, run.StartedAt.Add(want))
	}
	quiet := application.RunOutcome{Pages: 1}
	step(quiet, 40*time.Minute, application.CadenceIdle)
	step(quiet, 80*time.Minute, application.CadenceIdle)
	step(quiet, high, application.CadenceIdle)
	step(application.RunOutcome{Pages: 1, Holes: 1}, high, application.CadencePartial)
	step(application.RunOutcome{Pages: 1, Changes: 1}, low, application.CadenceChanged)
	step(quiet, 20*time.Minute, application.CadenceIdle)
	e.setPriority(application.CadenceDeadline)
	step(quiet, low, application.CadenceDeadline)
	e.setPriority("")
	step(quiet, 20*time.Minute, application.CadenceIdle)
	_, err = e.svc.RequestSourceRefresh(t.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
	c.Assert(err, qt.IsNil)
	step(quiet, low, application.CadenceRequested)
}

// TestCadenceKeepsChangesUntilTheScanEnds: what a scan found before it
// went on in another run, or before a run failed, still counts at its end.
func TestCadenceKeepsChangesUntilTheScanEnds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	bounds := application.AdaptiveBounds{Minimum: 10 * time.Minute, Maximum: 90 * time.Minute}
	_, err := e.setAdaptive(0, every(20*time.Minute), 0, bounds)
	c.Assert(err, qt.IsNil)
	e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1, Changes: 1, InFlight: true})
	held := e.schedule()
	c.Assert(held.Cadence.Changed, qt.IsTrue)
	c.Assert(held.Cadence.Interval, qt.Equals, 20*time.Minute)
	e.mustFinish(e.mustClaim(), application.RunOutcome{Failure: "unavailable"})
	c.Assert(e.schedule().Cadence.Changed, qt.IsTrue)
	e.clock.set(e.schedule().NextAt)
	run := e.mustClaim()
	e.mustFinish(run, application.RunOutcome{Pages: 1})
	c.Assert(e.schedule().Cadence.Reason, qt.Equals, application.CadenceChanged)
	c.Assert(e.schedule().Cadence.Interval, qt.Equals, bounds.Minimum)

	// A run of an earlier revision of the schedule says nothing of the
	// new one.
	e.clock.set(e.schedule().NextAt)
	run = e.mustClaim()
	same, err := e.setAdaptive(1, every(20*time.Minute), 0, bounds)
	c.Assert(err, qt.IsNil)
	c.Assert(same.Cadence.Interval, qt.Equals, bounds.Minimum, qt.Commentf("the policy is the same"))
	_, err = e.setAdaptive(2, every(30*time.Minute), 0, bounds)
	c.Assert(err, qt.IsNil)
	e.mustFinish(run, application.RunOutcome{Pages: 1, Changes: 1})
	c.Assert(e.schedule().Cadence.Interval, qt.Equals, 30*time.Minute)
	c.Assert(e.schedule().Cadence.Reason, qt.Equals, application.CadenceReason(""))
}

// TestAdaptiveJitterStaysInTheBounds: the jitter never puts a scan after
// the longest interval.
func TestAdaptiveJitterStaysInTheBounds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	bounds := application.AdaptiveBounds{Minimum: 20 * time.Minute, Maximum: 40 * time.Minute}
	_, err := e.setAdaptive(0, every(20*time.Minute), 10*time.Minute, bounds)
	c.Assert(err, qt.IsNil)
	first := e.mustClaim()
	e.mustFinish(first, application.RunOutcome{Pages: 1})
	s := e.schedule()
	c.Assert(s.Cadence.Interval, qt.Equals, bounds.Maximum)
	c.Assert(s.NextAt, qt.Equals, first.StartedAt.Add(bounds.Maximum), qt.Commentf("no room for a jitter"))
	e.clock.set(s.NextAt)
	second := e.mustClaim()
	e.mustFinish(second, application.RunOutcome{Pages: 1, Changes: 1})
	s = e.schedule()
	c.Assert(s.Cadence.Interval, qt.Equals, bounds.Minimum)
	jitter := s.NextAt.Sub(second.StartedAt) - bounds.Minimum
	c.Assert(jitter > 0 && jitter <= 10*time.Minute, qt.IsTrue, qt.Commentf("%v", jitter))
}

func TestSourceOverviewAndRuns(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	overview := func() application.SourceOverview {
		c.Helper()
		out, err := e.svc.ListSourceOverview(t.Context(), e.actor, e.ws)
		c.Assert(err, qt.IsNil)
		return out
	}
	c.Assert(overview().Connections, qt.HasLen, 1)
	c.Assert(overview().Scopes, qt.HasLen, 0)
	e.mustSet(0, hourly())
	runs := func(limit int) ([]application.SourceRun, error) {
		return e.svc.ListSourceRuns(t.Context(), e.actor, application.ListSourceRuns{
			Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, Limit: limit,
		})
	}
	for range application.KeptSourceRuns {
		e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1})
		e.clock.advance(time.Hour)
	}
	k := e.collect(e.conn, fake.Config{})
	k.put("a", "Task a", 1)
	k.ok(run{})
	got := overview()
	c.Assert(got.Scopes, qt.HasLen, 1)
	c.Assert(got.Scopes[0].Schedule.Resource, qt.Equals, sourceResource)
	c.Assert(got.Scopes[0].Progress, qt.Equals, k.position())
	c.Assert(got.Scopes[0].Progress.Cursor, qt.Not(qt.Equals), k.position().Cursor[:0])

	all, err := runs(application.KeptSourceRuns)
	c.Assert(err, qt.IsNil)
	c.Assert(all, qt.HasLen, application.KeptSourceRuns)
	c.Assert(all[0].StartedAt.After(all[1].StartedAt), qt.IsTrue)
	one, err := runs(1)
	c.Assert(err, qt.IsNil)
	c.Assert(one, qt.HasLen, 1)
	c.Assert(one[0].ID == all[0].ID, qt.IsTrue)
	most, err := runs(0)
	c.Assert(err, qt.IsNil)
	c.Assert(most, qt.HasLen, min(application.DefaultPageSize, application.KeptSourceRuns))
	for _, limit := range []int{-1, application.KeptSourceRuns + 1} {
		_, err = runs(limit)
		c.Check(err, qt.ErrorMatches, "limit: .*from 1 to .*")
	}
	missing, err := domain.SourceConnectionIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	for _, tc := range []struct {
		q    application.ListSourceRuns
		want error
	}{
		{application.ListSourceRuns{Connection: e.conn.ID(), Resource: sourceResource}, domain.ErrValidation},
		{application.ListSourceRuns{Workspace: e.ws, Resource: sourceResource}, domain.ErrValidation},
		{application.ListSourceRuns{Workspace: e.ws, Connection: missing, Resource: sourceResource}, application.ErrNotFound},
	} {
		_, err = e.svc.ListSourceRuns(t.Context(), e.actor, tc.q)
		c.Check(err, qt.ErrorIs, tc.want, qt.Commentf("%+v", tc.q))
	}
	stranger := application.Actor{Principal: e.principal()}
	_, err = e.svc.ListSourceRuns(t.Context(), stranger, application.ListSourceRuns{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource,
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListSourceOverview(t.Context(), stranger, e.ws)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListSourceOverview(t.Context(), e.actor, domain.WorkspaceID{})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestRunLeases(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	claim := func(lease time.Duration) (application.SourceRunClaim, bool, error) {
		return e.svc.ClaimSourceRun(t.Context(), e.actor.Principal, application.ClaimSourceRun{Workspace: e.ws, Lease: lease})
	}
	bad := []time.Duration{time.Second - 1, application.MaxRunLease() + 1}
	for _, lease := range bad {
		_, _, err := claim(lease)
		c.Check(err, qt.ErrorMatches, "lease: .*from 1s to .*")
	}
	got, ok, err := claim(application.MaxRunLease())
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsTrue)
	c.Assert(got.Run.LeaseUntil, qt.Equals, e.clock.Now().Add(application.MaxRunLease()))
	renew := func(lease time.Duration) (time.Time, error) {
		return e.svc.RenewSourceRun(t.Context(), e.actor.Principal, application.RenewSourceRun{
			Workspace: e.ws, Run: got.Run.ID, Generation: got.Run.Generation, Lease: lease,
		})
	}
	for _, lease := range bad {
		_, err = renew(lease)
		c.Check(err, qt.ErrorMatches, "lease: .*from 1s to .*")
	}
	until, err := renew(time.Second)
	c.Assert(err, qt.IsNil)
	c.Assert(until, qt.Equals, e.clock.Now().Add(time.Second))
	until, err = renew(0)
	c.Assert(err, qt.IsNil)
	c.Assert(until, qt.Equals, e.clock.Now().Add(application.DefaultRunLease()))
}

// TestStoredScheduleThatIsNotValid: neither a claim nor the end of a run
// guesses at a schedule that the store does not hold whole.
func TestStoredScheduleThatIsNotValid(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	run := e.mustClaim()
	e.store.mu.Lock()
	for key, s := range e.store.state.collection.schedules {
		s.Schedule.Every = 0
		e.store.state.collection.schedules[key] = s
	}
	e.store.mu.Unlock()
	_, err := e.finish(run, application.RunOutcome{Pages: 1})
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.ErrorMatches, `the stored schedule of "acme/web" is not valid: .*`)
	e.clock.advance(24 * time.Hour)
	_, _, err = e.svc.ClaimSourceRun(t.Context(), e.actor.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.ErrorMatches, `the stored schedule of "acme/web" is not valid: .*`)
}

func TestStoredSchedulesAndRunsAreChecked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	held := e.mustSet(0, hourly())
	c.Assert(held.Check(), qt.IsNil)
	for name, tc := range map[string]struct {
		edit func(*application.SourceSchedule)
		want string
	}{
		"revision":   {func(s *application.SourceSchedule) { s.Revision = 0 }, ".*a revision of 1 or more.*"},
		"kind":       {func(s *application.SourceSchedule) { s.Schedule.Kind = "daily" }, `.*unknown schedule kind "daily".*`},
		"capability": {func(s *application.SourceSchedule) { s.Capability = "write" }, `.*unknown acquisition capability "write".*`},
		"reason":     {func(s *application.SourceSchedule) { s.Reason = "mood" }, `.*unknown refresh reason "mood".*`},
		"an interval without bounds": {
			func(s *application.SourceSchedule) { s.Cadence.Interval = time.Hour }, ".*the adaptive interval and accumulated changes.*",
		},
		"changes without an interval": {
			func(s *application.SourceSchedule) { s.Cadence.Changed = true }, ".*the adaptive interval and accumulated changes.*",
		},
		"a cadence reason without an interval": {
			func(s *application.SourceSchedule) { s.Cadence.Reason = application.CadenceIdle }, ".*the cadence reason must explain.*",
		},
	} {
		s := held
		tc.edit(&s)
		c.Check(s.Check(), qt.ErrorMatches, tc.want, qt.Commentf("%s", name))
	}
	adaptive, err := e.setAdaptive(1, every(20*time.Minute), 0, application.AdaptiveBounds{Minimum: 10 * time.Minute, Maximum: time.Hour})
	c.Assert(err, qt.IsNil)
	c.Assert(adaptive.Cadence.Interval, qt.Equals, 20*time.Minute)
	pending := application.Occurrence{Revision: 2, Slot: "2026-03-01T12:00:00Z"}
	for name, tc := range map[string]struct {
		edit func(*application.SourceSchedule)
		ok   bool
	}{
		"the shortest":       {func(s *application.SourceSchedule) { s.Cadence.Interval = 10 * time.Minute }, true},
		"the longest":        {func(s *application.SourceSchedule) { s.Cadence.Interval = time.Hour }, true},
		"below the shortest": {func(s *application.SourceSchedule) { s.Cadence.Interval = 10*time.Minute - time.Second }, false},
		"above the longest":  {func(s *application.SourceSchedule) { s.Cadence.Interval = time.Hour + time.Second }, false},
		"no whole second":    {func(s *application.SourceSchedule) { s.Cadence.Interval += time.Millisecond }, false},
		"a known reason":     {func(s *application.SourceSchedule) { s.Cadence.Reason = application.CadencePinned }, true},
		"an unknown reason":  {func(s *application.SourceSchedule) { s.Cadence.Reason = "mood" }, false},
		"changes of no run":  {func(s *application.SourceSchedule) { s.Cadence.Changed = true }, false},
		"changes of a pending": {func(s *application.SourceSchedule) {
			s.Cadence.Changed, s.Pending, s.Attempts = true, pending, 1
		}, true},
	} {
		s := adaptive
		tc.edit(&s)
		c.Check(s.Check() == nil, qt.Equals, tc.ok, qt.Commentf("%s: %v", name, s.Check()))
	}

	ran := e.mustClaim()
	c.Assert(ran.Check(), qt.IsNil)
	for name, tc := range map[string]struct {
		edit func(*application.SourceRun)
		want string
	}{
		"resource": {func(r *application.SourceRun) { r.Resource = "" }, ".*its ID, workspace, connection and resource.*"},
		"attempt":  {func(r *application.SourceRun) { r.Attempt = 0 }, ".*an occurrence, an attempt and a generation.*"},
		"trigger":  {func(r *application.SourceRun) { r.Trigger = "mood" }, `.*unknown run trigger "mood".*`},
		"coverage": {func(r *application.SourceRun) { r.Coverage = "most" }, `(?s).*unknown coverage "most".*`},
		"pages":    {func(r *application.SourceRun) { r.Pages = -1 }, ".*the counts of a run are not negative.*"},
		"state":    {func(r *application.SourceRun) { r.State = "lost" }, `.*unknown run state "lost".*`},
		"finish":   {func(r *application.SourceRun) { r.FinishedAt = r.StartedAt }, ".*a running run has no outcome.*"},
	} {
		r := ran
		tc.edit(&r)
		c.Check(r.Check(), qt.ErrorMatches, tc.want, qt.Commentf("%s", name))
	}
}

func TestReplayedScheduleResults(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	settings := application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, Schedule: hourly(), Capability: domain.CapabilityDelta,
		Jitter: 5 * time.Minute, Enabled: true,
		Adaptive: application.AdaptiveBounds{Minimum: 30 * time.Minute, Maximum: 2 * time.Hour},
	}
	cmd := application.ScheduleSource{SetSourceSchedule: settings, Key: e.key()}
	replay := func() (application.MutationResult, error) { return e.svc.ScheduleSource(t.Context(), e.actor, cmd) }
	first, err := replay()
	c.Assert(err, qt.IsNil)
	again, err := replay()
	c.Assert(err, qt.IsNil)
	c.Assert(again.Entity, qt.CmpEquals(cmpDomain, cmpRun), first.Entity)
	for name, edit := range map[string]func(map[string]any){
		"an unknown member": func(m map[string]any) { m["mood"] = 1 },
		"no connection":     func(m map[string]any) { m["connection_id"] = "none" },
		"no revision":       func(m map[string]any) { m["revision"] = 0 },
	} {
		saved := e.store.snapshot()
		e.corruptReceipt(application.CommandSetSourceSchedule, edit)
		_, err = replay()
		c.Check(err, qt.ErrorIs, domain.ErrCorruptRecord, qt.Commentf("%s", name))
		c.Check(err, qt.ErrorMatches, "decode the receipt result: .*", qt.Commentf("%s", name))
		e.store.mu.Lock()
		e.store.state = saved
		e.store.mu.Unlock()
	}
	unknown := cmd
	unknown.Key, unknown.Connection = e.key(), domain.SourceConnectionID{}
	_, err = e.svc.ScheduleSource(t.Context(), e.actor, unknown)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.RefreshSource(t.Context(), e.actor, application.RefreshSource{Workspace: e.ws, Key: e.key(), Resource: sourceResource})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.RefreshSource(t.Context(), e.actor, application.RefreshSource{Workspace: e.ws, Connection: e.conn.ID()})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}
