package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

func (e *env) process(want int) {
	e.c.Helper()
	n, err := e.svc.AdvanceEvidence(e.c.Context(), e.actor.Principal, e.ws)
	e.c.Assert(err, qt.IsNil)
	e.c.Assert(n, qt.Equals, want)
}

func (e *env) reading(target domain.EvidenceID) application.EvidenceWork {
	e.c.Helper()
	work := e.store.snapshot().collection.processing
	for id := range work {
		w := work[id]
		if w.Target.Evidence == target && !w.Superseded && w.Reason == "material" {
			return w
		}
	}
	e.c.Fatal("no current interpretation")
	return application.EvidenceWork{}
}

func TestEvidenceProcessingOnlyLatestStateAndCurrentDecision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	k := e.collect(e.conn, fake.Config{})
	k.put("a", "One", 1)
	k.put("b", "Two", 2)
	k.put("c", "Three", 3)
	k.ok(run{})
	e.process(0)
	e.clock.advance(application.ProcessingDebounce)
	e.process(3)
	a := k.evidence("a")
	c.Assert(e.reading(a.ID).Decision, qt.Equals, "capture")
	overview := func() application.ProcessingProgress {
		c.Helper()
		plan, err := e.svc.ListSourceOverview(t.Context(), e.actor, e.ws)
		c.Assert(err, qt.IsNil)
		return plan.Scopes[0].Processing
	}
	c.Assert(overview().PendingReconciliation, qt.Equals, 3)
	_, err := e.dismiss(k.pending("b"))
	c.Assert(err, qt.IsNil)
	before, err := e.accept(k.pending("c"))
	c.Assert(err, qt.IsNil)
	k.put("a", "Changed", 11)
	k.ok(run{})
	e.clock.advance(time.Minute)
	e.process(4)
	c.Assert(overview().Superseded, qt.Equals, 1)
	c.Assert(overview().PendingReconciliation, qt.Equals, 1)
	c.Assert(e.reading(k.evidence("c").ID).Task, qt.Equals, before.Task().ID())
	c.Assert(e.reading(k.evidence("b").ID).Result, qt.Equals, "dismissed")
	e.process(1)
	c.Assert(e.reading(a.ID).Result, qt.Equals, "proposal")
	c.Assert(e.reading(a.ID).Target.Revision, qt.Equals, domain.Revision(2))
	k.source.Delete(sourceAccount, sourceResource, "a", minute(21))
	k.ok(run{})
	e.clock.advance(time.Minute)
	e.process(1)
	e.process(1)
	c.Assert(overview().Reconciled, qt.Equals, 4)
	c.Assert(overview().PendingInterpretation, qt.Equals, 0)
	k.ok(run{resync: true})
	e.clock.advance(time.Hour)
	e.process(0)
}

func TestProcessingRuleChangeDoesNotRepeatRefreshOrOverwriteChoices(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	schedule := schedEnv{env: e.env, conn: e.k.conn}
	schedule.mustSet(0, hourly())
	e.active(flows.Refresh)
	e.k.put("ignored", "noise from the inbox", 11)
	e.k.put("request", "Send the notes", 12)
	e.k.ok(run{})
	e.clock.advance(time.Minute)
	e.process(3)
	seed := e.k.evidence("first").ID
	e.define(2, 3, flows.Propose)
	e.shadow(2, 4, seed)
	e.activate(2, 5)
	e.process(3)
	c.Assert(e.reading(seed).ReconciledAt.IsZero(), qt.IsTrue)
	e.process(3)
	c.Assert(e.reading(seed).RuleVersion, qt.Equals, int64(2))
	c.Assert(e.reading(e.k.evidence("ignored").ID).Result, qt.Equals, "no_action")
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 1)
	cmd := application.RefreshSource{
		Workspace: e.ws, Key: e.key(), Connection: e.k.conn.ID(), Resource: sourceResource,
		Reevaluate: "rule_changed",
	}
	result, err := e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Outcome, qt.Equals, application.OutcomeApplied)
	e.clock.advance(time.Minute)
	sub := e.subscribe("", 0)
	sub.Take()
	e.process(3)
	c.Assert(sub.Take(), qt.HasLen, 0)
	e.process(3)
	notices := sub.Take()
	c.Assert(notices, qt.HasLen, 1)
	c.Assert(notices[0].Changes, qt.HasLen, 1)
	c.Assert(e.store.snapshot().collection.proposals, qt.HasLen, 2)
	c.Assert(e.k.pending("request").Revision(), qt.Equals, domain.Revision(1))
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	e.clock.advance(time.Minute)
	e.process(0)
	for _, reason := range []string{"unknown", "review", "rule_changed"} {
		cmd.Key, cmd.Reevaluate = e.key(), reason
		if reason != "unknown" {
			cmd.GatherTask = e.taskID()
		}
		_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	cmd.GatherTask = domain.TaskID{}
	_, err = schedule.set(1, hourly(), 0, false)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestProcessingResolvesAliasesAndChecksConflictsWithoutChangingTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	root := k.acceptedIssue(issue("1", 1))
	member := k.acceptedIssue(issue("2", 2))
	root = e.mustUpdate(root, due("2026-12-10"))
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	before := e.current(root.ID())
	changed := issue("2", 12)
	changed.DueDate = "2026-12-15"
	k.add(changed)
	e.clock.advance(time.Minute)
	e.process(3)
	e.process(2)
	work := e.reading(k.evidence("2").ID)
	c.Assert(work.Task, qt.Equals, root.ID())
	c.Assert(work.TaskRevision, qt.Equals, before.Revision())
	c.Assert(work.Result, qt.Equals, "conflict")
	c.Assert(e.current(root.ID()), qt.Equals, before)
}

type failProcessingStore struct {
	application.Store
	deferErr error
}

type failProcessingTx struct {
	application.Tx
	deferErr error
}

var errWriteReading = errors.New("cannot save reading")

func (failProcessingTx) SaveProcessing(context.Context, *application.EvidenceWork, time.Time) error {
	return errWriteReading
}

func (f failProcessingTx) DeferProcessing(ctx context.Context, ws domain.WorkspaceID, id string, now time.Time) error {
	if f.deferErr != nil {
		return f.deferErr
	}
	return f.Tx.DeferProcessing(ctx, ws, id, now)
}

func (f failProcessingStore) Update(ctx context.Context, fn func(context.Context, application.Tx) error) error {
	return f.Store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		return fn(ctx, failProcessingTx{Tx: tx, deferErr: f.deferErr})
	})
}

func TestProcessingRollsBackOnFailureAndTriesLater(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	k.add(issue("1", 1))
	e.clock.advance(time.Minute)
	_, err := e.svc.AdvanceEvidence(t.Context(), e.principal(), e.ws)
	c.Assert(err, qt.IsNotNil)
	deferral := errors.New("cannot defer")
	for _, cause := range []error{deferral, nil} {
		svc := application.New(application.Config{
			Store: failProcessingStore{Store: e.store, deferErr: cause}, Clock: e.clock,
			IDs: e.seq, Lineage: lineage, Version: version, BuildID: buildID,
		})
		c.Cleanup(svc.Close)
		_, err = svc.AdvanceEvidence(t.Context(), e.actor.Principal, e.ws)
		c.Assert(err, qt.ErrorIs, errWriteReading)
		if cause != nil {
			c.Assert(err, qt.ErrorIs, cause)
		}
	}
	e.process(0)
	e.clock.advance(time.Minute)
	e.process(1)
	e.process(1)
}

func TestProcessingInvalidatesAReadingAfterRetentionRemoval(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	k.acceptedIssue(issue("1", 1))
	id := k.evidence("1").ID
	e.clock.advance(time.Minute)
	e.process(1)
	c.Assert(e.reading(id).Decision, qt.Equals, "capture")
	e.clock.advance(application.DefaultEvidenceRetention() + time.Hour)
	n, err := e.svc.PruneEvidence(t.Context(), e.actor.Principal, application.PruneEvidence{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 1)
	e.process(1)
	c.Assert(e.reading(id).Decision, qt.Equals, "unavailable")
	c.Assert(e.reading(id).ReconciledAt.IsZero(), qt.IsTrue)
	e.process(1)
	c.Assert(e.reading(id).Result, qt.Equals, "unavailable")
	e.process(0)
}

func TestProcessingNewReviewGroupSurvivesRechecking(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newFlowEnv(c)
	schedule := schedEnv{env: e.env, conn: e.k.conn}
	schedule.mustSet(0, hourly())
	e.active(flows.Refresh)
	e.k.put("release", "Check the release plan", 11)
	e.k.ok(run{})
	e.clock.advance(time.Minute)
	e.process(2)
	e.process(2)
	e.define(2, 3, flows.Group)
	e.shadow(2, 4, e.k.evidence("first").ID)
	e.activate(2, 5)
	for range 2 {
		cmd := application.RefreshSource{Workspace: e.ws, Key: e.key(), Connection: e.k.conn.ID(), Resource: sourceResource, Reevaluate: "review"}
		_, err := e.svc.RefreshSource(t.Context(), e.actor, cmd)
		c.Assert(err, qt.IsNil)
		e.clock.advance(time.Minute)
		e.process(2)
		e.process(2)
		page, err := e.svc.ListProposals(t.Context(), e.actor, application.ListProposals{Workspace: e.ws})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Proposals, qt.HasLen, 2)
		id := e.k.pending("release").ID()
		for i := range page.Proposals {
			item := &page.Proposals[i]
			if item.Proposal.ID() == id {
				c.Assert(item.ReviewGroup, qt.Equals, "releases")
			}
		}
	}
	c.Assert(e.runs(1), qt.HasLen, 1)
}

func TestProcessingOfEmptyScopeLeavesTheScheduleUnchanged(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newSchedEnv(c)
	e.mustSet(0, hourly())
	cmd := application.RefreshSource{Workspace: e.ws, Key: e.key(), Connection: e.conn.ID(), Resource: sourceResource, Reevaluate: "review"}
	res, err := e.svc.RefreshSource(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	e.clock.advance(time.Hour)
	e.process(0)
}

func TestProcessingClosedMemberRemainsAConflictOnTheOpenRoot(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	root := k.acceptedIssue(issue("1", 1))
	member := k.acceptedIssue(issue("2", 2))
	_, err := e.svc.MergeTasks(t.Context(), e.actor, e.identityPreview(root.ID(), member.ID(), true))
	c.Assert(err, qt.IsNil)
	before := e.current(root.ID())
	done := issue("2", 11)
	done.Status = contract.StatusDone
	k.add(done)
	e.clock.advance(time.Minute)
	e.process(3)
	e.process(2)
	work := e.reading(k.evidence("2").ID)
	c.Assert(work.Decision, qt.Equals, "closed")
	c.Assert(work.Task, qt.Equals, root.ID())
	c.Assert(work.TaskRevision, qt.Equals, before.Revision())
	c.Assert(work.Result, qt.Equals, "conflict")
	c.Assert(e.current(root.ID()), qt.Equals, before)
}
