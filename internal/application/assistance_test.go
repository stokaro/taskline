package application_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestFeedbackDecisionBounds(t *testing.T) {
	t.Parallel()
	for _, d := range []application.FeedbackDecision{
		{Action: "suppress"},
		{Action: "restore", Reason: "Seen elsewhere"},
		{Action: "defer", DeferSeconds: 1},
		{Action: "defer", DeferSeconds: 2592000, Reason: strings.Repeat("x", 200)},
	} {
		qt.Check(t, d.Check(), qt.IsNil)
	}
	for _, d := range []application.FeedbackDecision{
		{Action: "hold"},
		{Action: "suppress", DeferSeconds: 1},
		{Action: "restore", DeferSeconds: 1},
		{Action: "defer"},
		{Action: "defer", DeferSeconds: -1},
		{Action: "defer", DeferSeconds: 2592001},
		{Action: "restore", Reason: " padded "},
		{Action: "suppress", Reason: strings.Repeat("x", 201)},
	} {
		qt.Check(t, d.Check(), qt.ErrorIs, domain.ErrValidation)
	}
}

func TestFeedbackFollowsAnExposedBatchWithoutMarkingItSeen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	e.mustRecord(target, fact("Ask Sam"))
	e.mustRecord(target, fact("Confirm delivery"))
	changes := e.unseen(target, 2).Changes
	first, second := changes[0].Change.Sequence, changes[1].Change.Sequence
	cmd := application.ContextFeedback{
		Workspace: e.ws, Key: e.key(), Target: target, ChangeIDs: []int64{second, first},
		Decision: application.FeedbackDecision{Action: "defer", DeferSeconds: 60, Reason: "Check after lunch"},
	}
	res, err := e.svc.RecordContextFeedback(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	receipt, ok := res.Entity.(application.ContextSeenEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(receipt.Marked, qt.Equals, 0)
	c.Assert(receipt.ChangeIDs, qt.DeepEquals, []int64{first, second})
	change := e.lastAudit().Affected[0]
	c.Assert(change.After, qt.Equals, change.Before+1)
	c.Assert(receipt.Revision, qt.Equals, change.After)
	c.Assert(receipt.Revision, qt.Equals, domain.Revision(e.store.snapshot().seq[e.ws]))
	c.Assert(e.unseen(target, 2).Changes, qt.HasLen, 0)
	e.clock.advance(59 * time.Second)
	cmd.ChangeIDs = []int64{first, second}
	replay, err := e.svc.RecordContextFeedback(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(e.unseen(target, 2).Changes, qt.HasLen, 0)
	e.clock.advance(time.Second)
	c.Assert(e.unseen(target, 2).Changes, qt.HasLen, 2)
	cmd.Key = e.key()
	cmd.ChangeIDs = []int64{first, second + 1}
	_, err = e.svc.RecordContextFeedback(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.unseen(target, 2).Changes, qt.HasLen, 2)
	cmd.Target = domain.ContextTarget{}
	_, err = e.svc.RecordContextFeedback(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestGatherUsesTheSavedTaskAndRechecksTheRefresh(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	task := e.taskID()
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: task, Title: "Check with the supplier",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.conn.Organization()},
	})
	c.Assert(err, qt.IsNil)
	scopes := func() application.SourceOverview {
		c.Helper()
		plan, readErr := e.svc.GatherSources(t.Context(), e.actor, e.ws, task)
		c.Assert(readErr, qt.IsNil)
		return plan
	}
	s, err := e.set(0, hourly(), 0, false)
	c.Assert(err, qt.IsNil)
	c.Assert(scopes().Scopes, qt.HasLen, 0)
	e.mustSet(s.Revision, hourly())
	plan := scopes()
	c.Assert(plan.Scopes, qt.HasLen, 1)
	c.Assert(plan.Connections, qt.HasLen, 1)
	c.Assert(plan.Connections[0].ID(), qt.Equals, e.conn.ID())
	c.Assert(plan.Scopes[0].Schedule.Resource, qt.Equals, sourceResource)
	cmd := application.RefreshSource{Workspace: e.ws, Connection: e.conn.ID(), Resource: sourceResource, GatherTask: task, Key: e.key()}
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	source := "source/" + e.conn.ID().String()
	pref := application.SetAssistance{Workspace: e.ws, Key: e.key(), Excluded: []string{source}}
	changed, err := e.svc.SetAssistance(t.Context(), e.actor, pref)
	c.Assert(err, qt.IsNil)
	c.Assert(changed.Affected[0].ID, qt.Equals, e.ws.String())
	c.Assert(changed.Entity, qt.DeepEquals, application.AssistancePolicy{Workspace: e.ws.String(), Revision: 1, Excluded: []string{source}})
	c.Assert(scopes().Scopes, qt.HasLen, 0)
	cmd.Key = e.key()
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	pref.Key = e.key()
	_, err = e.svc.SetAssistance(t.Context(), e.actor, pref)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	pref.Expected, pref.Excluded = 1, nil
	_, err = e.svc.SetAssistance(t.Context(), e.actor, pref)
	c.Assert(err, qt.IsNil)
	c.Assert(scopes().Scopes, qt.HasLen, 1)
	beta := e.createOrg("Beta").ID()
	_, err = e.assignOrg(e.actor, task, 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: beta})
	c.Assert(err, qt.IsNil)
	c.Assert(scopes().Scopes, qt.HasLen, 0)
	cmd.Key = e.key()
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	cmd.Key, cmd.GatherTask = e.key(), e.taskID()
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.GatherSources(t.Context(), e.actor, e.ws, cmd.GatherTask)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestReusableSelectionIsBoundToOneSourceAndMaterialVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues(issue("1", 1))
	src := contract.Source{
		Workspace: e.ws, Connection: k.conn.ID(), Owner: e.actor.Principal,
		Organization: k.conn.Organization(), Provider: "github", Account: sourceAccount, Resource: sourceResource,
	}
	ev := k.evidence("1")
	row := ev.Observation
	reuse := func(record application.Evidence, observation contract.Observation) bool {
		c.Helper()
		e.store.mu.Lock()
		e.store.state.collection.evidence[record.ID] = record
		e.store.mu.Unlock()
		got, err := e.svc.ReusableSelections(t.Context(), src, []contract.Observation{observation})
		c.Assert(err, qt.IsNil)
		return got[0]
	}
	c.Assert(reuse(ev, row), qt.IsFalse)
	ev.Engine = domain.EngineAgentCLI
	c.Assert(reuse(ev, row), qt.IsTrue)
	edited := row
	edited.URL += "/new"
	c.Assert(reuse(ev, edited), qt.IsFalse)
	deleted := row
	deleted.Deleted = true
	c.Assert(reuse(ev, deleted), qt.IsFalse)
	missing := ev
	missing.State = application.EvidenceMissing
	c.Assert(reuse(missing, row), qt.IsFalse)
	other := ev
	other.Resource = "acme/jobs"
	c.Assert(reuse(other, row), qt.IsFalse)
	_, err := e.svc.ReusableSelections(t.Context(), src, make([]contract.Observation, contract.MaxPageItems))
	c.Assert(err, qt.IsNil)
	_, err = e.svc.ReusableSelections(t.Context(), src, make([]contract.Observation, contract.MaxPageItems+1))
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	src.Account = "other"
	_, err = e.svc.ReusableSelections(t.Context(), src, nil)
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	src.Resource = "other"
	_, err = e.svc.ReusableSelections(t.Context(), src, nil)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestMetricsPropagateReadAndMembershipFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	_, err := e.svc.SourceMetrics(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.ErrorMatches, "metrics need the SQLite aggregates")
	_, err = e.svc.SourceMetrics(t.Context(), e.actor, e.workspace())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}
