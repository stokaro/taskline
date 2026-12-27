package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (e *collectionEnv) setSchedule(
	c *qt.C, expected domain.Revision, s schedule.Schedule, jitter time.Duration,
) application.SourceSchedule {
	c.Helper()
	out, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, ExpectedRevision: expected, Schedule: s,
		Capability: e.access.Capability, Jitter: jitter, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	return out
}

func (e *collectionEnv) claimRun(c *qt.C) application.SourceRun {
	c.Helper()
	out, ok, err := e.svc.ClaimSourceRun(bounded(c), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsTrue)
	return out.Run
}

func (e *collectionEnv) schedules(c *qt.C) []application.SourceSchedule {
	c.Helper()
	all, err := e.svc.SourceSchedules(bounded(c), e.owner.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	return all
}

func (e *collectionEnv) runs(c *qt.C, limit int) []application.SourceRun {
	c.Helper()
	runs, err := e.svc.SourceRuns(bounded(c), e.owner.Principal, e.ws, e.conn.ID(), e.resource, limit)
	c.Assert(err, qt.IsNil)
	return runs
}

// A schedule and its runs survive a restart of the store as they were: the
// run of the process that ended is fenced at start, its occurrence runs
// again, and a failure backs off.
func TestSchedulesSurviveARestart(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	cron := schedule.Schedule{Kind: schedule.KindCron, Cron: "*/15 9-17 * * 1-5", Zone: "America/New_York"}
	e.setSchedule(c, 0, cron, 5*time.Minute)
	set := e.schedules(c)
	c.Assert(set, qt.HasLen, 1)
	c.Assert(set[0].Schedule, qt.Equals, cron)
	c.Assert(set[0].Jitter, qt.Equals, 5*time.Minute)
	c.Assert(set[0].Reason, qt.Equals, application.RefreshScheduled)

	// An hourly interval instead is due at once.
	e.setSchedule(c, 1, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour, Zone: "Europe/Paris"}, 0)
	first := e.claimRun(c)
	_, err := e.svc.RequestSourceRefresh(bounded(c), e.owner.Principal, e.ws, e.conn.ID(), e.resource)
	c.Assert(err, qt.IsNil)
	held := e.schedules(c)[0]
	c.Assert(held.Schedule.Zone, qt.Equals, "Europe/Paris")
	c.Assert(held.Dirty, qt.IsTrue)
	c.Assert(held.Run, qt.Equals, first.ID)
	c.Assert(held.Pending, qt.Equals, first.Occurrence)

	c.Assert(e.s.Close(), qt.IsNil)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	same(c, e.schedules(c)[0], held)
	same(c, e.runs(c, 5), []application.SourceRun{first})

	n, err := e.svc.RecoverSourceRuns(bounded(c), e.owner.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	again := e.claimRun(c)
	c.Assert(again.Trigger, qt.Equals, application.RunContinue)
	c.Assert(again.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(again.Attempt, qt.Equals, 2)
	failed, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: again.ID, Generation: again.Generation,
		Outcome: application.RunOutcome{Pages: 1, Changes: 2, Expirations: 1, Failure: "transient"},
	})
	c.Assert(err, qt.IsNil)
	runs := e.runs(c, 5)
	c.Assert(runs, qt.HasLen, 2)
	same(c, runs[0], failed)
	c.Assert(runs[0].Coverage, qt.Equals, application.CoveragePartial)
	c.Assert(runs[1].State, qt.Equals, application.RunStateFenced)
	s := e.schedules(c)[0]
	c.Assert(s.Reason, qt.Equals, application.RefreshBackoff)
	c.Assert(s.Dirty, qt.IsTrue, qt.Commentf("recovering the old scan consumed the new refresh"))
	c.Assert(s.NextAt, qt.Equals, failed.RetryAt)
	c.Assert(s.Failures, qt.Equals, 1)
	_, due, err := e.svc.ClaimSourceRun(bounded(c), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(due, qt.IsFalse)
}

// Finishing a run keeps the latest runs of the scope and removes older
// finished ones.
func TestFinishedRunsAreTrimmed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Minute}, 0)
	for range application.KeptSourceRuns + 3 {
		r := e.claimRun(c)
		_, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
			Workspace: e.ws, Run: r.ID, Generation: r.Generation,
		})
		c.Assert(err, qt.IsNil)
		e.f.clock.advance(time.Minute)
	}
	c.Assert(column[int](c, e.f.raw(), `SELECT count(*) FROM source_runs`), qt.DeepEquals, []int{application.KeptSourceRuns})
}

func TestAdaptiveSourceCadenceRetainsChangesAcrossContinuation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	cmd := application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: 10 * time.Minute},
		Adaptive: application.AdaptiveBounds{Minimum: 2 * time.Minute, Maximum: 30 * time.Minute},
	}
	saved, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(saved.Cadence.Interval, qt.Equals, 10*time.Minute)

	for _, expected := range []time.Duration{20 * time.Minute, 30 * time.Minute} {
		run := e.claimRun(c)
		finishCadenceRun(c, e, run, application.RunOutcome{Pages: 1})
		held := e.schedules(c)[0]
		c.Assert(held.Cadence.Interval, qt.Equals, expected)
		c.Assert(held.Cadence.Reason, qt.Equals, application.CadenceIdle)
		c.Assert(held.NextAt.Sub(run.StartedAt.Truncate(time.Second)), qt.Equals, expected)
		_, due, err := e.svc.ClaimSourceRun(bounded(c), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(due, qt.IsFalse)
		e.f.clock.advance(expected)
	}

	first := e.claimRun(c)
	finishCadenceRun(c, e, first, application.RunOutcome{Pages: 1, Changes: 1, InFlight: true})
	c.Assert(e.schedules(c)[0].Cadence.Changed, qt.IsTrue)
	c.Assert(e.s.Close(), qt.IsNil)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	continued := e.claimRun(c)
	c.Assert(continued.Occurrence, qt.Equals, first.Occurrence)
	finishCadenceRun(c, e, continued, application.RunOutcome{Pages: 1})
	held := e.schedules(c)[0]
	c.Assert(held.Cadence.Changed, qt.IsFalse)
	c.Assert(held.Cadence.Interval, qt.Equals, cmd.Adaptive.Minimum)
	c.Assert(held.Cadence.Reason, qt.Equals, application.CadenceChanged)
	c.Assert(held.NextAt.Sub(continued.StartedAt.Truncate(time.Second)), qt.Equals, cmd.Adaptive.Minimum)

	e.f.clock.advance(cmd.Adaptive.Minimum)
	failed := e.claimRun(c)
	finishCadenceRun(c, e, failed, application.RunOutcome{Failure: "transient", RetryAfter: time.Hour})
	deferred := e.schedules(c)[0]
	c.Assert(deferred.Reason, qt.Equals, application.RefreshBackoff)
	c.Assert(deferred.NextAt.Before(failed.StartedAt.Add(time.Hour)), qt.IsFalse)
	c.Assert(deferred.LastCompleteAt, qt.Equals, held.LastCompleteAt)
	c.Assert(deferred.Cadence.Interval, qt.Equals, held.Cadence.Interval)
	c.Assert(deferred.Cadence.Reason, qt.Equals, application.CadenceChanged)
}

func TestAdaptiveSourceCadencePrioritizesOnlyLinkedActiveWork(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("linked", "Review the supplier plan", 1)
	e.scan(c)
	p := e.proposals(c)[0].Proposal
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	_, err = e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), Title: "Unrelated pinned work", Pinned: true,
	})
	c.Assert(err, qt.IsNil)
	const fast, preferred, slow = 2 * time.Minute, 10 * time.Minute, 30 * time.Minute
	_, err = e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: preferred},
		Adaptive: application.AdaptiveBounds{Minimum: fast, Maximum: slow},
	})
	c.Assert(err, qt.IsNil)
	next := func(reason application.CadenceReason, interval time.Duration) {
		c.Helper()
		run := e.claimRun(c)
		finishCadenceRun(c, e, run, application.RunOutcome{Pages: 1})
		state := e.schedules(c)[0]
		c.Assert(state.Cadence.Reason, qt.Equals, reason)
		c.Assert(state.Cadence.Interval, qt.Equals, interval)
		e.f.clock.advance(interval)
	}
	next(application.CadenceIdle, 2*preferred)
	_, err = e.svc.ResumeContext(bounded(c), e.owner, application.ResumeContext{
		Workspace: e.ws, Key: e.f.key(), Target: domain.TaskContext(task.ID()),
	})
	c.Assert(err, qt.IsNil)
	next(application.CadenceCurrent, fast)
	edit := func(patch domain.TaskPatch) {
		c.Helper()
		result, editErr := e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
			Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Patch: patch,
		})
		c.Assert(editErr, qt.IsNil)
		task = result.Task()
	}
	edit(domain.TaskPatch{Pinned: domain.Set(true)})
	next(application.CadencePinned, fast)
	due := e.f.clock.Now().Add(12 * time.Minute)
	edit(domain.TaskPatch{Deadline: domain.Set(domain.DeadlineInput{
		Kind: domain.DeadlineDatetime, At: due.Format(time.RFC3339), TimeZone: "UTC",
	})})
	next(application.CadenceDeadline, fast)
	c.Assert(e.s.Close(), qt.IsNil)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	c.Assert(e.schedules(c)[0].Cadence.Reason, qt.Equals, application.CadenceDeadline)
	_, err = e.svc.CompleteTask(bounded(c), e.owner, application.CompleteTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
	})
	c.Assert(err, qt.IsNil)
	next(application.CadenceIdle, preferred)
}

func finishCadenceRun(c *qt.C, e *collectionEnv, r application.SourceRun, result application.RunOutcome) {
	c.Helper()
	_, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: r.ID, Generation: r.Generation, Outcome: result,
	})
	c.Assert(err, qt.IsNil)
}

func TestAdaptiveSourceCadenceRechecksDisputedContextEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("decision", "The review is scheduled for Friday", 1)
	e.scan(c)
	item := recordSourceContextItem(c, e, "decision", "The review is Friday.", domain.ContextTarget{})
	set := func(state domain.ContextItemState, reason string) {
		c.Helper()
		statement := item.Statement
		statement.State, statement.Reason = state, reason
		res, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
			Workspace: e.ws, Key: e.f.key(), ID: item.ID, Expected: item.Revision, Statement: statement,
		})
		c.Assert(err, qt.IsNil)
		updated, ok := res.Entity.(application.ContextItemEntity)
		c.Assert(ok, qt.IsTrue)
		item = updated.Item
	}
	const fast, preferred, slow = 2 * time.Minute, 10 * time.Minute, 30 * time.Minute
	_, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: preferred},
		Adaptive: application.AdaptiveBounds{Minimum: fast, Maximum: slow},
	})
	c.Assert(err, qt.IsNil)
	set(domain.ContextDisputed, "A second participant mentioned Monday.")
	finishCadenceRun(c, e, e.claimRun(c), application.RunOutcome{Pages: 1})
	c.Assert(e.schedules(c)[0].Cadence.Reason, qt.Equals, application.CadenceDisputed)
	c.Assert(e.schedules(c)[0].Cadence.Interval, qt.Equals, fast)
	e.f.clock.advance(fast)
	set(domain.ContextCurrent, "The organizer confirmed Friday.")
	finishCadenceRun(c, e, e.claimRun(c), application.RunOutcome{Pages: 1})
	c.Assert(e.schedules(c)[0].Cadence.Reason, qt.Equals, application.CadenceIdle)
	c.Assert(e.schedules(c)[0].Cadence.Interval, qt.Equals, preferred)
}

func TestSavingALegacyIntervalKeepsItsCadence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	cmd := application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: 10 * time.Minute},
		Adaptive: application.AdaptiveBounds{Minimum: time.Minute, Maximum: time.Hour},
	}
	saved, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(saved.Schedule.Zone, qt.Equals, "UTC")
	finishCadenceRun(c, e, e.claimRun(c), application.RunOutcome{Pages: 1})
	// Earlier versions stored an omitted interval zone as NULL.
	_, err = e.f.raw().ExecContext(bounded(c), "UPDATE source_schedules SET zone = NULL")
	c.Assert(err, qt.IsNil)
	legacy := e.schedules(c)[0]
	c.Assert(legacy.Schedule.Zone, qt.Equals, "")
	c.Assert(legacy.Cadence.Interval, qt.Equals, 20*time.Minute)
	cmd.ExpectedRevision = legacy.Revision
	updated, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(updated.Schedule.Zone, qt.Equals, "UTC")
	c.Assert(updated.Cadence, qt.Equals, legacy.Cadence)
	c.Assert(updated.NextAt, qt.Equals, legacy.NextAt)
	cmd.ExpectedRevision = updated.Revision
	cmd.Schedule.Zone = "Europe/Paris"
	changed, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(changed.Schedule.Zone, qt.Equals, "Europe/Paris")
	c.Assert(changed.Cadence, qt.Equals, legacy.Cadence)
	c.Assert(changed.NextAt, qt.Equals, legacy.NextAt)
}

// The table checks hold the invariants a stored schedule keeps, beside
// the checks of the command layer.
func TestScheduleConstraints(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	e.claimRun(c)
	raw := e.f.raw()
	for name, stmt := range map[string]string{
		"a cron schedule without a zone":      `UPDATE source_schedules SET kind = 'cron', every_seconds = NULL, cron = '0 9 * * *', zone = NULL`,
		"a run without a lease":               `UPDATE source_schedules SET lease_until = NULL`,
		"an interval under a minute":          `UPDATE source_schedules SET every_seconds = 30`,
		"an unknown reason":                   `UPDATE source_schedules SET reason = 'later'`,
		"a finished run in the running state": `UPDATE source_runs SET finished_at = started_at`,
		"a failed run without its code":       `UPDATE source_runs SET state = 'failed', finished_at = started_at`,
		"a failure code with capitals":        `UPDATE source_runs SET state = 'failed', finished_at = started_at, failure = 'Boom'`,
	} {
		c.Run(name, func(c *qt.C) {
			_, err := raw.ExecContext(bounded(c), stmt)
			c.Assert(err, qt.ErrorMatches, `.*CHECK constraint failed.*`)
		})
	}
}

// An export holds the schedules and runs, and a restore keeps them; the
// run left running in the backup is fenced when the core recovers.
func TestExportAndRestoreKeepTheSchedules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	r := e.claimRun(c)
	_, want := export(c, e.s)
	c.Assert(want.Tables["source_schedules"].Rows, qt.Equals, 1)
	c.Assert(want.Tables["source_runs"].Rows, qt.Equals, 1)
	held := e.schedules(c)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	_, err := e.s.Backup(bounded(c), backup)
	c.Assert(err, qt.IsNil)
	c.Assert(e.s.Close(), qt.IsNil)

	restored, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(restored.Manifest.Tables, qt.DeepEquals, want.Tables)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	same(c, e.schedules(c), held)
	n, err := e.svc.RecoverSourceRuns(bounded(c), e.owner.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	err = e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		got, rerr := tx.SourceRun(ctx, e.ws, r.ID)
		c.Assert(rerr, qt.IsNil)
		c.Assert(got.State, qt.Equals, application.RunStateFenced)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

// A renewed lease reaches the run and the schedule in the store.
func TestRenewedLeaseInTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	r := e.claimRun(c)
	e.f.clock.advance(10 * time.Minute)
	until, err := e.svc.RenewSourceRun(bounded(c), e.owner.Principal, application.RenewSourceRun{
		Workspace: e.ws, Run: r.ID, Generation: r.Generation,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(until.After(r.LeaseUntil), qt.IsTrue)
	c.Assert(e.runs(c, 1)[0].LeaseUntil, qt.Equals, until)
	s := e.schedules(c)[0]
	c.Assert(s.LeaseUntil, qt.Equals, until)
	c.Assert(s.NextAt, qt.Equals, until)
}

func TestGatherRechecksTheSavedNoteWhenItQueuesWork(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	task := reviewTask(c, e.provenanceEnv, "Compare the rollout plans")
	plan := func(n int) {
		c.Helper()
		got, err := e.svc.GatherSources(bounded(c), e.owner, e.ws, task.ID())
		c.Assert(err, qt.IsNil)
		c.Assert(got.Scopes, qt.HasLen, n)
		c.Assert(got.Connections, qt.HasLen, n)
	}
	plan(0)
	e.assign(c, task.ID(), 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme})
	plan(1)
	request := application.RefreshSource{Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, GatherTask: task.ID(), Key: e.f.key()}
	e.assign(c, task.ID(), 2, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	_, err := e.svc.RefreshSource(bounded(c), e.owner, request)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	plan(0)
	e.assign(c, task.ID(), 3, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.acme})
	request.Key = e.f.key()
	_, err = e.svc.RefreshSource(bounded(c), e.owner, request)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.RefreshSource(bounded(c), e.owner, request)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(readTaskWithReview(c, e.provenanceEnv, task.ID()).Task.Revision(), qt.Equals, domain.Revision(4))
}
