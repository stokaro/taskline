package sqlite_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

func activateTestFlow(c *qt.C, e *collectionEnv, evidence domain.EvidenceID, version int64, revision domain.Revision, effect string) {
	c.Helper()
	permission := ""
	if effect != "ignore" {
		permission = fmt.Sprintf("%q", effect)
	}
	var group string
	if effect == "group" {
		group = `,"value":"release-review"`
	}
	definition := fmt.Sprintf(`{"schema":1,"id":"source-filter","version":%d,"start":"act","permissions":[%s],
		"steps":[{"id":"act","op":%q%s}]}`, version, permission, effect, group)
	fixture := flows.Event{ID: "fixture", Evidence: "issue", Connection: "synthetic", Resource: "synthetic", Title: "Fixture"}
	cmd := application.FlowCommand{Workspace: e.ws, Key: e.f.key(), ID: "source-filter", Expected: revision, Version: version}
	_, err := e.svc.DefineFlow(bounded(c), e.owner, cmd, definition, fixture)
	c.Assert(err, qt.IsNil)
	cmd.Key, cmd.Expected = e.f.key(), revision+1
	_, err = e.svc.ShadowFlow(bounded(c), e.owner, cmd, evidence)
	c.Assert(err, qt.IsNil)
	cmd.Key, cmd.Expected = e.f.key(), revision+2
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
}

func TestFlowRefreshRequestsTheExistingScheduleOnce(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("anchor", "Previous request", 1)
	e.scan(c)
	activateTestFlow(c, e, e.proposals(c)[0].Evidence.ID, 1, 0, "refresh")
	_, err := e.svc.SetSourceSchedule(bounded(c), e.owner.Principal, application.SetSourceSchedule{
		Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource,
		Schedule: schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, Capability: e.access.Capability, Enabled: true,
	})
	c.Assert(err, qt.IsNil)
	e.put("first", "First new evidence", 11)
	e.put("second", "Second new evidence", 12)
	e.scan(c)
	overview, err := e.svc.ListSourceOverview(bounded(c), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(overview.Scopes, qt.HasLen, 1)
	c.Assert(overview.Scopes[0].Schedule.Dirty, qt.IsTrue)
	c.Assert(overview.Scopes[0].Schedule.Reason, qt.Equals, application.RefreshScheduled)
	c.Assert(overview.Scopes[0].Schedule.Revision, qt.Equals, domain.Revision(1))
	c.Assert(column[string](c, e.f.raw(), `SELECT outcome FROM flow_evaluations ORDER BY outcome`), qt.DeepEquals,
		[]string{"refresh_pending", "refresh_requested"})
	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"Previous request"})
}

func TestSelectedFlowUsesStoredScopeAndEvidenceRevisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("anchor", "A previous proposal", 1)
	e.scan(c)
	seed := e.proposals(c)[0].Evidence
	activateTestFlow(c, e, seed.ID, 1, 0, "ignore")
	wrong := application.FlowScope{Workspace: e.ws, Connection: e.conn.ID(), Resource: "another resource"}
	c.Assert(e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		_, found, err := tx.ActiveFlowForScope(ctx, wrong)
		c.Assert(found, qt.IsFalse)
		return err
	}), qt.IsNil)

	e.put("ignored", "Ignore this request", 11)
	e.scan(c)
	c.Assert(titlesOf(e.proposals(c)), qt.DeepEquals, []string{"A previous proposal"})
	replayed := e.resync(c)
	c.Assert(replayed, qt.HasLen, 2)
	for _, item := range replayed {
		c.Assert(item.Change, qt.Equals, contract.ChangeNone)
	}
	c.Assert(column[string](c, e.f.raw(), `SELECT outcome FROM flow_evaluations`), qt.DeepEquals, []string{"ignored"})

	e.f.clock.advance(time.Minute)
	activateTestFlow(c, e, seed.ID, 2, 3, "propose")
	e.put("reviewed", "Review the new request", 31)
	e.scan(c)
	got := titlesOf(e.proposals(c))
	c.Assert(got, qt.DeepEquals, []string{"A previous proposal", "Review the new request"})
	c.Assert(column[string](c, e.f.raw(), `SELECT outcome FROM flow_evaluations ORDER BY version`), qt.DeepEquals,
		[]string{"ignored", "capture"})
	c.Assert(column[int](c, e.f.raw(), `SELECT length(json_extract(proof, '$.rule_hash')) FROM flow_evaluations`),
		qt.DeepEquals, []int{64, 64})
	runs, err := e.svc.ListFlowEvaluations(bounded(c), e.owner, e.ws, "source-filter", 1)
	c.Assert(err, qt.IsNil)
	c.Assert(runs, qt.HasLen, 1)
	c.Assert(runs[0].Scope.Connection, qt.Equals, e.conn.ID())
	c.Assert(runs[0].Proof.Resource, qt.Equals, e.resource)
	c.Assert(runs[0].Revision, qt.Equals, domain.Revision(1))
	c.Assert(runs[0].Proof.InputHash, qt.HasLen, 64)
	c.Assert(runs[0].Outcome, qt.Equals, application.FlowCapture)
	c.Assert(taskTitles(c, e.f.path), qt.HasLen, 0)
}

func TestFlowGroupsOnlyTheCurrentProposalRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	e.put("anchor", "Previous request", 1)
	e.scan(c)
	seed := e.proposals(c)[0].Evidence
	activateTestFlow(c, e, seed.ID, 1, 0, "group")
	e.put("release", "Review the release", 11)
	e.scan(c)
	groups := func() map[string]string {
		out := map[string]string{}
		proposals := e.proposals(c)
		for i := range proposals {
			proposal := &proposals[i]
			out[proposal.Evidence.Title] = proposal.ReviewGroup
		}
		return out
	}
	c.Assert(groups(), qt.DeepEquals, map[string]string{"Previous request": "", "Review the release": "release-review"})

	activateTestFlow(c, e, seed.ID, 2, 3, "propose")
	e.put("release", "Review the rescheduled release", 21)
	e.scan(c)
	c.Assert(groups(), qt.DeepEquals, map[string]string{"Previous request": "", "Review the rescheduled release": ""})
}
