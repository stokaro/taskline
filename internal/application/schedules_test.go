package application_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// set moves the clock to t, back or forward.
func (c *stepClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
	c.fire()
}

// schedEnv is a workspace with a source connection whose resource the
// tests schedule, on a held clock.
type schedEnv struct {
	*env
	conn domain.SourceConnection
}

func newSchedEnv(c *qt.C) schedEnv {
	e := newEnv(c)
	conn := e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI)
	e.clock.hold(true)
	e.clock.set(time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC))
	return schedEnv{env: e, conn: conn}
}

func (e schedEnv) set(
	expected domain.Revision, s schedule.Schedule, jitter time.Duration, enabled bool,
) (application.SourceSchedule, error) {
	return e.svc.SetSourceSchedule(e.c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, ExpectedRevision: expected, Schedule: s,
		Capability: domain.CapabilityDelta, Jitter: jitter, Enabled: enabled,
	})
}

func (e schedEnv) mustSet(expected domain.Revision, s schedule.Schedule) application.SourceSchedule {
	e.c.Helper()
	out, err := e.set(expected, s, 0, true)
	e.c.Assert(err, qt.IsNil)
	return out
}

func (e schedEnv) claim(lease time.Duration) (application.SourceRunClaim, bool) {
	e.c.Helper()
	out, ok, err := e.svc.ClaimSourceRun(e.c.Context(), e.actor.Principal, application.ClaimSourceRun{Workspace: e.ws, Lease: lease})
	e.c.Assert(err, qt.IsNil)
	return out, ok
}

func (e schedEnv) mustClaim() application.SourceRun {
	e.c.Helper()
	out, ok := e.claim(0)
	e.c.Assert(ok, qt.IsTrue, qt.Commentf("no run is due at %v", e.clock.Now()))
	return out.Run
}

func (e schedEnv) finish(r application.SourceRun, o application.RunOutcome) (application.SourceRun, error) {
	return e.svc.FinishSourceRun(e.c.Context(), e.actor.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: r.ID, Generation: r.Generation, Outcome: o,
	})
}

func (e schedEnv) mustFinish(r application.SourceRun, o application.RunOutcome) application.SourceRun {
	e.c.Helper()
	out, err := e.finish(r, o)
	e.c.Assert(err, qt.IsNil)
	return out
}

func (e schedEnv) schedule() application.SourceSchedule {
	e.c.Helper()
	all, err := e.svc.SourceSchedules(e.c.Context(), e.actor.Principal, e.ws)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(all, qt.HasLen, 1)
	return all[0]
}

func hourly() schedule.Schedule {
	return schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}
}

func TestSourceScheduleCommandReplaysWithTheSameEntityID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	settings := application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource,
		Schedule: hourly(), Capability: domain.CapabilityDelta, Enabled: true,
	}
	cmd := application.ScheduleSource{SetSourceSchedule: settings, Key: e.key()}
	first, err := e.svc.ScheduleSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(first.Affected, qt.HasLen, 1)
	c.Assert(first.Affected[0].Kind, qt.Equals, application.KindSourceSchedule)
	_, err = uuid.Parse(first.Affected[0].ID)
	c.Assert(err, qt.IsNil)
	c.Assert(first.Affected[0].ID, qt.Not(qt.Equals), application.SourceScheduleID(e.conn.ID(), sourceResource+"/other"))

	replay, err := e.svc.ScheduleSource(c.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(replay.Affected, qt.DeepEquals, first.Affected)
	c.Assert(replay.Entity, qt.Equals, first.Entity)
}

// A new interval schedule is due at once; its run holds the scope, so no
// second run starts; after it, the next slot is one interval on, and an
// outage makes one catch-up that stands for the missed slots.
func TestIntervalScheduleRunsAndCatchesUp(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	start := e.clock.Now()
	s := e.mustSet(0, hourly())
	c.Assert(s.Revision, qt.Equals, domain.Revision(1))
	c.Assert(s.Schedule.Zone, qt.Equals, "UTC")
	c.Assert(s.NextAt, qt.Equals, start)

	first := e.mustClaim()
	c.Assert(first.Trigger, qt.Equals, application.RunScheduled)
	c.Assert(first.Occurrence, qt.Equals, application.Occurrence{Revision: 1, Slot: start.Format(time.RFC3339)})
	c.Assert(first.Attempt, qt.Equals, 1)
	_, again := e.claim(0)
	c.Assert(again, qt.IsFalse, qt.Commentf("a second run of a scope that has one"))

	done := e.mustFinish(first, application.RunOutcome{Pages: 2, Changes: 3})
	c.Assert(done.State, qt.Equals, application.RunStateSucceeded)
	c.Assert(done.Coverage, qt.Equals, application.CoverageComplete)
	s = e.schedule()
	c.Assert(s.NextAt, qt.Equals, start.Add(time.Hour))
	c.Assert(s.Reason, qt.Equals, application.RefreshScheduled)
	c.Assert(s.LastCompleteAt, qt.Equals, start)
	c.Assert(s.Pending.IsZero(), qt.IsTrue)

	e.clock.advance(59 * time.Minute)
	_, early := e.claim(0)
	c.Assert(early, qt.IsFalse)

	// Five hours and a half after the first slot: one catch-up for the
	// slots at +1h to +5h, named by the latest.
	e.clock.set(start.Add(5*time.Hour + 30*time.Minute))
	up := e.mustClaim()
	c.Assert(up.Trigger, qt.Equals, application.RunCatchUp)
	c.Assert(up.Missed, qt.Equals, 4)
	c.Assert(up.Occurrence.Slot, qt.Equals, start.Add(5*time.Hour).Format(time.RFC3339))
	e.mustFinish(up, application.RunOutcome{})
	c.Assert(e.schedule().NextAt, qt.Equals, start.Add(6*time.Hour))
}

// A cron schedule keeps its zone across a DST change: a local time in the
// spring gap runs once at the first instant after it, a local time that
// occurs twice in autumn runs once at its first occurrence, and each
// occurrence is named by its intended local slot.
func TestCronScheduleFollowsTheZone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.clock.set(time.Date(2026, time.March, 28, 12, 0, 0, 0, time.UTC))
	daily := schedule.Schedule{Kind: schedule.KindCron, Cron: "30 2 * * *", Zone: "Europe/Berlin"}
	s := e.mustSet(0, daily)
	// The gap of 2026-03-29 in Berlin runs from 02:00 to 03:00 local, 01:00 UTC.
	gap := time.Date(2026, time.March, 29, 1, 0, 0, 0, time.UTC)
	c.Assert(s.NextAt, qt.Equals, gap)
	_, early := e.claim(0)
	c.Assert(early, qt.IsFalse, qt.Commentf("a new cron schedule waits for its first slot"))

	e.clock.set(gap)
	r := e.mustClaim()
	c.Assert(r.Occurrence.Slot, qt.Equals, "2026-03-29T02:30")
	e.mustFinish(r, application.RunOutcome{})

	// 02:30 on 2026-10-25 occurs twice; the first is at 00:30 UTC.
	e.clock.set(time.Date(2026, time.October, 25, 0, 30, 0, 0, time.UTC))
	r = e.mustClaim()
	c.Assert(r.Occurrence.Slot, qt.Equals, "2026-10-25T02:30")
	c.Assert(r.Trigger, qt.Equals, application.RunCatchUp)
	e.mustFinish(r, application.RunOutcome{})
	e.clock.set(time.Date(2026, time.October, 25, 1, 30, 0, 0, time.UTC))
	_, twice := e.claim(0)
	c.Assert(twice, qt.IsFalse, qt.Commentf("the repeated local time ran again"))
	c.Assert(e.schedule().NextAt, qt.Equals, time.Date(2026, time.October, 26, 1, 30, 0, 0, time.UTC))
}

// A clock set back replays no occurrence that ran, and a clock set
// forward again makes one catch-up.
func TestClockRollbackReplaysNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	start := e.clock.Now()
	e.mustSet(0, hourly())
	e.mustFinish(e.mustClaim(), application.RunOutcome{})
	e.clock.set(start.Add(time.Hour))
	ran := e.mustClaim()
	e.mustFinish(ran, application.RunOutcome{})

	e.clock.set(start.Add(-3 * time.Hour))
	_, back := e.claim(0)
	c.Assert(back, qt.IsFalse, qt.Commentf("a clock set back made a slot due"))
	e.clock.set(start.Add(4 * time.Hour))
	up := e.mustClaim()
	c.Assert(up.Occurrence.Slot, qt.Not(qt.Equals), ran.Occurrence.Slot)
	c.Assert(up.Occurrence.Slot, qt.Equals, start.Add(4*time.Hour).Format(time.RFC3339))
	c.Assert(up.Missed, qt.Equals, 2)
}

// A run whose lease ended is fenced: the next claim takes its occurrence
// again under a new generation, and the late finish is refused.
func TestExpiredLeaseFencesTheRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	late, ok := e.claim(time.Minute)
	c.Assert(ok, qt.IsTrue)
	e.clock.advance(30 * time.Second)
	_, held := e.claim(0)
	c.Assert(held, qt.IsFalse)

	e.clock.advance(time.Minute)
	next := e.mustClaim()
	c.Assert(next.Trigger, qt.Equals, application.RunContinue)
	c.Assert(next.Occurrence, qt.Equals, late.Run.Occurrence)
	c.Assert(next.Attempt, qt.Equals, 2)
	c.Assert(next.Generation, qt.Equals, late.Run.Generation+1)

	_, err := e.finish(late.Run, application.RunOutcome{})
	c.Assert(err, qt.ErrorIs, application.ErrRunFenced)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	runs, err := e.svc.SourceRuns(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource, 10)
	c.Assert(err, qt.IsNil)
	c.Assert(runs, qt.HasLen, 2)
	c.Assert(runs[1].ID, qt.Equals, late.Run.ID)
	c.Assert(runs[1].State, qt.Equals, application.RunStateFenced)
	e.mustFinish(next, application.RunOutcome{})
}

// A refresh asked for while a run is active sets one trailing dirty flag,
// which one more run serves after it, however often it was asked.
func TestRefreshDuringARunCoalesces(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	r := e.mustClaim()
	for range 3 {
		s, err := e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
		c.Assert(err, qt.IsNil)
		c.Assert(s.Dirty, qt.IsTrue)
		c.Assert(s.Run, qt.Equals, r.ID)
	}
	_, second := e.claim(0)
	c.Assert(second, qt.IsFalse)
	e.mustFinish(r, application.RunOutcome{})
	s := e.schedule()
	c.Assert(s.Reason, qt.Equals, application.RefreshRequested)
	c.Assert(s.NextAt, qt.Equals, e.clock.Now())
	trailing := e.mustClaim()
	c.Assert(trailing.Trigger, qt.Equals, application.RunRequested)
	c.Assert(e.schedule().Dirty, qt.IsFalse)
	e.mustFinish(trailing, application.RunOutcome{})
	_, more := e.claim(0)
	c.Assert(more, qt.IsFalse, qt.Commentf("the dirty flag ran more than once"))
}

// A continuation may read only the remaining pages of an old snapshot.
// Requests made since it started need one new scan after the final page.
func TestRefreshWaitsForTheWholeOccurrence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	first := e.mustClaim()
	for range 3 {
		_, err := e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
		c.Assert(err, qt.IsNil)
	}
	e.mustFinish(first, application.RunOutcome{Pages: 1, InFlight: true})
	next := e.mustClaim()
	c.Assert(next.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(next.Trigger, qt.Equals, application.RunContinue)
	c.Assert(e.schedule().Dirty, qt.IsTrue)

	failed := e.mustFinish(next, application.RunOutcome{Failure: "rate_limited", RetryAfter: time.Minute})
	_, early := e.claim(0)
	c.Assert(early, qt.IsFalse)
	e.clock.set(failed.RetryAt)
	retry := e.mustClaim()
	c.Assert(retry.Trigger, qt.Equals, application.RunRetry)
	c.Assert(retry.Occurrence, qt.Equals, first.Occurrence)
	e.mustFinish(retry, application.RunOutcome{Pages: 1})
	c.Assert(e.schedule().Reason, qt.Equals, application.RefreshRequested)
	fresh := e.mustClaim()
	c.Assert(fresh.Occurrence, qt.Not(qt.Equals), first.Occurrence)
	c.Assert(fresh.Trigger, qt.Equals, application.RunRequested)
	c.Assert(e.schedule().Dirty, qt.IsFalse)
	e.mustFinish(fresh, application.RunOutcome{Pages: 1})
	_, extra := e.claim(0)
	c.Assert(extra, qt.IsFalse)
}

func TestTwoManualRefreshesAtTheSameInstantAreDistinct(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1})
	request := func() {
		c.Helper()
		_, err := e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
		c.Assert(err, qt.IsNil)
	}
	request()
	first := e.mustClaim()
	request()
	e.mustFinish(first, application.RunOutcome{Pages: 1})
	second := e.mustClaim()
	c.Assert(second.StartedAt, qt.Equals, first.StartedAt)
	c.Assert(second.Occurrence, qt.Not(qt.Equals), first.Occurrence)
	failed := e.mustFinish(second, application.RunOutcome{Failure: "transient"})
	e.clock.set(failed.RetryAt)
	c.Assert(e.mustClaim().Occurrence, qt.Equals, second.Occurrence)
}

func TestCatchUpAlsoServesAQueuedRefresh(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	first := e.mustClaim()
	failed := e.mustFinish(first, application.RunOutcome{Failure: "rate_limited", RetryAfter: 3 * time.Hour})
	_, err := e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
	c.Assert(err, qt.IsNil)
	e.clock.set(failed.RetryAt)
	retry := e.mustClaim()
	c.Assert(retry.Trigger, qt.Equals, application.RunRetry)
	c.Assert(e.schedule().Dirty, qt.IsTrue)
	e.mustFinish(retry, application.RunOutcome{Pages: 1})
	fresh := e.mustClaim()
	c.Assert(fresh.Trigger, qt.Equals, application.RunCatchUp)
	c.Assert(e.schedule().Dirty, qt.IsFalse)
	e.mustFinish(fresh, application.RunOutcome{Pages: 1})
	_, extra := e.claim(0)
	c.Assert(extra, qt.IsFalse)
}

// A failed run keeps its occurrence and backs off; a refresh asked for in
// the backoff does not cut it short; the retry is the same occurrence,
// and a source's wait is honored.
func TestFailedRunBacksOffAndRetries(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	r := e.mustClaim()
	failed := e.mustFinish(r, application.RunOutcome{Failure: "rate_limited", RetryAfter: 2 * time.Hour})
	c.Assert(failed.State, qt.Equals, application.RunStateFailed)
	c.Assert(failed.Coverage, qt.Equals, application.CoverageUnknown)
	c.Assert(failed.RetryAt.Sub(failed.FinishedAt) >= 2*time.Hour, qt.IsTrue)
	s := e.schedule()
	c.Assert(s.Reason, qt.Equals, application.RefreshBackoff)
	c.Assert(s.Failures, qt.Equals, 1)

	s, err := e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
	c.Assert(err, qt.IsNil)
	c.Assert(s.NextAt, qt.Equals, failed.RetryAt, qt.Commentf("a refresh cut the backoff short"))
	e.clock.advance(time.Hour)
	_, early := e.claim(0)
	c.Assert(early, qt.IsFalse)

	e.clock.set(failed.RetryAt)
	retry := e.mustClaim()
	c.Assert(retry.Trigger, qt.Equals, application.RunRetry)
	c.Assert(retry.Occurrence, qt.Equals, r.Occurrence)
	c.Assert(retry.Attempt, qt.Equals, 2)
	blocked := e.mustFinish(retry, application.RunOutcome{Pages: 1, Failure: "access_denied", Blocked: true})
	c.Assert(blocked.Coverage, qt.Equals, application.CoverageBlocked)
	c.Assert(e.schedule().Failures, qt.Equals, 2)
	c.Assert(blocked.RetryAt.Sub(blocked.FinishedAt) >= 2*time.Minute, qt.IsTrue, qt.Commentf("the backoff did not grow"))
}

// Coverage is honest: a scan left in flight is partial and continues at
// once, a selective search is never complete.
func TestRunCoverage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	r := e.mustClaim()
	inFlight := e.mustFinish(r, application.RunOutcome{Pages: 64, InFlight: true})
	c.Assert(inFlight.Coverage, qt.Equals, application.CoveragePartial)
	s := e.schedule()
	c.Assert(s.Reason, qt.Equals, application.RefreshContinuing)
	c.Assert(s.LastCompleteAt.IsZero(), qt.IsTrue)
	cont := e.mustClaim()
	c.Assert(cont.Trigger, qt.Equals, application.RunContinue)
	c.Assert(cont.Occurrence, qt.Equals, r.Occurrence)
	holes := e.mustFinish(cont, application.RunOutcome{Pages: 3, Holes: 1})
	c.Assert(holes.Coverage, qt.Equals, application.CoveragePartial)

	_, err := e.svc.SetSourceSchedule(c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, ExpectedRevision: 1, Schedule: hourly(),
		Capability: domain.CapabilitySearch, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
	c.Assert(err, qt.IsNil)
	search := e.mustFinish(e.mustClaim(), application.RunOutcome{Pages: 1})
	c.Assert(search.Coverage, qt.Equals, application.CoveragePartial)
}

// Disabling a schedule fences its run in flight and makes it never due; a
// stale revision is refused; and a changed schedule never replays a slot
// already taken.
func TestChangingTheSchedule(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	r := e.mustClaim()
	_, err := e.set(0, hourly(), 0, true)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	s, err := e.set(1, hourly(), 0, false)
	c.Assert(err, qt.IsNil)
	c.Assert(s.Revision, qt.Equals, domain.Revision(2))
	c.Assert(s.Reason, qt.Equals, application.RefreshPaused)
	c.Assert(s.Run.IsZero(), qt.IsTrue)
	c.Assert(s.Generation, qt.Equals, r.Generation+1, qt.Commentf("a fenced run's generation comes back to no other run"))
	_, err = e.finish(r, application.RunOutcome{})
	c.Assert(err, qt.ErrorIs, application.ErrRunFenced)
	e.clock.advance(48 * time.Hour)
	_, paused := e.claim(0)
	c.Assert(paused, qt.IsFalse)
	_, err = e.svc.RequestSourceRefresh(c.Context(), e.actor.Principal, e.ws, e.conn.ID(), sourceResource)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)

	// Enabled again, the pending occurrence goes on, under the revision it took.
	s = e.mustSet(2, schedule.Schedule{Kind: schedule.KindInterval, Every: 2 * time.Hour})
	c.Assert(s.Reason, qt.Equals, application.RefreshContinuing)
	cont := e.mustClaim()
	c.Assert(cont.Occurrence, qt.Equals, r.Occurrence)
	e.mustFinish(cont, application.RunOutcome{})
	up := e.mustClaim()
	c.Assert(up.Occurrence.Revision, qt.Equals, domain.Revision(3))
	c.Assert(up.Trigger, qt.Equals, application.RunCatchUp)
}

func TestSetSourceScheduleRefusesInvalidSchedules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	for name, tc := range map[string]struct {
		s      schedule.Schedule
		jitter time.Duration
	}{
		"cron without a zone":        {s: schedule.Schedule{Kind: schedule.KindCron, Cron: "0 9 * * *"}},
		"cron in an unknown zone":    {s: schedule.Schedule{Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "Mars/Olympus"}},
		"six cron fields":            {s: schedule.Schedule{Kind: schedule.KindCron, Cron: "0 0 9 * * *", Zone: "UTC"}},
		"interval too short":         {s: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Second}},
		"jitter over half the cycle": {s: hourly(), jitter: 31 * time.Minute},
		"jitter over its bound": {
			s: schedule.Schedule{Kind: schedule.KindCron, Cron: "0 9 * * *", Zone: "UTC"}, jitter: 2 * time.Hour,
		},
	} {
		c.Run(name, func(c *qt.C) {
			_, err := e.set(0, tc.s, tc.jitter, true)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		})
	}
	_, err := e.svc.SetSourceSchedule(c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: "acme/other", Schedule: hourly(), Capability: domain.CapabilityDelta,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("a resource the connection does not select"))
	_, err = e.svc.SetSourceSchedule(c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, Schedule: hourly(), Capability: "write",
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// Jitter moves each slot by a delay that is stable for the scope, so a
// restart or a second claim never moves it.
func TestJitterIsStable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	start := e.clock.Now()
	_, err := e.set(0, hourly(), 20*time.Minute, true)
	c.Assert(err, qt.IsNil)
	e.mustFinish(e.mustClaim(), application.RunOutcome{})
	next := e.schedule().NextAt
	c.Assert(next.Before(start.Add(time.Hour)), qt.IsFalse)
	c.Assert(next.Before(start.Add(80*time.Minute)), qt.IsTrue)
	c.Assert(next.Sub(start.Add(time.Hour))%time.Second, qt.Equals, time.Duration(0))
	e.clock.set(next.Add(-time.Second))
	_, early := e.claim(0)
	c.Assert(early, qt.IsFalse)
	c.Assert(e.schedule().NextAt, qt.Equals, next)
}

// A restart in the middle of a scan resumes it: the run of the process
// that ended is fenced at start, its occurrence is taken again at once,
// and the collector goes on from the committed position, so every object
// is read once and the scope ends complete.
func TestRestartResumesPendingProgress(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i := range 5 {
		k.put("o"+strconv.Itoa(i), "Task "+strconv.Itoa(i), 1)
	}
	_, err := e.svc.SetSourceSchedule(c.Context(), e.actor.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource, Schedule: hourly(),
		Capability: k.access.Capability, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	claim := func() application.SourceRun {
		out, ok, cerr := e.svc.ClaimSourceRun(c.Context(), e.actor.Principal, application.ClaimSourceRun{Workspace: e.ws})
		c.Assert(cerr, qt.IsNil)
		c.Assert(ok, qt.IsTrue)
		return out.Run
	}
	first := claim()
	k.maxPages = 1
	part := k.scan(run{})
	c.Assert(part.err, qt.IsNil)
	c.Assert(part.inFlight, qt.IsTrue)
	// The process ends here, without finishing the run.

	n, err := e.svc.RecoverSourceRuns(c.Context(), e.actor.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	resumed := claim()
	c.Assert(resumed.Trigger, qt.Equals, application.RunContinue)
	c.Assert(resumed.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(resumed.Generation, qt.Equals, first.Generation+2, qt.Commentf("the recovery and the claim each start a generation"))
	k.maxPages = 0
	rest := k.scan(run{})
	c.Assert(rest.err, qt.IsNil)
	c.Assert(len(part.changes)+len(rest.changes), qt.Equals, 5, qt.Commentf("an object was read twice or not at all"))
	done, err := e.svc.FinishSourceRun(c.Context(), e.actor.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: resumed.ID, Generation: resumed.Generation,
		Outcome: application.RunOutcome{Pages: len(rest.pages), Changes: len(rest.changes)},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(done.Coverage, qt.Equals, application.CoverageComplete)
	_, err = e.svc.FinishSourceRun(c.Context(), e.actor.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: first.ID, Generation: first.Generation,
	})
	c.Assert(errors.Is(err, application.ErrRunFenced), qt.IsTrue)
}

// Renewing the lease after each page keeps a long scan: a claim after the
// first lease ended finds the scope held. A fenced run's renewal is
// refused.
func TestRenewKeepsALongRun(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	long, ok := e.claim(time.Minute)
	c.Assert(ok, qt.IsTrue)
	renew := func(r application.SourceRun) (time.Time, error) {
		return e.svc.RenewSourceRun(c.Context(), e.actor.Principal, application.RenewSourceRun{
			Workspace: e.ws, Run: r.ID, Generation: r.Generation, Lease: time.Minute,
		})
	}
	e.clock.advance(50 * time.Second)
	until, err := renew(long.Run)
	c.Assert(err, qt.IsNil)
	c.Assert(until, qt.Equals, e.clock.Now().Add(time.Minute))
	e.clock.advance(30 * time.Second)
	_, taken := e.claim(0)
	c.Assert(taken, qt.IsFalse, qt.Commentf("a renewed run was fenced"))
	c.Assert(e.schedule().LeaseUntil, qt.Equals, until)

	e.clock.advance(2 * time.Minute)
	next := e.mustClaim()
	_, err = renew(long.Run)
	c.Assert(err, qt.ErrorIs, application.ErrRunFenced)
	_, err = renew(next)
	c.Assert(err, qt.IsNil)
}

// The collector runs a job's renewal after each committed page, and a
// failed renewal stops the scan before the next page.
func TestCollectorRenewsAfterEachPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collect(e.addSource(e.createOrg("Acme").ID(), domain.EngineAPI), fake.Config{})
	for i := range 5 {
		k.put("o"+strconv.Itoa(i), "Task "+strconv.Itoa(i), 1)
	}
	col, err := collector.New(collector.Config{
		Core: e.svc, Adapters: k.adapters(), Owner: e.actor, Clock: fixedClock(minute(10)), PageLimit: 2,
	})
	c.Assert(err, qt.IsNil)
	fenced := errors.New("fenced")
	renewals := 0
	res, err := col.Scan(c.Context(), collector.Job{
		Workspace: e.ws, Connection: k.conn.ID(), Resource: sourceResource, Capability: k.access.Capability,
		Renew: func(context.Context) error {
			renewals++
			if renewals == 2 {
				return fenced
			}
			return nil
		},
	})
	c.Assert(err, qt.ErrorIs, fenced)
	c.Assert(renewals, qt.Equals, 2)
	c.Assert(res.Pages, qt.HasLen, 2)
	c.Assert(k.position().Scanning, qt.IsTrue)
}
