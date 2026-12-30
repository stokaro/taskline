package core

import (
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Two independent stores see the same source and model responses. The full
// baseline explicitly reinterprets every item, even if it is unchanged.
// Provider usage and the clock are synthetic, the ledger and cache are real.
func TestRefreshCostAgainstFullReanalysis(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	incremental := measureRefresh(c, false)
	full := measureRefresh(c, true)
	c.Assert(incremental.Requests, qt.Equals, full.Requests)
	c.Assert(incremental.Requests, qt.Equals, 6)
	c.Assert(incremental.Material, qt.Equals, 5)
	c.Assert(incremental.Material, qt.Equals, full.Material)
	c.Assert(incremental.Hits, qt.Equals, 19)
	c.Assert(full.Hits, qt.Equals, 0)
	c.Assert(incremental.Calls, qt.Equals, 5)
	c.Assert(full.Calls, qt.Equals, 24)
	c.Assert(incremental.Lag, qt.Equals, full.Lag)
	c.Assert(incremental.Lag, qt.Equals, sourcePoll+sourceMinWait)
	t.Logf("taskline-refresh-v1 incremental %+v, full %+v", incremental, full)
}

type refreshReport struct {
	Requests, Material, Hits, Calls, Input, Output        int
	AcquisitionCalls, AcquisitionCharged, AnalysisCharged int64
	Lag                                                   time.Duration
}

func measureRefresh(c *qt.C, full bool) refreshReport {
	c.Helper()
	e := newProposalAnalysisEnv(c)
	ctx := c.Context()
	var report refreshReport
	e.claude.answer = func(call inference.Call) (inference.Response, error) {
		resp, err := analysisNoAction(call)
		resp.Usage.InputTokens = 40
		resp.Usage.OutputTokens = 7
		return resp, err
	}
	for cycle := range 6 {
		e.s.clock.advance(time.Hour)
		now := e.s.clock.Now()
		for i := range 4 {
			if cycle == 0 || cycle == 5 && i == 2 {
				e.s.source.Put(sourcesAccount, sourcesResource, fake.Object{
					ID: fmt.Sprintf("event-%d", i), Title: "Review", Body: fmt.Sprintf("Record %d, version %d", i, cycle), At: now.Add(-time.Minute),
				})
			}
		}
		next := e.scanner.pass(ctx)
		runs := e.s.runs()
		c.Assert(runs, qt.HasLen, cycle+1)
		changes := runs[0].Changes
		report.Material += changes
		e.s.clock.advance(next)
		next = e.scanner.pass(ctx)
		e.s.clock.advance(next)
		e.scanner.pass(ctx)
		overview, err := e.svc.ListSourceOverview(ctx, e.actor, e.ws)
		c.Assert(err, qt.IsNil)
		p := overview.Scopes[0].Processing
		c.Assert(p.Reconciled, qt.Equals, report.Material)
		c.Assert(p.OldestDirty.IsZero(), qt.IsTrue)
		if changes > 0 {
			report.Lag = max(report.Lag, p.ReconciledAt.Sub(now))
		}
		page, err := e.svc.ListProposals(ctx, e.actor, application.ListProposals{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Proposals, qt.HasLen, 4)
		before := len(e.claude.seen())
		for i := range page.Proposals {
			item := &page.Proposals[i]
			q := application.RouteTasks{
				Workspace: e.ws, Principal: e.actor.Principal, Model: "model-a", Endpoint: testEndpoint,
				Proposal: application.ProposalSelection{
					ID: item.Proposal.ID(), Revision: item.Proposal.Revision(),
					EvidenceRevision: item.Evidence.Revision,
				},
			}
			if full {
				q.Reanalysis = "review"
			}
			out := e.analyze(q)
			c.Assert(out.State, qt.Equals, ipc.AnalysisNoAction)
			if out.Attempts == 0 {
				report.Hits++
				c.Assert(out.ChargedTokens, qt.Equals, int64(0))
			}
		}
		if !full {
			c.Assert(len(e.claude.seen())-before, qt.Equals, changes)
		}
	}
	m, err := e.svc.SourceMetrics(ctx, e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	report.Requests = e.s.source.Requests()
	report.Calls = len(e.claude.seen())
	report.Input = report.Calls * 40
	report.Output = report.Calls * 7
	report.AcquisitionCalls, report.AcquisitionCharged, report.AnalysisCharged = m.AcquisitionAttempts, m.AcquisitionCharged, m.AnalysisCharged
	c.Assert(m.AcquisitionAttempts, qt.Equals, int64(0))
	c.Assert(m.AcquisitionCharged, qt.Equals, int64(0))
	c.Assert(m.AnalysisAttempts, qt.Equals, int64(report.Calls))
	c.Assert(m.AnalysisCharged, qt.Equals, int64(report.Input+report.Output))
	c.Assert(m.Pending, qt.Equals, int64(4))
	return report
}
