package sqlite_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/connectors/fake"
	"github.com/stokaro/taskline/internal/domain"
)

func TestContextSnapshotDerivesObligationsAndKnowledge(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	target := domain.GroupContext(e.work)
	action := snapshotTask(c, e, "Write the status update")
	wait := snapshotTask(c, e, "Wait for the approval")
	other := reviewTask(c, e, "Task outside this context")
	at := e.f.clock.Now().Add(time.Hour)
	setTaskReview(c, e, wait.ID(), 0, at, false)
	snapshotFact(c, e, target, "The review cadence is weekly.", domain.ContextCurrent)
	snapshotFact(c, e, target, "The new cadence may start on Monday.", domain.ContextProposed)
	snapshotFact(c, e, domain.TaskContext(other.ID()), "Unrelated note.", domain.ContextCurrent)

	card := snapshotCard(c, e, target)
	c.Assert(card.Snapshot.Version, qt.Equals, application.ContextSnapshotVersion)
	c.Assert(card.Snapshot.Actions, qt.HasLen, 1)
	c.Assert(card.Snapshot.Actions[0].Task, qt.Equals, action.ID())
	c.Assert(card.Snapshot.Waiting, qt.HasLen, 1)
	c.Assert(card.Snapshot.Waiting[0].Task, qt.Equals, wait.ID())
	c.Assert(card.Snapshot.Waiting[0].ReviewAt, qt.Equals, at)
	c.Assert(card.Snapshot.Waiting[0].Status, qt.Equals, domain.StatusOpen)
	c.Assert(card.Snapshot.Knowledge, qt.HasLen, 1)
	c.Assert(card.Snapshot.Knowledge[0].Item.Statement.Text, qt.Equals, "The review cadence is weekly.")
	c.Assert(card.Snapshot.Uncertain, qt.HasLen, 1)
	c.Assert(card.Snapshot.Uncertain[0].Verification, qt.Equals, application.ContextVerificationUnknown)
	same(c, snapshotCard(c, e, target).Snapshot, card.Snapshot)
	c.Assert(readTaskWithReview(c, e, wait.ID()).Task.Revision(), qt.Equals, wait.Revision())
}

func TestContextSourceConflictsPreserveManualDeadlineAndOpenStatus(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	item := contract.Item{
		ExternalID: "review", Version: "v1", Kind: "issue", Title: "Review the supplier plan", Status: contract.StatusOpen,
		URL:     e.source.URLPrefixes(contract.Source{Account: e.account, Resource: e.resource})[0] + "review",
		DueDate: "2026-12-10", CreatedAt: sourceMinute(1), UpdatedAt: sourceMinute(1),
	}
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	proposal := e.proposals(c)[0].Proposal
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: proposal.ID(), ExpectedRevision: proposal.Revision(),
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	manual := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-11", TimeZone: "UTC"}
	edited, err := e.svc.UpdateTask(bounded(c), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Deadline: domain.Set(manual)},
	})
	c.Assert(err, qt.IsNil)
	task = edited.Task()
	setTaskReview(c, e.provenanceEnv, task.ID(), 0, e.f.clock.Now().Add(time.Hour), true)
	before := readTaskWithReview(c, e.provenanceEnv, task.ID())
	target := domain.TaskContext(task.ID())
	c.Assert(snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts, qt.HasLen, 0)

	item.Version, item.UpdatedAt, item.Body = "v2", sourceMinute(11), "Additional reading notes."
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	c.Assert(snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts, qt.HasLen, 0)

	item.Version, item.UpdatedAt, item.DueDate, item.Status = "v3", sourceMinute(21), "2026-12-12", contract.StatusDone
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	card := snapshotCard(c, e.provenanceEnv, target)
	c.Assert(card.Snapshot.Conflicts, qt.HasLen, 2)
	closed, due := card.Snapshot.Conflicts[0], card.Snapshot.Conflicts[1]
	c.Assert(closed.Field, qt.Equals, application.ContextConflictStatus)
	c.Assert(due.Field, qt.Equals, application.ContextConflictDeadline)
	c.Assert(due.TaskDueDate, qt.Equals, manual.Date)
	c.Assert(due.SourceDueDate, qt.Equals, item.DueDate)
	c.Assert(due.Accepted.Revision, qt.Equals, domain.Revision(1))
	c.Assert(due.Observed.Revision, qt.Equals, domain.Revision(3))
	c.Assert(due.SourceURL, qt.Equals, item.URL)
	e.scan(c)
	again := snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts
	c.Assert(again, qt.HasLen, 2)
	c.Assert(again[1].Observed, qt.Equals, due.Observed)

	detail := readTaskWithReview(c, e.provenanceEnv, task.ID())
	c.Assert(detail.Task.Status(), qt.Equals, domain.StatusOpen)
	c.Assert(detail.Task.Record().Deadline.Date().String(), qt.Equals, manual.Date)
	c.Assert(detail.Task.Revision(), qt.Equals, task.Revision())
	c.Assert(detail.Reminders, qt.HasLen, 1)
	same(c, detail.Reminders, before.Reminders)
}

func snapshotTask(c *qt.C, e *provenanceEnv, title string) domain.Task {
	c.Helper()
	res, err := e.svc.CreateTask(bounded(c), e.owner, application.CreateTask{
		Workspace: e.ws, Key: e.f.key(), Group: e.work, Title: title,
	})
	c.Assert(err, qt.IsNil)
	return res.Task()
}

func snapshotFact(c *qt.C, e *provenanceEnv, target domain.ContextTarget, text string, state domain.ContextItemState) {
	c.Helper()
	_, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target,
		Statement: domain.ContextStatement{Kind: domain.ContextFact, State: state, Text: text},
	})
	c.Assert(err, qt.IsNil)
}

func snapshotCard(c *qt.C, e *provenanceEnv, target domain.ContextTarget) application.ContextCard {
	c.Helper()
	card, found, err := e.svc.GetContext(bounded(c), e.owner, application.GetContext{Workspace: e.ws, Target: target})
	c.Assert(err, qt.IsNil)
	c.Assert(found, qt.IsTrue)
	c.Assert(card.Snapshot, qt.IsNotNil)
	return card
}
