package sqlite_test

import (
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

func TestContextSeenAcknowledgesOnlyWhatWasExposed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Prepare the project briefing")
	other := reviewTask(c, e, "Other context")
	target := domain.TaskContext(task.ID())
	initial := recordContextChange(c, e, target, domain.ContextItem{}, "The review is on Thursday.")
	first := changesOfContext(c, e, target)
	c.Assert(first.Changes, qt.HasLen, 1)
	id := first.Changes[0].Change.Sequence
	same(c, changesOfContext(c, e, target), first)

	formatted := recordContextChange(c, e, target, initial, "The review is on\nThursday.")
	c.Assert(formatted.Revision, qt.Equals, initial.Revision+1)
	same(c, changesOfContext(c, e, target), first)
	newer := recordContextChange(c, e, target, formatted, "The review moved to Friday.")
	boundedPage := changesOfContext(c, e, target)
	c.Assert(boundedPage.More, qt.IsTrue)
	c.Assert(boundedPage.Changes[0].Change.Sequence, qt.Equals, id)

	cmd := application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{id, id + 1}}
	_, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the off-page change was not exposed"))
	c.Assert(changesOfContext(c, e, target).Changes[0].Change.Sequence, qt.Equals, id)

	cmd = application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: domain.TaskContext(other.ID()), ChangeIDs: []int64{id}}
	_, err = e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an exposure belongs to its original context"))

	cmd = application.MarkContextSeen{Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{id}}
	marked, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(marked.Outcome, qt.Equals, application.OutcomeApplied)
	replay, err := e.svc.MarkContextSeen(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)

	assertContextSeenRestores(c, e)
	left := changesOfContext(c, e, target)
	c.Assert(left.Changes, qt.HasLen, 1)
	c.Assert(left.Changes[0].Change.Sequence > id, qt.IsTrue)
	c.Assert(left.Changes[0].View.Item.Revision, qt.Equals, newer.Revision)
	c.Assert(left.Changes[0].View.Item.Statement.Text, qt.Equals, "The review moved to Friday.")
	c.Assert(left.More, qt.IsFalse)
	c.Assert(readTaskWithReview(c, e, task.ID()).Task.Revision(), qt.Equals, task.Revision())
}

func TestContextSourceRevisionIsASeparateUnseenChange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	task := reviewTask(c, e.provenanceEnv, "Review the supplier plan")
	target := domain.TaskContext(task.ID())
	other := domain.TaskContext(reviewTask(c, e.provenanceEnv, "Another project").ID())
	e.put("a", "Review date December 10", 1)
	e.put("b", "Delivery owner assigned", 2)
	e.scan(c)
	item := recordSourceContextItem(c, e, "a", "The review is December 10.", target)
	recordSourceContextItem(c, e, "b", "The delivery owner was chosen.", other)
	seen := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(seen.CoverageIncomplete, qt.IsTrue)
	markOnlyContextChange(c, e.provenanceEnv, target, seen)
	markOnlyContextChange(c, e.provenanceEnv, other, changesOfContext(c, e.provenanceEnv, other))

	e.setSchedule(c, 0, schedule.Schedule{Kind: schedule.KindInterval, Every: time.Hour}, 0)
	run := e.claimRun(c)
	reading := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(reading.Changes, qt.HasLen, 0)
	c.Assert(reading.CoverageIncomplete, qt.IsTrue)
	_, err := e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: application.RunOutcome{Pages: 1},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Gaps[0].Reason, qt.Equals, "interpreting")
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 2)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Gaps[0].Reason, qt.Equals, "reconciling")
	e.advanceProcessing(c, 2)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).CoverageIncomplete, qt.IsFalse)

	e.put("a", "Review date December 12", 11)
	e.scan(c)
	change := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(change.Changes, qt.HasLen, 1)
	row := change.Changes[0]
	ref := item.Statement.Evidence[0]
	c.Assert(row.Change.Source, qt.Equals, domain.EvidenceRef{Evidence: ref.Evidence, Revision: ref.Revision + 1})
	c.Assert(row.SourceURL, qt.Not(qt.Equals), "")
	same(c, row.View.Item, item)
	c.Assert(row.View.Verification, qt.Equals, application.ContextVerificationDue)
	c.Assert(changesOfContext(c, e.provenanceEnv, other).Changes, qt.HasLen, 0)
	markOnlyContextChange(c, e.provenanceEnv, target, change)
	e.scan(c)
	c.Assert(changesOfContext(c, e.provenanceEnv, target).Changes, qt.HasLen, 0)

	e.source.Delete(e.account, e.resource, "a", sourceMinute(21))
	e.scan(c)
	assertContextSeenRestores(c, e.provenanceEnv)
	deleted := changesOfContext(c, e.provenanceEnv, target)
	c.Assert(deleted.CoverageIncomplete, qt.IsTrue)
	c.Assert(deleted.Changes, qt.HasLen, 1)
	c.Assert(deleted.Changes[0].Change.Source.Revision, qt.Equals, ref.Revision+2)
	c.Assert(deleted.Changes[0].View.Verification, qt.Equals, application.ContextVerificationUnknown)
	c.Assert(readTaskWithReview(c, e.provenanceEnv, task.ID()).Task.Revision(), qt.Equals, task.Revision())
}

func markOnlyContextChange(c *qt.C, e *provenanceEnv, target domain.ContextTarget, page application.ContextChangePage) {
	c.Helper()
	c.Assert(page.Changes, qt.HasLen, 1)
	_, err := e.svc.MarkContextSeen(bounded(c), e.owner, application.MarkContextSeen{
		Workspace: e.ws, Key: e.f.key(), Target: target, ChangeIDs: []int64{page.Changes[0].Change.Sequence},
	})
	c.Assert(err, qt.IsNil)
}

func recordContextChange(c *qt.C, e *provenanceEnv, target domain.ContextTarget, before domain.ContextItem, text string,
) domain.ContextItem {
	c.Helper()
	res, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target, ID: before.ID, Expected: before.Revision,
		Statement: domain.ContextStatement{Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: text},
	})
	c.Assert(err, qt.IsNil)
	item, ok := res.Entity.(application.ContextItemEntity)
	c.Assert(ok, qt.IsTrue)
	return item.Item
}

func changesOfContext(c *qt.C, e *provenanceEnv, scope domain.ContextTarget) application.ContextChangePage {
	c.Helper()
	page, err := e.svc.ListContextChanges(bounded(c), e.owner, application.ContextChangeQuery{Workspace: e.ws, Target: scope, Limit: 1})
	c.Assert(err, qt.IsNil)
	return page
}

func assertContextSeenRestores(c *qt.C, e *provenanceEnv) {
	c.Helper()
	backup := filepath.Join(c.TempDir(), "context-seen.sqlite")
	backUp(c, e.s, backup)
	_, manifest := export(c, e.s)
	c.Assert(e.s.Close(), qt.IsNil)
	got, err := sqlite.Restore(bounded(c), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(got.Manifest.Tables, qt.DeepEquals, manifest.Tables)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
}

func TestFeedbackNeverAcknowledgesChangesOrHidesLaterEvidence(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	task := reviewTask(c, e, "Review the rollout")
	target := domain.TaskContext(task.ID())
	item := recordContextChange(c, e, target, domain.ContextItem{}, "Review on Friday")
	id := changesOfContext(c, e, target).Changes[0].Change.Sequence
	held := func() application.ContextChangePage {
		c.Helper()
		page, err := e.svc.ListContextChanges(bounded(c), e.owner, application.ContextChangeQuery{Workspace: e.ws, Target: target, Held: true})
		c.Assert(err, qt.IsNil)
		return page
	}
	cmd := application.ContextFeedback{
		Workspace: e.ws, Target: target, Key: e.f.key(), ChangeIDs: []int64{id, id + 1},
		Decision: application.FeedbackDecision{Action: "defer", DeferSeconds: 3600, Reason: "After lunch"},
	}
	_, err := e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(held().Changes, qt.HasLen, 0)
	cmd.Key, cmd.ChangeIDs = e.f.key(), []int64{id}
	_, err = e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	e.f.clock.advance(59 * time.Minute)
	replay, err := e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Replayed, qt.IsTrue)
	c.Assert(changesOfContext(c, e, target).Changes, qt.HasLen, 0)
	deferred := held().Changes
	c.Assert(deferred, qt.HasLen, 1)
	c.Assert(deferred[0].Change.Feedback, qt.Equals, "defer")
	c.Assert(deferred[0].Change.FeedbackReason, qt.Equals, "After lunch")
	remaining := deferred[0].Change.DeferredUntil.Sub(e.f.clock.Now())
	c.Assert(remaining > 59*time.Second && remaining <= time.Minute, qt.IsTrue)
	e.f.clock.advance(time.Minute)
	c.Assert(changesOfContext(c, e, target).Changes[0].Change.Sequence, qt.Equals, id)
	cmd.Key, cmd.Decision = e.f.key(), application.FeedbackDecision{Action: "suppress"}
	_, err = e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	assertContextSeenRestores(c, e)
	recordContextChange(c, e, target, item, "Review moved to Monday")
	delta := changesOfContext(c, e, target)
	c.Assert(delta.Changes, qt.HasLen, 1)
	c.Assert(delta.Changes[0].Change.Sequence > id, qt.IsTrue)
	c.Assert(held().Changes[0].Change.Sequence, qt.Equals, id)
	cmd.Key, cmd.Decision.Action = e.f.key(), "restore"
	_, err = e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	markOnlyContextChange(c, e, target, changesOfContext(c, e, target))
	cmd.Key = e.f.key()
	_, err = e.svc.RecordContextFeedback(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(held().Changes, qt.HasLen, 0)
	c.Assert(readTaskWithReview(c, e, task.ID()).Task.Revision(), qt.Equals, task.Revision())
}

func TestContextCoverageIncludesAcceptedTasksWithoutCitations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := processingEnv(c)
	e.put("ticket", "Check renewal", 1)
	e.scan(c)
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: e.proposals(c)[0].Proposal.ID(), ExpectedRevision: 1, Group: e.work,
	})
	c.Assert(err, qt.IsNil)
	task := domain.TaskContext(accepted.Task().ID())
	group := domain.GroupContext(e.work)
	compare := func(target domain.ContextTarget, reason string) {
		c.Helper()
		gap := changesOfContext(c, e.provenanceEnv, target)
		card := snapshotCard(c, e.provenanceEnv, target)
		same(c, card.Snapshot.Gaps, gap.Gaps)
		c.Assert(gap.Changes, qt.HasLen, 0)
		c.Assert(gap.CoverageIncomplete, qt.Equals, reason != "")
		if reason != "" {
			c.Assert(gap.Gaps[0].Reason, qt.Equals, reason)
			c.Assert(gap.Gaps[0].Resource, qt.Equals, e.resource)
		}
	}
	compare(task, "unchecked")
	run := e.claimRun(c)
	compare(group, "checking")
	_, err = e.svc.FinishSourceRun(bounded(c), e.owner.Principal, application.FinishSourceRun{
		Workspace: e.ws, Run: run.ID, Generation: run.Generation, Outcome: application.RunOutcome{Pages: 1},
	})
	c.Assert(err, qt.IsNil)
	compare(group, "interpreting")
	e.f.clock.advance(time.Minute)
	e.advanceProcessing(c, 1)
	compare(task, "reconciling")
	e.advanceProcessing(c, 1)
	compare(group, "")
	e.put("another", "Unrelated change", 2)
	e.scan(c)
	compare(task, "")
	e.put("ticket", "Check renewal again", 3)
	e.scan(c)
	compare(task, "interpreting")
	compare(group, "interpreting")
}
