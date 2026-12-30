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

	item.Version, item.UpdatedAt, item.Body = "v4", sourceMinute(31), "The revised date was confirmed."
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	selected := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: item.DueDate, TimeZone: "UTC"}
	cmd := application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
		Patch: domain.TaskPatch{Deadline: domain.Set(selected)}, DeadlineEvidence: &due.Observed,
	}
	_, err = e.svc.UpdateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("an older revision with the same date is stale"))
	current := snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts[1].Observed
	cmd.DeadlineEvidence = &current

	wrongTask := snapshotTask(c, e.provenanceEnv, "Unrelated task")
	wrong := cmd
	wrong.ID, wrong.ExpectedRevision = wrongTask.ID(), wrongTask.Revision()
	_, err = e.svc.UpdateTask(bounded(c), e.owner, wrong)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("proof belongs to the accepted task"))
	wrong = cmd
	wrong.Patch.Deadline = domain.Set(manual)
	_, err = e.svc.UpdateTask(bounded(c), e.owner, wrong)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("proof must support the requested deadline"))
	wrong = cmd
	wrong.Patch.Pinned = domain.Set(true)
	_, err = e.svc.UpdateTask(bounded(c), e.owner, wrong)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("proof authorizes only the deadline"))
	wrong = cmd
	wrong.ExpectedRevision--
	_, err = e.svc.UpdateTask(bounded(c), e.owner, wrong)
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	resolved, err := e.svc.UpdateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(resolved.Task().Record().Deadline.Date().String(), qt.Equals, item.DueDate)
	c.Assert(resolved.Task().Status(), qt.Equals, domain.StatusOpen)
	c.Assert(resolved.Affected, qt.HasLen, 2)
	c.Assert(resolved.Affected[1], qt.Equals, application.Affected{
		Kind: "evidence", ID: current.Evidence.String(), Revision: current.Revision,
	})
	audit := column[string](c, e.f.raw(), `SELECT json_extract(affected,'$[1].id') FROM audit_records WHERE idempotency_key=?`,
		cmd.Key.String())
	c.Assert(audit, qt.DeepEquals, []string{current.Evidence.String()})
	remaining := snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts
	c.Assert(remaining, qt.HasLen, 1)
	c.Assert(remaining[0].Field, qt.Equals, application.ContextConflictStatus)
	same(c, readTaskWithReview(c, e.provenanceEnv, task.ID()).Reminders, before.Reminders)
	replay, err := e.svc.UpdateTask(bounded(c), e.owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.CommitSeq, qt.Equals, resolved.CommitSeq)
	c.Assert(replay.Task().Revision(), qt.Equals, resolved.Task().Revision())
	assertDecisionRestores(c, e, resolved.Task(), remaining[0])
}

func assertDecisionRestores(c *qt.C, e *collectionEnv, task domain.Task, row application.ContextConflict) {
	c.Helper()
	target := domain.TaskContext(task.ID())
	decision := application.RecordContextItem{
		Workspace: e.ws, Key: e.f.key(), Target: target,
		Statement: domain.ContextStatement{
			Kind: domain.ContextDecision, State: domain.ContextCurrent, Text: "Keep the task open.",
			KeepField: row.Field, TaskRevision: row.TaskRevision, Evidence: []domain.EvidenceRef{row.Observed},
		},
	}
	before := readTaskWithReview(c, e.provenanceEnv, task.ID())
	saved, err := e.svc.RecordContextItem(bounded(c), e.owner, decision)
	c.Assert(err, qt.IsNil)
	assertContextSeenRestores(c, e.provenanceEnv)
	again, err := e.svc.RecordContextItem(bounded(c), e.owner, decision)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	same(c, saved.Entity, again.Entity)
	same(c, readTaskWithReview(c, e.provenanceEnv, task.ID()), before)
	snapshot := snapshotCard(c, e.provenanceEnv, target).Snapshot
	c.Assert(snapshot.Conflicts, qt.HasLen, 0)
	c.Assert(snapshot.Knowledge, qt.HasLen, 1)
	stored := snapshot.Knowledge[0].Item
	same(c, stored.Statement, decision.Statement)
	decision.Key, decision.ID, decision.Expected = e.f.key(), stored.ID, stored.Revision
	decision.Statement.State, decision.Statement.Reason = domain.ContextRetracted, "Review again"
	decision.Statement.KeepField, decision.Statement.TaskRevision = "", 0
	_, err = e.svc.RecordContextItem(bounded(c), e.owner, decision)
	c.Assert(err, qt.IsNil)
	snapshot = snapshotCard(c, e.provenanceEnv, target).Snapshot
	c.Assert(snapshot.Conflicts, qt.HasLen, 1)
	same(c, snapshot.Conflicts[0], row)
	c.Assert(snapshot.Knowledge, qt.HasLen, 0)
	same(c, readTaskWithReview(c, e.provenanceEnv, task.ID()), before)
}

func TestContextSourceAssigneeConflictRetainsManualContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newCollectionEnv(c, fake.Config{})
	source := contract.Party{Handle: "desk-coordinator-a", Name: "Alex Carter"}
	item := contract.Item{
		ExternalID: "supplier", Version: "v1", Kind: "issue", Title: "Review supplier options", Status: contract.StatusOpen,
		URL:        e.source.URLPrefixes(contract.Source{Account: e.account, Resource: e.resource})[0] + "supplier",
		Attributes: contract.AssigneeAttributes(source), CreatedAt: sourceMinute(1), UpdatedAt: sourceMinute(1),
	}
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	p := e.proposals(c)[0].Proposal
	accepted, err := e.svc.AcceptProposal(bounded(c), e.owner, application.AcceptProposal{
		Workspace: e.ws, Key: e.f.key(), ID: p.ID(), ExpectedRevision: p.Revision(),
	})
	c.Assert(err, qt.IsNil)
	task := accepted.Task()
	contact := e.f.contactID()
	_, err = e.svc.CreateContact(bounded(c), e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: contact, DisplayName: "Sam Ruiz",
	})
	c.Assert(err, qt.IsNil)
	assigned, err := e.svc.AddTaskContact(bounded(c), e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: task.ID(), ExpectedRevision: task.Revision(),
		Contact: contact, Role: domain.RoleAssignee,
	})
	c.Assert(err, qt.IsNil)
	task = assigned.Task()
	target := domain.TaskContext(task.ID())

	item.Version, item.UpdatedAt = "v2", sourceMinute(11)
	source.Name = "Alex Wu"
	item.Attributes = contract.AssigneeAttributes(source)
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	c.Assert(snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts, qt.HasLen, 0)

	item.Version, item.UpdatedAt = "v3", sourceMinute(21)
	// A repeated display name still describes different source identities.
	source.Handle = "desk-coordinator-b"
	item.Attributes = contract.AssigneeAttributes(source)
	e.source.PutRaw(e.account, e.resource, item)
	e.scan(c)
	card := snapshotCard(c, e.provenanceEnv, target)
	c.Assert(card.Snapshot.Conflicts, qt.HasLen, 1)
	change := card.Snapshot.Conflicts[0]
	c.Assert(change.Field, qt.Equals, application.ContextConflictAssignee)
	c.Assert(change.TaskAssignees, qt.DeepEquals, []string{"Sam Ruiz"})
	c.Assert(change.SourceAssignee, qt.Equals, "Alex Wu")
	c.Assert(change.Accepted.Revision, qt.Equals, domain.Revision(1))
	c.Assert(change.Observed.Revision, qt.Equals, domain.Revision(3))
	c.Assert(change.TaskRevision, qt.Equals, task.Revision())
	c.Assert(change.SourceURL, qt.Equals, item.URL)
	c.Assert(e.s.Close(), qt.IsNil)
	e.s = e.f.open()
	e.svc = e.f.service(e.s)
	same(c, snapshotCard(c, e.provenanceEnv, target).Snapshot.Conflicts, card.Snapshot.Conflicts)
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

func TestValidityPrecedesTheSnapshotLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	target := domain.GroupContext(e.work)
	start := e.f.clock.Now().Add(time.Hour)
	end := start.Add(time.Hour)
	put := func(text string, from, until time.Time) {
		c.Helper()
		_, err := e.svc.RecordContextItem(bounded(c), e.owner, application.RecordContextItem{
			Workspace: e.ws, Key: e.f.key(), Target: target, Statement: domain.ContextStatement{
				Text: text, Kind: domain.ContextFact, State: domain.ContextCurrent, EffectiveFrom: from, EffectiveUntil: until,
			},
		})
		c.Assert(err, qt.IsNil)
	}
	for range application.MaxContextItems + 1 {
		put("An expired exception", time.Time{}, e.f.clock.Now())
	}
	put("A future policy", end, time.Time{})
	put("A temporary policy", start, end)
	card := func() *application.ContextSnapshot { return snapshotCard(c, e, target).Snapshot }
	c.Assert(card().Knowledge, qt.HasLen, 0)
	e.f.clock.advance(time.Hour)
	now := card()
	c.Assert(now.Gaps, qt.HasLen, 0)
	c.Assert(now.Knowledge, qt.HasLen, 1)
	c.Assert(now.Knowledge[0].Item.Statement.Text, qt.Equals, "A temporary policy")
	c.Assert(now.MoreItems, qt.IsFalse)
	e.f.clock.advance(time.Hour)
	later := card()
	c.Assert(later.Knowledge, qt.HasLen, 1)
	c.Assert(later.Knowledge[0].Item.Statement.Text, qt.Equals, "A future policy")
	c.Assert(later.Knowledge[0].OutsideWindow, qt.Equals, "")
	page, err := e.svc.ListContextItems(c.Context(), e.owner, application.ListContextItems{Workspace: e.ws, Target: target})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Items, qt.HasLen, application.MaxContextItems)
	c.Assert(page.More, qt.IsTrue)
	last, readErr := e.svc.ListContextItems(c.Context(), e.owner, application.ListContextItems{
		Workspace: e.ws, Target: target, After: page.Items[len(page.Items)-1].Item.ID,
	})
	c.Assert(readErr, qt.IsNil)
	c.Assert(last.Items, qt.HasLen, 3)
	c.Assert(last.More, qt.IsFalse)
}
