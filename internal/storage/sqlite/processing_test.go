package sqlite_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
)

func processingEnv(c *qt.C) *collectionEnv {
	c.Helper()
	e := newCollectionEnv(c, fake.Config{})
	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Minute}, 0)
	return e
}

func (e *collectionEnv) processing(c *qt.C) application.ProcessingProgress {
	c.Helper()
	overview, err := e.svc.ListSourceOverview(bounded(c), e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	return overview.Scopes[0].Processing
}

func (e *collectionEnv) advanceProcessing(c *qt.C, want int) {
	c.Helper()
	count, err := e.svc.AdvanceEvidence(bounded(c), e.owner.Principal, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(count, qt.Equals, want)
}

func (e *collectionEnv) recheck(reason string) application.RefreshSource {
	return application.RefreshSource{Workspace: e.ws, Key: e.f.key(), Connection: e.conn.ID(), Resource: e.resource, Reevaluate: reason}
}

func TestProcessingSeparatesCheckpointsAndFencesSupersededEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("change", "First", 1)
	e.scan(c)
	e.advanceProcessing(c, 0)
	c.Assert(e.processing(c).PendingInterpretation, qt.Equals, 1)
	e.f.clock.advance(application.ProcessingDebounce)
	e.advanceProcessing(c, 1)
	current := e.processing(c)
	c.Assert(current.PendingInterpretation, qt.Equals, 0)
	c.Assert(current.PendingReconciliation, qt.Equals, 1)
	c.Assert(current.ReconciledAt.IsZero(), qt.IsTrue)
	c.Assert(current.InterpretedAt, qt.Equals, e.f.clock.Now().Add(-time.Millisecond))
	assertContextSeenRestores(c, e.provenanceEnv)
	e.put("change", "Second", 2)
	e.scan(c)
	e.put("change", "Third", 3)
	e.scan(c)
	e.f.clock.advance(application.ProcessingDebounce)
	e.advanceProcessing(c, 3)
	current = e.processing(c)
	c.Assert(current.Superseded, qt.Equals, 2)
	c.Assert(current.PendingReconciliation, qt.Equals, 1)
	c.Assert(current.Reconciled, qt.Equals, 0)
	c.Assert(current.OldestDirty.IsZero(), qt.IsFalse)
	assertContextSeenRestores(c, e.provenanceEnv)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	current = e.processing(c)
	c.Assert(current.Interpreted, qt.Equals, 2)
	c.Assert(current.Reconciled, qt.Equals, 1)
	c.Assert(current.ReconciledAt, qt.Equals, e.f.clock.Now().Add(-time.Millisecond))
	c.Assert(current.OldestDirty.IsZero(), qt.IsTrue)
	c.Assert(column[string](c, e.f.raw(), "SELECT result FROM source_interpretations WHERE result IS NOT NULL"),
		qt.DeepEquals, []string{"proposal"})
	e.resync(c)
	e.f.clock.advance(time.Hour)
	e.advanceProcessing(c, 0)
	c.Assert(e.processing(c), qt.Equals, current)
	c.Assert(e.proposals(c), qt.HasLen, 1)
}

func TestLocalRecheckIsBoundedCoalescedAndPreservesTerminalDecisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("dismiss", "Unrelated", 1)
	e.put("keep", "Relevant", 2)
	e.scan(c)
	proposals := e.proposals(c)
	p := proposals[0].Proposal
	_, err := e.svc.DismissProposal(bounded(c), e.owner, application.DismissProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	p = proposals[1].Proposal
	result, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	e.advanceProcessing(c, 2)
	saved := e.position(c)
	before := e.schedules(c)[0]
	check := e.recheck("review")
	_, err = e.svc.RefreshSource(bounded(c), e.owner, check)
	c.Assert(err, qt.IsNil)
	replay, err := e.svc.RefreshSource(bounded(c), e.owner, check)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	_, err = e.svc.RefreshSource(bounded(c), e.owner, e.recheck("rule_changed"))
	c.Assert(err, qt.IsNil)
	c.Assert(e.processing(c).PendingInterpretation, qt.Equals, 2)
	c.Assert(e.position(c), qt.DeepEquals, saved)
	c.Assert(e.schedules(c)[0], qt.Equals, before)
	check.Reevaluate = "rule_changed"
	_, err = e.svc.RefreshSource(bounded(c), e.owner, check)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	e.advanceProcessing(c, 2)
	c.Assert(e.processing(c).Reconciled, qt.Equals, 4)
	c.Assert(e.proposals(c), qt.HasLen, 0)
	c.Assert(column[string](c, e.f.raw(), "SELECT result FROM source_interpretations WHERE reason='review' ORDER BY result"),
		qt.DeepEquals, []string{"dismissed", "linked"})
	c.Assert(readTaskWithReview(c, e.provenanceEnv, result.Task().ID()).Task, qt.Equals, result.Task())
	check = e.recheck("typo")
	_, err = e.svc.RefreshSource(bounded(c), e.owner, check)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	check = e.recheck("review")
	check.GatherTask = result.Task().ID()
	_, err = e.svc.RefreshSource(bounded(c), e.owner, check)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestPoisonedProcessingCannotStarveAnotherTarget(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("one", "Work", 1)
	e.put("two", "More work", 2)
	e.scan(c)
	_, err := e.f.raw().ExecContext(bounded(c), `UPDATE effect_outbox SET payload='{}'
 WHERE id=(SELECT id FROM effect_outbox WHERE kind='source.evidence_changed' ORDER BY id LIMIT 1)`)
	c.Assert(err, qt.IsNil)
	for i := range 3 {
		e.f.clock.advance(time.Minute)
		n, advanceErr := e.svc.AdvanceEvidence(bounded(c), e.owner.Principal, e.ws)
		c.Assert(advanceErr, qt.IsNotNil)
		c.Assert(n, qt.Equals, min(2, 3-i))
	}
	c.Assert(column[int](c, e.f.raw(), "SELECT attempts FROM effect_outbox WHERE state='failed'"), qt.DeepEquals, []int{3})
	c.Assert(e.processing(c).Reconciled, qt.Equals, 1)
	e.f.clock.advance(time.Hour)
	e.advanceProcessing(c, 0)
}

func TestProcessingBatchBoundAndConcurrentConsumers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	for i := range application.RecheckBatch + 1 {
		e.put(strconv.Itoa(i), "Task", i+1)
	}
	e.scan(c)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, application.ProcessingBatch)
	ctx := bounded(c)
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := e.svc.AdvanceEvidence(ctx, e.owner.Principal, e.ws); errs <- err }()
	}
	c.Assert(<-errs, qt.IsNil)
	c.Assert(<-errs, qt.IsNil)
	for range 5 {
		_, err := e.svc.AdvanceEvidence(ctx, e.owner.Principal, e.ws)
		c.Assert(err, qt.IsNil)
	}
	c.Assert(e.processing(c).Reconciled, qt.Equals, application.RecheckBatch+1)
	_, err := e.svc.RefreshSource(ctx, e.owner, e.recheck("review"))
	c.Assert(err, qt.IsNil)
	c.Assert(e.processing(c).PendingInterpretation, qt.Equals, application.RecheckBatch)
}

func activateProcessingRule(c *qt.C, e *collectionEnv, target domain.EvidenceID, version int64, op string) {
	c.Helper()
	fixture := flows.Event{ID: "event", Evidence: "item", Connection: "synthetic", Resource: "synthetic", Title: "Fixture"}
	definition := fmt.Sprintf(`{"schema":1,"id":"review","version":%d,"start":"act","permissions":["propose"],
    "steps":[{"id":"act","op":%q}]}`, version, op)
	cmd := application.FlowCommand{
		Workspace: e.ws, Key: e.f.key(), ID: "review",
		Expected: domain.Revision((version - 1) * 3), Version: version,
	}
	_, err := e.svc.DefineFlow(bounded(c), e.owner, cmd, definition, fixture)
	c.Assert(err, qt.IsNil)
	cmd.Key, cmd.Expected = e.f.key(), cmd.Expected+1
	_, err = e.svc.ShadowFlow(bounded(c), e.owner, cmd, target)
	c.Assert(err, qt.IsNil)
	cmd.Key, cmd.Expected = e.f.key(), cmd.Expected+1
	_, err = e.svc.ActivateFlow(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
}

func TestRuleSwitchRefusesStaleProcessingAndReconsidersIgnoredEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("seed", "Seed", 1)
	e.scan(c)
	id := e.proposals(c)[0].Evidence.ID
	activateProcessingRule(c, e, id, 1, "ignore")
	e.put("later", "Later", 2)
	e.scan(c)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	activateProcessingRule(c, e, id, 2, "propose")
	e.advanceProcessing(c, 2)
	c.Assert(e.processing(c).Reconciled, qt.Equals, 0)
	e.advanceProcessing(c, 2)
	c.Assert(e.proposals(c), qt.HasLen, 1)
	_, err := e.svc.RefreshSource(bounded(c), e.owner, e.recheck("rule_changed"))
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	e.advanceProcessing(c, 2)
	c.Assert(e.proposals(c), qt.HasLen, 2)
	assertContextSeenRestores(c, e.provenanceEnv)
	c.Assert(e.processing(c).Reconciled, qt.Equals, 4)
}

func TestProcessingRetryReportsAndClearsBlockedWork(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("one", "Work", 1)
	e.scan(c)
	ctx := bounded(c)
	_, err := e.f.raw().ExecContext(ctx, `CREATE TRIGGER fail_processing BEFORE INSERT ON source_interpretations
 BEGIN SELECT RAISE(ABORT,'synthetic failure'); END`)
	c.Assert(err, qt.IsNil)
	for i := range 3 {
		e.f.clock.advance(time.Minute)
		n, processErr := e.svc.AdvanceEvidence(ctx, e.owner.Principal, e.ws)
		c.Assert(processErr, qt.IsNotNil)
		c.Assert(n, qt.Equals, 1)
		p := e.processing(c)
		c.Assert(p.OldestDirty.IsZero(), qt.IsFalse)
		c.Assert(p.Deferred == 1, qt.Equals, i < 2)
		c.Assert(p.Blocked == 1, qt.Equals, i == 2)
		e.advanceProcessing(c, 0)
	}
	_, err = e.f.raw().ExecContext(ctx, "DROP TRIGGER fail_processing")
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RefreshSource(ctx, e.owner, e.recheck("review"))
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	c.Assert(e.processing(c).Blocked, qt.Equals, 1)
	e.advanceProcessing(c, 1)
	p := e.processing(c)
	c.Assert(p.Blocked, qt.Equals, 0)
	c.Assert(p.OldestDirty.IsZero(), qt.IsTrue)
	c.Assert(p.Reconciled, qt.Equals, 1)
	assertContextSeenRestores(c, e.provenanceEnv)
}

func TestProcessingForgetsAPurgedTaskAndKeepsTheDecision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("ticket", "Check renewal", 1)
	e.scan(c)
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: e.proposals(c)[0].Proposal.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	e.advanceProcessing(c, 1)
	c.Assert(column[string](c, e.f.raw(), "SELECT task_id FROM source_interpretations"), qt.DeepEquals, []string{task.ID().String()})
	e.transition(c, task.ID(), task.Revision(), domain.ActionDelete)
	e.f.clock.advance(application.DefaultRetention())
	purged, err := e.svc.PurgeDeleted(bounded(c), e.owner.Principal, application.DefaultRetention())
	c.Assert(err, qt.IsNil)
	c.Assert(purged.Tasks, qt.Equals, 1)
	c.Assert(column[string](c, e.f.raw(), `SELECT result FROM source_interpretations
 WHERE task_id IS NULL AND task_revision IS NULL`), qt.DeepEquals, []string{"no_action"})
	assertContextSeenRestores(c, e.provenanceEnv)
	e.put("ticket", "Updated renewal", 11)
	e.resync(c)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	e.advanceProcessing(c, 1)
	c.Assert(e.proposals(c), qt.HasLen, 0)
	c.Assert(e.proposals(c, domain.ProposalAccepted)[0].Proposal.Task().IsZero(), qt.IsTrue)
}

func TestRuleRecheckDuringMaterialProcessingRetainsExplicitIntent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("seed", "Seed", 1)
	e.scan(c)
	seed := e.proposals(c)[0].Evidence.ID
	activateProcessingRule(c, e, seed, 1, "ignore")
	e.put("later", "Later", 2)
	e.scan(c)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	activateProcessingRule(c, e, seed, 2, "propose")
	explicit := e.recheck("rule_changed")
	for _, cmd := range []application.RefreshSource{explicit, e.recheck("review"), explicit} {
		_, err := e.svc.RefreshSource(bounded(c), e.owner, cmd)
		c.Assert(err, qt.IsNil)
	}
	p := e.processing(c)
	c.Assert(p.PendingReconciliation, qt.Equals, 2)
	c.Assert(p.PendingInterpretation, qt.Equals, 2)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 4)
	e.advanceProcessing(c, 4)
	e.advanceProcessing(c, 0)
	c.Assert(e.proposals(c), qt.HasLen, 2)
	c.Assert(e.processing(c).Reconciled, qt.Equals, 4)
	c.Assert(column[string](c, e.f.raw(), "SELECT outcome FROM flow_evaluations ORDER BY version"),
		qt.DeepEquals, []string{"ignored", "capture"})
}

func TestProcessingChecksDebounceAgainAtClaim(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("burst", "Pending", 1)
	e.scan(c)
	now := e.f.clock.Now()
	ready := now.Add(application.ProcessingDebounce)
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		pending, err := tx.DueEvidence(ctx, e.ws, now, 1)
		c.Assert(err, qt.IsNil)
		c.Assert(pending, qt.HasLen, 0)
		due, err := tx.DueEvidence(ctx, e.ws, ready, 1)
		c.Assert(err, qt.IsNil)
		c.Assert(due, qt.HasLen, 1)
		_, ok, err := tx.EvidenceWork(ctx, e.ws, due[0], now)
		c.Assert(err, qt.IsNil)
		c.Assert(ok, qt.IsFalse)
		_, ok, err = tx.EvidenceWork(ctx, e.ws, due[0], ready)
		c.Assert(err, qt.IsNil)
		c.Assert(ok, qt.IsTrue)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

func TestRecheckUninterpretedFirst(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("first", "Already reviewed", 1)
	e.scan(c)
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	e.put("second", "Not reviewed", 2)
	changes := e.scan(c)
	c.Assert(changes, qt.HasLen, 1)
	scope := application.FlowScope{Workspace: e.ws, Connection: e.conn.ID(), Resource: e.resource}
	err := e.s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) error {
		got, err := tx.RecheckTargets(ctx, scope, 1)
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.HasLen, 1)
		c.Assert(got[0].Evidence, qt.Equals, changes[0].Evidence)
		return nil
	})
	c.Assert(err, qt.IsNil)
}

func TestRecordFullLengthVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	var id, version []rune
	for i := range 500 {
		id = append(id, rune(0x20000+i*13))
		version = append(version, rune(0x23000+i*17))
	}
	err := e.s.Update(bounded(c), func(ctx context.Context, tx application.Tx) error {
		for _, value := range []string{string(version), string(id), string(version)} {
			err := tx.RecordEvidenceVersion(ctx, e.ws, e.conn.ID(), string(id), value, e.f.clock.Now())
			c.Assert(err, qt.IsNil)
			seen, err := tx.EvidenceVersionSeen(ctx, e.ws, e.conn.ID(), string(id), value)
			c.Assert(err, qt.IsNil)
			c.Assert(seen, qt.IsTrue)
		}
		return nil
	})
	c.Assert(err, qt.IsNil)
}
