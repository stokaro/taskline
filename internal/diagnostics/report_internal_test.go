package diagnostics

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

const (
	sourceID = "00000000-0000-4000-8000-000000000022"
	jobID    = "00000000-0000-4000-8000-000000000023"
	canary   = "private-synthetic-resource"
)

var instant = time.Date(2026, time.December, 7, 10, 0, 0, 0, time.UTC)

type fixture struct {
	hello   ipc.HelloResult
	sources ipc.ListSourcesResult
	runs    ipc.SourceRunsResult
	keys    ipc.ListCredentialsResult
	hosts   ipc.AgentResult
	fail    string
}

func (f *fixture) Hello() ipc.HelloResult { return f.hello }

func (f *fixture) Call(_ context.Context, method string, params, result any) error {
	if method == f.fail {
		return os.ErrPermission
	}
	switch r := result.(type) {
	case *ipc.ListSourcesResult:
		if params != (ipc.ListSourcesParams{WorkspaceID: jobID, IncludeMetrics: true}) {
			return os.ErrInvalid
		}
		*r = f.sources
	case *ipc.SourceRunsResult:
		if params != (ipc.SourceRunsParams{WorkspaceID: jobID, ConnectionID: sourceID, Resource: canary, Limit: 1}) {
			return os.ErrInvalid
		}
		*r = f.runs
	case *ipc.ListCredentialsResult:
		*r = f.keys
	case *ipc.AgentResult:
		cmd, ok := params.(ipc.AgentParams)
		if !ok || cmd.Action != "list" || cmd.WorkspaceID != jobID {
			return os.ErrInvalid
		}
		*r = f.hosts
	default:
		return os.ErrInvalid
	}
	return nil
}

func synthetic() *fixture {
	var f fixture
	f.hello.Workspaces = []ipc.Workspace{{ID: jobID}}
	f.hello.Store.SchemaVersion = 46
	f.sources.Metrics = &application.ReviewMetrics{
		Deferred: 4, Suppressed: 2, ChangesSeen: 3, MaterialChanges: 7, AcceptedDigests: 1, Snoozes: 8,
		LastAnalysisAt:   instant.Format(time.RFC3339),
		OpenReservations: 1, AcquisitionAttempts: 1, AcquisitionUsage: application.AttemptBreakdown{Open: 1, ReservedTokens: 23},
		AnalysisCharged: 9, AnalysisUsage: application.AttemptBreakdown{Measured: 1, MeasuredTokens: 9},
	}
	f.sources.Schedules = []ipc.SourceSchedule{{
		ConnectionID: sourceID, Resource: canary, Reason: "backoff", RunID: canary, PendingSlot: canary,
		RefreshPending: true, Failures: 1, NextAt: instant, Progress: &ipc.SourceProgress{PendingInterpretation: 3, Deferred: 1, Blocked: 2},
	}}
	f.runs.Runs = []ipc.SourceRun{{
		ID: jobID, Resource: canary, Failure: "rate_limited", Trigger: "requested", State: "failed", Coverage: "partial",
		Pages: 3, Expirations: 1, RetryAt: instant,
	}}
	f.keys.Credentials = []ipc.CredentialStatus{{
		ID: sourceID, Name: canary, Health: ipc.CredentialHealth{State: "backoff", NextRetryAt: instant, LastFailure: "quota"},
		Budget: ipc.CredentialBudget{Reserved: 23, InFlight: 1, Spent: 9, WindowTokens: 50},
	}}
	f.hosts.Agents = []agents.Agent{{
		ID: jobID, Name: canary, State: "disconnected", LastSeen: instant,
		Grants: []agents.Grant{{Resource: canary}},
	}}
	f.hosts.Issued = canary
	return &f
}

func TestCoverageDeferredRefreshAndRecoveredBudget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := synthetic()
	out, err := Collect(t.Context(), f, instant)
	c.Assert(err, qt.IsNil)
	c.Assert(out.Metrics, qt.Equals, *f.sources.Metrics)
	c.Assert(out.Credentials[0].Health.NextRetryAt, qt.Equals, instant)
	c.Assert(out.Credentials[0].Health.LastFailure, qt.Equals, "quota")
	c.Assert(out.Credentials[0].Budget.Reserved, qt.Equals, out.Metrics.AcquisitionUsage.ReservedTokens)
	c.Assert(out.Agents[0].LastSeen, qt.Equals, instant)
	s := out.Sources[0]
	c.Assert(s.Reason, qt.Equals, "backoff")
	c.Assert(s.ID, qt.Equals, sourceID)
	c.Assert(s.Progress.PendingInterpretation, qt.Equals, 3)
	c.Assert(s.Requested, qt.IsTrue)
	c.Assert(s.Latest.Job, qt.Equals, jobID)
	c.Assert(s.Latest.Failure, qt.Equals, "rate_limited")
	c.Assert(s.Latest.Coverage, qt.Equals, "partial")
	raw, err := json.Marshal(out)
	c.Assert(err, qt.IsNil)
	c.Assert(string(raw), qt.Not(qt.Contains), canary)

	m := f.sources.Metrics
	m.OpenReservations, m.UnmeasuredAttempts, m.AcquisitionCharged = 0, 1, 23
	m.AcquisitionUsage = application.AttemptBreakdown{Unavailable: 1, UnavailableCharged: 23}
	b := &f.keys.Credentials[0].Budget
	b.Reserved, b.InFlight, b.Spent = 0, 0, 32
	after, err := Collect(t.Context(), f, instant.Add(time.Minute))
	c.Assert(err, qt.IsNil)
	c.Assert(after.Metrics, qt.Equals, *m)
	c.Assert(after.Credentials[0].Budget.Spent, qt.Equals, m.AnalysisCharged+m.AcquisitionCharged)
	c.Assert(after.Credentials[0].Budget.Reserved, qt.Equals, int64(0))
	c.Assert(out.Metrics.OpenReservations, qt.Equals, int64(1))
}

func TestArbitraryStringsAndUnavailableViews(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := synthetic()
	f.sources.Metrics.LastAnalysisAt = canary
	f.runs.Runs[0].Failure = canary
	f.runs.Runs[0].State = canary
	f.keys.Credentials[0].Health = ipc.CredentialHealth{State: canary, Excluded: canary, LastFailure: canary}
	f.hosts.Agents[0].ID = canary
	f.hosts.Agents[0].State = canary
	f.hosts.Agents = append(f.hosts.Agents, make([]agents.Agent, maxRows+2)...)
	report, err := Collect(t.Context(), f, instant)
	c.Assert(err, qt.IsNil)
	c.Assert(report.Omitted, qt.Equals, 3)
	c.Assert(report.Agents, qt.HasLen, maxRows)
	c.Assert(report.Sources[0].Latest.Failure, qt.Equals, "unknown")
	raw, err := json.Marshal(report)
	c.Assert(err, qt.IsNil)
	c.Assert(string(raw), qt.Not(qt.Contains), canary)
	for _, method := range []string{ipc.MethodSourcesList, ipc.MethodSourcesRuns, ipc.MethodAgentsManage, ipc.MethodCredentialsList} {
		f.fail = method
		_, err = Collect(t.Context(), f, instant)
		c.Assert(err, qt.ErrorIs, os.ErrPermission)
	}
	f.fail = ""
	f.sources.Metrics = nil
	_, err = Collect(t.Context(), f, instant)
	c.Assert(err, qt.IsNotNil)
	f.hello.Workspaces = nil
	_, err = Collect(t.Context(), f, instant)
	c.Assert(err, qt.IsNotNil)
}

func TestBundleIsPrivateAndExclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := filepath.Join(t.TempDir(), "support.json")
	c.Assert(Export("relative", nil), qt.IsNotNil)
	c.Assert(Export(path, make([]byte, maxBytes+1)), qt.IsNotNil)
	c.Assert(Export(path, make([]byte, maxBytes)), qt.IsNil)
	info, err := os.Stat(path)
	c.Assert(err, qt.IsNil)
	c.Assert(info.Mode().Perm(), qt.Equals, os.FileMode(0o600))
	c.Assert(Export(path, []byte(canary)), qt.ErrorIs, os.ErrExist)
	link := path + "-link"
	c.Assert(os.Symlink(path, link), qt.IsNil)
	c.Assert(errors.Is(Export(link, nil), os.ErrExist), qt.IsTrue)
}
