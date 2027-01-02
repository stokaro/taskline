package sqlite_test

import (
	"context"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agentjobs"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

const corporateHost = "00000000-0000-4000-8000-000000000033"

type notifyingWorker struct {
	agentjobs.Worker
	notify func()
}

func (w notifyingWorker) Open(ctx context.Context, welcome *pb.Welcome) (agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope], error) {
	l, err := w.Worker.Open(ctx, welcome)
	if err == nil {
		w.notify()
	}
	return l, err
}

func startRemoteWorker(t *testing.T, dispatcher *agentjobs.Broker, conn domain.SourceConnection, reader agentjobs.Reader) {
	t.Helper()
	c := qt.New(t)
	seed := httptest.NewTLSServer(http.NotFoundHandler())
	defer seed.Close()
	pool := x509.NewCertPool()
	pool.AddCert(seed.Certificate())
	var registry agents.Registry
	c.Assert(registry.Bind(filepath.Join(t.TempDir(), "state"), "server", 1, clock.Real{}), qt.IsNil)
	t.Cleanup(registry.Close)
	created, err := registry.Manage(t.Context(), "owner", agents.Command{
		Action: "create", ID: corporateHost, Name: "Host", Grants: []agents.Grant{{
			Profile: conn.AccessProfile().String(), Connection: conn.ID().String(),
			Resource: "CPLAN", Capability: string(domain.CapabilityModelAssisted),
		}},
	})
	c.Assert(err, qt.IsNil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	var network net.ListenConfig
	listener, err := network.Listen(ctx, "tcp", "127.0.0.1:0")
	c.Assert(err, qt.IsNil)
	srv := agentstream.Server{Registry: &registry, Clock: clock.Real{}, Coordinator: dispatcher}
	serverDone := make(chan error, 1)
	go func() { serverDone <- srv.Serve(ctx, listener, seed.TLS.Certificates[0]) }()
	host := agents.Host{ID: corporateHost, Version: 1, Token: created.Issued, Address: listener.Addr().String()}
	ready := make(chan struct{})
	worker := notifyingWorker{
		Directory: filepath.Join(t.TempDir(), "spool"), Host: host, Reader: reader,
		notify: sync.OnceFunc(func() { close(ready) }),
	}
	client := agentstream.Client{Host: host, Clock: clock.Real{}, Roots: pool, Worker: worker}
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		c.Check(<-serverDone, qt.IsNil)
		if err := <-done; err != nil {
			c.Check(errors.Is(err, context.Canceled), qt.IsTrue, qt.Commentf("%v", err))
		}
	})
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("worker stopped: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func privateReader(c *qt.C, secrets *externalStore, conn domain.SourceConnection, now time.Time) *collector.HostProfiles {
	c.Helper()
	var private map[string]any
	c.Assert(json.Unmarshal(secrets.data, &private), qt.IsNil)
	dir, ok := private["directory"].(string)
	c.Assert(ok, qt.IsTrue)
	stamp := now.Add(-time.Minute).Truncate(time.Second)
	page := strings.NewReplacer("1796115900", strconv.FormatInt(stamp.Unix(), 10),
		"2026-12-01T09:05:00Z", stamp.Format(time.RFC3339)).Replace(readPage)
	c.Assert(os.WriteFile(filepath.Join(dir, "response"), []byte(page), 0o600), qt.IsNil)
	raw, err := json.Marshal([]map[string]any{{
		"connection_id": conn.ID().String(), "profile_id": conn.AccessProfile().String(), "reader": private,
	}})
	c.Assert(err, qt.IsNil)
	path := filepath.Join(dir, "profiles.json")
	c.Assert(os.WriteFile(path, raw, 0o600), qt.IsNil)
	profiles, err := collector.LoadProfiles(path)
	c.Assert(err, qt.IsNil)
	return profiles
}

func remoteJob(c *qt.C, e *provenanceEnv, conn domain.SourceConnection) collector.Job {
	c.Helper()
	_, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: conn.ID(), Resource: "CPLAN", Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
		Capability: domain.CapabilityModelAssisted, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	claim, ok, err := e.svc.ClaimSourceRun(bounded(c), e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsTrue)
	return collector.Job{
		Run: claim.Run, ScheduleRevision: claim.ScheduleRevision, Workspace: e.ws,
		Connection: conn.ID(), Resource: "CPLAN", Capability: domain.CapabilityModelAssisted,
	}
}

func remoteCollector(c *qt.C, e *provenanceEnv, conn domain.SourceConnection, budget domain.CredentialID,
	dispatcher agents.Dispatcher,
) *collector.Collector {
	c.Helper()
	adapter := collector.Delegated(domain.EngineAgentCLI, e.svc, dispatcher, map[string]agents.Budget{
		conn.AccessProfile().String(): {Engine: "claude", Credential: budget.String()},
	})
	reg, err := contract.NewRegistry(adapter)
	c.Assert(err, qt.IsNil)
	col, err := collector.New(collector.Config{Core: e.svc, Adapters: reg, Owner: e.owner, Clock: e.f.clock, PageLimit: 2})
	c.Assert(err, qt.IsNil)
	return col
}

func TestRemoteWorkerCorporateReadToGeneralKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := bounded(c)
	e, budget := installedSource(c)
	now := clock.Real{}.Now().UTC()
	e.f.clock.advance(now.Sub(e.f.clock.Now()))
	_, secrets, conn := externalFixtureOn(c, e, budget.String(), corporateHost)
	reader := privateReader(c, secrets, conn, now)
	job := remoteJob(c, e, conn)
	broker, err := agentjobs.New(filepath.Join(t.TempDir(), "jobs"), clock.Real{})
	c.Assert(err, qt.IsNil)
	col := remoteCollector(c, e, conn, budget, broker)
	// A disconnected worker has never seen the reservation.
	_, err = col.Scan(ctx, job)
	c.Assert(err, qt.IsNotNil)
	metrics, err := e.svc.SourceMetrics(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionCharged, qt.Equals, int64(0))
	c.Assert(metrics.AcquisitionAttempts, qt.Equals, int64(1))
	startRemoteWorker(t, broker, conn, reader)
	result, err := col.Scan(ctx, job)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Pages, qt.HasLen, 1)
	c.Assert(result.Selective, qt.IsTrue)
	metrics, err = e.svc.SourceMetrics(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionCharged, qt.Equals, int64(65536))
	c.Assert(metrics.AcquisitionAttempts, qt.Equals, int64(2))
	c.Assert(metrics.UnmeasuredAttempts, qt.Equals, int64(1))
	finished, err := e.svc.FinishSourceRun(ctx, e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: job.Run.ID, Generation: job.Run.Generation,
		Outcome: application.RunOutcome{Pages: 1, Selective: result.Selective, Changes: len(result.Changes)},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(finished.Coverage, qt.Equals, application.CoveragePartial)
	checkCentralTask(c, e)
}

func checkCentralTask(c *qt.C, e *provenanceEnv) {
	c.Helper()
	ctx := bounded(c)
	pending := (&collectionEnv{provenanceEnv: e}).proposals(c)
	c.Assert(pending, qt.HasLen, 1)
	p := titled(c, pending, "Review")
	accepted, err := e.svc.AcceptProposal(ctx, e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	c.Assert(task.Organization().ID, qt.Equals, e.acme)
	general := e.credential(c, domain.OrganizationID{}, e.owner.Principal)
	other := e.credential(c, e.beta, e.owner.Principal)
	c.Assert(e.s.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.InsertCredentialEligibility(ctx, general), tx.InsertCredentialEligibility(ctx, other))
	}), qt.IsNil)
	route := e.routeAcme(c, e.svc, task.ID())
	grants := grantedIDs(route.Decision)
	c.Assert(grants, qt.HasLen, 1)
	c.Assert(grants[0], qt.Equals, general.ID())
}

type testDispatch func(context.Context, agents.Assignment, func(context.Context, []byte) error) (bool, error)

func (f testDispatch) Dispatch(ctx context.Context, a agents.Assignment, publish func(context.Context, []byte) error) (bool, error) {
	return f(ctx, a, publish)
}

func TestRemoteWorkerRejectsOutdatedAndIncompletePages(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"deadline", "replaced", "partial", "receipt", "unsupported-profile", "regenerated"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			ctx := bounded(c)
			e, budget := installedSource(c)
			now := clock.Real{}.Now().UTC()
			e.f.clock.advance(now.Sub(e.f.clock.Now()))
			_, secrets, conn := externalFixtureOn(c, e, budget.String(), corporateHost)
			reader := privateReader(c, secrets, conn, now)
			job := remoteJob(c, e, conn)
			called := false
			dispatcher := testDispatch(func(ctx context.Context, a agents.Assignment, publish func(context.Context, []byte) error) (bool, error) {
				called = true
				c.Assert(a.Host, qt.Equals, corporateHost)
				c.Assert(a.Grant.Profile, qt.Equals, conn.AccessProfile().String())
				c.Assert(a.Grant.Connection, qt.Equals, conn.ID().String())
				c.Assert(a.Generation, qt.Equals, job.Run.Generation)
				c.Assert(a.Revision, qt.Equals, int64(conn.Record().Revision))
				wrong := a.Grant
				wrong.Profile = corporateHost
				c.Assert(reader.Check(wrong, a.Input), qt.ErrorIs, agents.ErrDenied)
				if mode == "unsupported-profile" {
					return false, reader.Check(wrong, a.Input)
				}
				raw, err := reader.Execute(ctx, a.Grant, a.Input)
				c.Assert(err, qt.IsNil)
				c.Assert(strings.Contains(string(raw), "executable"), qt.IsFalse)
				c.Assert(strings.Contains(string(raw), budget.String()), qt.IsFalse)
				return true, publish(ctx, damagePage(ctx, c, mode, e, job, raw))
			})
			col := remoteCollector(c, e, conn, budget, dispatcher)
			result, err := col.Scan(ctx, job)
			c.Assert(err, qt.IsNotNil)
			c.Assert(called, qt.IsTrue)
			c.Assert(result.Pages, qt.HasLen, 0)
			c.Assert((&collectionEnv{provenanceEnv: e}).proposals(c), qt.HasLen, 0)
			progress, err := e.svc.SourcePosition(ctx, e.owner.Principal, e.ws, conn.ID(), "CPLAN")
			c.Assert(err, qt.IsNil)
			c.Assert(progress.Through.IsZero(), qt.IsTrue)
			metrics, err := e.svc.SourceMetrics(ctx, e.owner, e.ws)
			c.Assert(err, qt.IsNil)
			want := int64(65536)
			if mode == "unsupported-profile" {
				want = 0
			}
			c.Assert(metrics.AcquisitionCharged, qt.Equals, want)
			c.Assert(metrics.AcquisitionAttempts, qt.Equals, int64(1))
		})
	}
}

func damagePage(ctx context.Context, c *qt.C, mode string, e *provenanceEnv, job collector.Job, raw []byte) []byte {
	c.Helper()
	switch mode {
	case "deadline":
		e.f.clock.advance(2 * time.Minute)
	case "replaced":
		_, err := e.svc.SetSourceSchedule(ctx, e.owner.Principal, application.SetSourceSchedule{
			Workspace: e.ws, Connection: job.Connection, Resource: job.Resource,
			Schedule:   schedule.Schedule{Kind: schedule.KindInterval, Every: 2 * time.Hour},
			Capability: job.Capability, Enabled: true, ExpectedRevision: 1,
		})
		c.Assert(err, qt.IsNil)
	case "regenerated":
		n, err := e.svc.RecoverSourceRuns(ctx, e.owner.Principal, e.ws)
		c.Assert(err, qt.IsNil)
		c.Assert(n, qt.Equals, 1)
		claim, ok, err := e.svc.ClaimSourceRun(ctx, e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(ok, qt.IsTrue)
		next := claim.Run
		c.Assert(next.Generation > job.Run.Generation, qt.IsTrue)
	case "partial":
		return raw[:len(raw)-1]
	case "receipt":
		var record map[string]any
		c.Assert(json.Unmarshal(raw, &record), qt.IsNil)
		record["coverage"] = "complete"
		altered, err := json.Marshal(record)
		c.Assert(err, qt.IsNil)
		return altered
	}
	return raw
}

func TestRemoteWorkerRefusalDoesNotConsumeBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e, budget := installedSource(c)
	now := clock.Real{}.Now().UTC()
	e.f.clock.advance(now.Sub(e.f.clock.Now()))
	_, secrets, conn := externalFixtureOn(c, e, budget.String(), corporateHost)
	// The local operator chose a different budget for this exact profile.
	secrets.data = []byte(strings.ReplaceAll(string(secrets.data), budget.String(), corporateHost))
	reader := privateReader(c, secrets, conn, now)
	job := remoteJob(c, e, conn)
	broker, err := agentjobs.New(filepath.Join(t.TempDir(), "jobs"), clock.Real{})
	c.Assert(err, qt.IsNil)
	col := remoteCollector(c, e, conn, budget, broker)
	startRemoteWorker(t, broker, conn, reader)
	result, err := col.Scan(bounded(c), job)
	c.Assert(contract.ClassOf(err), qt.Equals, contract.ClassAccessDenied)
	c.Assert(result.Pages, qt.HasLen, 0)
	metrics, err := e.svc.SourceMetrics(bounded(c), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionAttempts, qt.Equals, int64(1))
	c.Assert(metrics.AcquisitionCharged, qt.Equals, int64(0))
	c.Assert(metrics.UnmeasuredAttempts, qt.Equals, int64(0))
}

func TestRemoteWorkerRetriesOccurrenceAfterScheduleEdit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := bounded(c)
	e, budget := installedSource(c)
	now := clock.Real{}.Now().UTC()
	e.f.clock.advance(now.Sub(e.f.clock.Now()))
	_, secrets, conn := externalFixtureOn(c, e, budget.String(), corporateHost)
	reader := privateReader(c, secrets, conn, now)
	job := remoteJob(c, e, conn)
	// The occurrence keeps its identity through retry. Only the new
	// claim's schedule revision authorizes a result for the new settings.
	calls := 0
	dispatcher := testDispatch(func(ctx context.Context, a agents.Assignment, publish func(context.Context, []byte) error) (bool, error) {
		raw, err := reader.Execute(ctx, a.Grant, a.Input)
		c.Assert(err, qt.IsNil)
		calls++
		if calls == 1 {
			damagePage(ctx, c, "replaced", e, job, raw)
		}
		return true, publish(ctx, raw)
	})
	col := remoteCollector(c, e, conn, budget, dispatcher)
	_, err := col.Scan(ctx, job)
	c.Assert(err, qt.ErrorIs, application.ErrRunFenced)
	failed, err := e.svc.FinishSourceRun(ctx, e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: job.Run.ID, Generation: job.Run.Generation, Outcome: application.RunOutcome{Failure: "transient"},
	})
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(failed.RetryAt.Sub(e.f.clock.Now()) + time.Hour)
	claim, ok, err := e.svc.ClaimSourceRun(ctx, e.owner.Principal, application.ClaimSourceRun{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(ok, qt.IsTrue)
	c.Assert(claim.Run.Occurrence, qt.Equals, job.Run.Occurrence)
	c.Assert(claim.ScheduleRevision, qt.Equals, job.ScheduleRevision+1)
	job.Run, job.ScheduleRevision = claim.Run, claim.ScheduleRevision
	result, err := col.Scan(ctx, job)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Pages, qt.HasLen, 1)
	c.Assert(calls, qt.Equals, 2)
	checkCentralTask(c, e)
}

type gatedReader struct {
	*collector.HostProfiles
	checked  chan struct{}
	proceed  chan struct{}
	executed chan struct{}
}

func (g gatedReader) Check(grant agents.Grant, input []byte) error {
	close(g.checked)
	<-g.proceed
	return g.HostProfiles.Check(grant, input)
}

func (g gatedReader) Execute(ctx context.Context, grant agents.Grant, input []byte) ([]byte, error) {
	close(g.executed)
	return g.HostProfiles.Execute(ctx, grant, input)
}

func TestRemoteWorkerLeaseFencedBeforeStart(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := bounded(c)
	e, budget := installedSource(c)
	now := clock.Real{}.Now().UTC()
	e.f.clock.advance(now.Sub(e.f.clock.Now()))
	_, secrets, conn := externalFixtureOn(c, e, budget.String(), corporateHost)
	reader := gatedReader{
		HostProfiles: privateReader(c, secrets, conn, now),
		checked:      make(chan struct{}), proceed: make(chan struct{}), executed: make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(reader.proceed) })
	job := remoteJob(c, e, conn)
	broker, err := agentjobs.New(filepath.Join(t.TempDir(), "jobs"), clock.Real{})
	c.Assert(err, qt.IsNil)
	col := remoteCollector(c, e, conn, budget, broker)
	startRemoteWorker(t, broker, conn, reader)
	defer release()
	done := make(chan error, 1)
	go func() { _, scanErr := col.Scan(ctx, job); done <- scanErr }()
	select {
	case <-reader.checked:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case scanErr := <-done:
		t.Fatalf("no offer: %v", scanErr)
	}
	_, err = e.svc.SetSourceSchedule(ctx, e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: job.Connection, Resource: job.Resource,
		Schedule:   schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour},
		Capability: job.Capability, Enabled: false, ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	release()
	c.Assert(<-done, qt.ErrorIs, application.ErrRunFenced)
	select {
	case <-reader.executed:
		t.Fatal("disabled read started")
	default:
	}
	metrics, err := e.svc.SourceMetrics(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(metrics.AcquisitionCharged, qt.Equals, int64(0))
	c.Assert(metrics.AcquisitionAttempts, qt.Equals, int64(1))
}
