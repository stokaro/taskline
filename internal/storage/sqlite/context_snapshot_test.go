package sqlite_test

import (
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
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
