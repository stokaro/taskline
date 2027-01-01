package sqlite_test

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// Two independent service instances share only the canonical store.
// The lease is committed before the winning scheduler can dispatch.
func raceSource(c *qt.C, e *collectionEnv) application.SourceRun {
	c.Helper()
	ctx := bounded(c)
	type result struct {
		claim application.SourceRunClaim
		found bool
		err   error
	}
	var results [2]result
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, svc := range []*application.Service{e.svc, e.f.service(e.s)} {
		wg.Go(func() {
			<-start
			r := &results[i]
			r.claim, r.found, r.err = svc.ClaimSourceRun(ctx, e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws, Lease: time.Minute})
		})
	}
	close(start)
	wg.Wait()
	c.Assert(results[0].err, qt.IsNil)
	c.Assert(results[1].err, qt.IsNil)
	c.Assert(results[0].found, qt.Not(qt.Equals), results[1].found)
	if results[0].found {
		return results[0].claim.Run
	}
	return results[1].claim.Run
}

func TestAuthoritySchedulerStall(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	first := raceSource(c, e)
	e.f.clock.advance(time.Minute - time.Second)
	_, found, err := e.svc.ClaimSourceRun(t.Context(), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(found, qt.IsFalse)
	e.f.clock.advance(time.Second)
	next := raceSource(c, e)
	c.Assert(next.ID, qt.Not(qt.Equals), first.ID)
	c.Assert(next.Generation, qt.Equals, first.Generation+1)
	c.Assert(next.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(next.Attempt, qt.Equals, 2)
	_, err = e.svc.FinishSourceRun(t.Context(), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: first.ID, Generation: first.Generation, Outcome: application.RunOutcome{Pages: 1, Changes: 10},
	})
	c.Assert(err, qt.ErrorIs, application.ErrRunFenced)
	c.Assert(e.schedules(c)[0].LastCompleteAt.IsZero(), qt.IsTrue)
	finishCadenceRun(c, e, next, application.RunOutcome{Pages: 1})
	c.Assert(e.schedules(c)[0].LastCompleteAt.IsZero(), qt.IsFalse)
}

func reserveCollection(c *qt.C, e *collectionEnv) {
	c.Helper()
	ctx := bounded(c)
	svc := application.New(application.Config{
		Store: e.s, Clock: e.f.clock, IDs: e.f.ids,
		Lineage: e.s.Info().AuthorityLineage, Zones: tz.Database{}, Secrets: &keyStore{},
	})
	c.Cleanup(svc.Close)
	added, err := svc.AddCredential(ctx, e.owner, application.AddCredential{
		Workspace: e.ws, Key: e.f.key(), Name: "Meter", Provider: domain.ProviderAnthropic, Priority: 3,
		Organization: e.acme, Models: []string{"m"}, Endpoints: []string{"https://api.example.test"}, Secret: []byte("fixture"),
	})
	c.Assert(err, qt.IsNil)
	cred, ok := added.Entity.(application.CredentialEntity)
	c.Assert(ok, qt.IsTrue)
	run, err := svc.StartInferenceRun(ctx, e.ws, application.NewRun{
		Purpose: domain.PurposeAcquisition, MaxAttempts: 1, MaxTokens: 200, Duration: time.Hour,
	})
	c.Assert(err, qt.IsNil)
	_, err = svc.ReserveAttempt(ctx, e.ws, application.AttemptRequest{Run: run.ID(), Credential: cred.Credential.Control.ID(), Tokens: 137})
	c.Assert(err, qt.IsNil)
}

func moveSchedule(c *qt.C, e *collectionEnv) {
	c.Helper()
	ctx := bounded(c)
	_, manifest := export(c, e.s)
	epoch := e.s.Info().AuthorityEpoch
	path := filepath.Join(c.TempDir(), "snapshot.sqlite")
	backUp(c, e.s, path)
	c.Assert(e.s.Close(), qt.IsNil)
	opts := e.f.options(nil)
	opts.Path = filepath.Join(c.TempDir(), "server.sqlite")
	moved, err := sqlite.PrepareTransfer(ctx, path, opts, manifest, epoch)
	c.Assert(err, qt.IsNil)
	for _, table := range []string{"source_schedules", "source_runs", "credential_budgets", "inference_runs"} {
		c.Assert(manifest.Tables[table].Rows > 0, qt.IsTrue, qt.Commentf("%s", table))
		c.Assert(moved.Manifest.Tables[table], qt.DeepEquals, manifest.Tables[table])
	}
	db, err := sqlite.Open(ctx, opts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	e.s = db
	e.svc = e.f.service(db)
}

func TestAuthoritySchedulerDirtyHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	_, err := e.svc.SetSourceSchedule(t.Context(), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource, Capability: e.access.Capability, Enabled: true,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: 10 * time.Minute},
		Adaptive: application.AdaptiveBounds{Minimum: 2 * time.Minute, Maximum: 30 * time.Minute},
	})
	c.Assert(err, qt.IsNil)
	finishCadenceRun(c, e, raceSource(c, e), application.RunOutcome{Pages: 1})
	watermark := e.schedules(c)[0].LastCompleteAt
	e.f.clock.advance(20 * time.Minute)
	first := raceSource(c, e)
	reserveCollection(c, e)
	var wg sync.WaitGroup
	var failures [4]error
	for i := range failures {
		wg.Go(func() {
			_, failures[i] = e.svc.RequestSourceRefresh(t.Context(), e.owner.Principal, e.ws, e.conn.ID(), e.resource)
		})
	}
	wg.Wait()
	for _, failure := range failures {
		c.Assert(failure, qt.IsNil)
	}
	before := e.schedules(c)[0]
	c.Assert(before.Dirty, qt.IsTrue)
	moveSchedule(c, e)
	same(c, e.schedules(c)[0], before)
	recovered, err := e.svc.RecoverSourceRuns(t.Context(), e.owner.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(recovered, qt.Equals, 1)
	for _, want := range []int{1, 0} {
		count, settleErr := e.svc.SettleAbandonedAttempts(t.Context())
		c.Assert(settleErr, qt.IsNil)
		c.Assert(count, qt.Equals, want)
	}
	metrics, err := e.svc.SourceMetrics(t.Context(), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionCharged, qt.Equals, int64(137))
	c.Assert(metrics.OpenReservations, qt.Equals, int64(0))
	again := raceSource(c, e)
	c.Assert(again.Occurrence, qt.Equals, first.Occurrence)
	c.Assert(again.Trigger, qt.Equals, application.RunContinue)
	c.Assert(e.schedules(c)[0].LastCompleteAt, qt.Equals, watermark)
	finishCadenceRun(c, e, again, application.RunOutcome{Pages: 1, Changes: 1})
	c.Assert(e.schedules(c)[0].Cadence.Interval, qt.Equals, 2*time.Minute)
	follow := raceSource(c, e)
	c.Assert(follow.Trigger, qt.Equals, application.RunRequested)
	finishCadenceRun(c, e, follow, application.RunOutcome{Pages: 1})
	_, ok, err := e.svc.ClaimSourceRun(t.Context(), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsFalse)
}

func TestAuthoritySchedulerConcurrentBanners(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newDigestEnv(c)
	e.addBot(c, "owner", func(in *domain.NewChannel) { in.Grace = domain.Set(time.Duration(0)) })
	task := reviewTask(c, e.provenanceEnv, "Due now")
	r := e.f.reminder(e.s, task, domain.Instant(e.f.clock.Now()), nil)
	e.f.insertReminders(e.s, r)
	var failures [2]error
	var wg sync.WaitGroup
	for i := range failures {
		wg.Go(func() { failures[i] = e.run.SendDue(t.Context()) })
	}
	wg.Wait()
	for _, err := range failures {
		c.Assert(err, qt.IsNil)
	}
	e.send(c)
	c.Assert(e.bots.sent("owner"), qt.HasLen, 1)
	c.Assert(column[string](c, e.f.raw(), "SELECT occurrence_id FROM channel_deliveries"),
		qt.DeepEquals, []string{r.Record().Current.ID.String()})
}
