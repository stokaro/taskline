package application_test

import (
	"errors"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

func TestContextValidityDoesNotChangeSourceVerificationOrReadState(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.clock.hold(true)
	target := domain.TaskContext(e.create("Prepare the briefing").Task().ID())
	k := e.collectIssues(issue("a", 1))
	s := fact("The temporary schedule is in force.", k.ref("a"))
	s.EffectiveFrom = e.now().Add(time.Hour)
	s.EffectiveUntil = s.EffectiveFrom.Add(time.Hour)
	item := e.mustRecord(target, s)
	check := func(window string, count int) {
		c.Helper()
		page, err := e.svc.ListContextItems(c.Context(), e.actor, application.ListContextItems{Workspace: e.ws, Target: target})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Items, qt.HasLen, 1)
		changes := e.unseen(target, 1)
		c.Assert(changes.Changes, qt.HasLen, 1)
		for _, view := range []application.ContextItemView{e.view(item.ID, 1), page.Items[0], changes.Changes[0].View} {
			c.Check(view.OutsideWindow, qt.Equals, window)
			c.Check(view.Verification, qt.Equals, application.ContextVerified)
			c.Check(view.Item.Revision, qt.Equals, domain.Revision(1))
		}
		card := e.conflicts(target)
		c.Check(card.Knowledge, qt.HasLen, count)
		c.Check(card.Uncertain, qt.HasLen, 0)
	}
	check("future", 0)
	e.clock.advance(time.Hour)
	check("", 1)
	e.clock.advance(time.Hour)
	check("expired", 0)
}

func keepDecision(task domain.Task, field string, ref domain.EvidenceRef) domain.ContextStatement {
	return domain.ContextStatement{
		Kind: domain.ContextDecision, State: domain.ContextCurrent,
		Text: "Keep the reviewed task value", KeepField: field, TaskRevision: task.Revision(), Evidence: []domain.EvidenceRef{ref},
	}
}

func TestRetainEachConflictAtItsReviewedRevisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := k.acceptedIssue(issue("1", 1))
	target := domain.TaskContext(task.ID())
	moved := issue("1", 9)
	moved.Status, moved.DueDate = contract.StatusDone, "2026-12-12"
	moved.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim"})
	k.add(moved)
	rows := e.conflicts(target).Conflicts
	c.Assert(rows, qt.HasLen, 3)
	for i, row := range rows {
		cmd := application.RecordContextItem{Target: target, Statement: keepDecision(task, row.Field, row.Observed)}
		item, err := e.record(cmd)
		c.Assert(err, qt.IsNil)
		c.Assert(e.view(item.ID, 1).Item.Statement.KeepField, qt.Equals, row.Field)
		c.Assert(e.conflicts(target).Conflicts, qt.HasLen, len(rows)-1-i)
		_, err = e.record(cmd)
		c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	}
	cmd := application.RecordContextItem{Target: target, Statement: keepDecision(task, "deadline", k.ref("1"))}
	c.Assert(e.conflicts(target).Knowledge, qt.HasLen, 3)
	task = e.mustUpdate(task, due("2026-12-20"))
	checkStaleDecisions(c, e, target)
	_, err := e.record(cmd)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 3)
	cmd.Statement.TaskRevision = task.Revision()
	first, err := e.record(cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 2)
	accidental := first.Statement
	accidental.KeepField, accidental.TaskRevision = "", 0
	_, err = e.record(application.RecordContextItem{Target: target, ID: first.ID, Expected: first.Revision, Statement: accidental})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 2)
	undo := first.Statement
	undo.State, undo.Reason, undo.KeepField, undo.TaskRevision = domain.ContextRetracted, "Request was revised", "", 0
	_, err = e.record(application.RecordContextItem{Target: target, ID: first.ID, Expected: first.Revision, Statement: undo})
	c.Assert(err, qt.IsNil)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 3)
	c.Assert(e.view(first.ID, 1).Item.Statement.KeepField, qt.Equals, "deadline")
	_, err = e.record(cmd)
	c.Assert(err, qt.IsNil)
	moved.Version, moved.UpdatedAt, moved.DueDate = "v10", minute(10), "2026-12-15"
	k.add(moved)
	_, err = e.record(cmd)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(e.conflicts(target).Conflicts, qt.HasLen, 3)
}

func checkStaleDecisions(c *qt.C, e *env, target domain.ContextTarget) {
	c.Helper()
	snapshot := e.conflicts(target)
	c.Assert(snapshot.Knowledge, qt.HasLen, 0)
	c.Assert(snapshot.Uncertain, qt.HasLen, 3)
	changes := e.unseen(target, 4)
	c.Assert(changes.Changes, qt.HasLen, 3)
	for i := range changes.Changes {
		change := &changes.Changes[i]
		c.Check(change.View.Verification, qt.Equals, application.ContextVerificationDue)
	}
	page, err := e.svc.ListContextItems(c.Context(), e.actor, application.ListContextItems{Workspace: e.ws, Target: target})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Items, qt.HasLen, 3)
	for i := range page.Items {
		item := &page.Items[i]
		c.Check(item.Verification, qt.Equals, application.ContextVerificationDue)
		c.Check(e.view(item.Item.ID, 1).Verification, qt.Equals, application.ContextVerificationDue)
	}
}

func TestRetentionCannotOutliveTaskOrSourceAccess(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := k.acceptedIssue(issue("1", 1))
	moved := issue("1", 3)
	moved.Status = contract.StatusDone
	k.add(moved)
	item := e.mustRecord(domain.TaskContext(task.ID()), keepDecision(task, "status", k.ref("1")))
	// Storage failures must not erase a retained decision or present it
	// as unknown. Only a genuinely missing task has that meaning.
	errIO := errors.New("task read failed")
	e.store.lookup = errIO
	_, err := e.svc.GetContextItem(c.Context(), e.actor, e.ws, item.ID, 1)
	c.Assert(err, qt.ErrorIs, errIO)
	e.store.lookup = nil
	c.Assert(e.view(item.ID, 1).Verification, qt.Equals, application.ContextVerified)
	moved.Version, moved.Body, moved.UpdatedAt = "v4", "Later information", minute(4)
	k.add(moved)
	c.Assert(e.view(item.ID, 1).Verification, qt.Equals, application.ContextVerificationDue)
	e.deleteTask(task)
	e.clock.advance(day)
	c.Assert(e.purge().Tasks, qt.Equals, 1)
	c.Assert(e.view(item.ID, 1).Verification, qt.Equals, application.ContextVerificationUnknown)

	other := k.acceptedIssue(issue("2", 4))
	moved = issue("2", 6)
	moved.Status = contract.StatusDone
	k.add(moved)
	held := e.mustRecord(domain.TaskContext(other.ID()), keepDecision(other, "status", k.ref("2")))
	e.mustUpdate(other, due("2026-12-15"))
	k.completed(application.CoverageBlocked)
	c.Assert(e.view(held.ID, 1).Verification, qt.Equals, application.ContextVerificationUnknown)
}

func TestContradictionsAcrossAttachedSources(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	k := e.collectIssues()
	task := e.mustUpdate(k.acceptedIssue(issue("1", 1)), due("2026-12-10"))
	second := issue("2", 2)
	second.DueDate = "2026-12-12"
	second.Attributes = contract.AssigneeAttributes(contract.Party{Handle: "kim"})
	k.add(second)
	result, err := e.attach(k.pending("2"), task)
	c.Assert(err, qt.IsNil)
	task = result.Task()
	target := domain.TaskContext(task.ID())
	rows := e.conflicts(target).Conflicts
	c.Assert(rows, qt.HasLen, 3)
	for _, row := range rows {
		c.Check(row.Accepted == row.Observed, qt.IsTrue)
		switch row.Field {
		case "deadline":
			c.Check(row.Observed == k.ref("2"), qt.IsTrue)
			c.Check(row.TaskDueDate, qt.Equals, "2026-12-10")
			c.Check(row.SourceDueDate, qt.Equals, "2026-12-12")
		case "assignee":
			c.Check(row.SourceAssignee, qt.Not(qt.Equals), "")
		default:
			c.Fatalf("unexpected conflict %s", row.Field)
		}
	}
	wrong := keepDecision(task, "deadline", k.ref("1"))
	_, err = e.record(application.RecordContextItem{Target: target, Statement: wrong})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	e.mustRecord(target, keepDecision(task, "deadline", k.ref("2")))
	c.Assert(conflictFields(e.conflicts(target)), qt.DeepEquals, []string{"assignee", "assignee"})
}
