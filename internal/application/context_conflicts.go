package application

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	// MaxSnapshotConflicts bounds the source conflicts on one card.
	MaxSnapshotConflicts = 6
	// MaxConflictAssignees bounds the task's assignees shown with a conflict.
	MaxConflictAssignees = 5
	maxConflictSources   = 4
)

// Fields that may differ between an accepted source and the current task.
const (
	ContextConflictStatus   = "status"
	ContextConflictDeadline = "deadline"
	ContextConflictAssignee = "assignee"
)

// ContextConflict is a bounded projection of an accepted source's newer
// revision and the active task the user accepted it into.
type ContextConflict struct {
	Task           domain.TaskID
	TaskRevision   domain.Revision
	Title          string
	Field          string
	Accepted       domain.EvidenceRef
	Observed       domain.EvidenceRef
	VerifiedAt     time.Time
	SourceURL      string
	TaskDueDate    string
	TaskDueAt      time.Time
	SourceDueDate  string
	SourceDueAt    time.Time
	TaskAssignees  []string
	MoreAssignees  bool
	SourceAssignee string
}

type deadlineEvidenceArg struct {
	ID       string `json:"evidence_id"`
	Revision int64  `json:"revision"`
}

func checkDeadlineEvidence(
	ctx context.Context, tx ReadTx, task *domain.Task, next domain.Deadline, ref domain.EvidenceRef,
) error {
	ws := task.Record().WorkspaceID
	stale := func() error {
		return domain.Invalid("deadline_evidence", domain.ReasonInvalidValue, "read the current linked source conflict again")
	}
	e, err := tx.Evidence(ctx, ws, ref.Evidence)
	if errors.Is(err, ErrNotFound) {
		return stale()
	}
	if err != nil {
		return err
	}
	if e.Revision != ref.Revision || next.IsZero() || !sameDeadline(next, &e) {
		return stale()
	}
	found, err := hasSourceConflict(ctx, tx, task, ref, ContextConflictDeadline)
	if err != nil {
		return err
	}
	if !found {
		return stale()
	}
	return nil
}

func validateRetention(ctx context.Context, tx ReadTx, item *domain.ContextItem) error {
	statement := &item.Statement
	if statement.KeepField == "" {
		return nil
	}
	task, err := tx.Task(ctx, item.Workspace, item.Target.Task())
	if err != nil {
		return err
	}
	if task.Revision() != statement.TaskRevision {
		return revisionConflict(statement.TaskRevision, nil)
	}
	found, err := hasSourceConflict(ctx, tx, &task, statement.Evidence[0], statement.KeepField)
	if err != nil {
		return err
	}
	if !found {
		return domain.Invalid("keep_field", domain.ReasonInvalidValue, "review the current source conflict again")
	}
	return nil
}

func hasSourceConflict(ctx context.Context, tx ReadTx, task *domain.Task, ref domain.EvidenceRef, field string) (bool, error) {
	rows, _, err := sourceConflicts(ctx, tx, task)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(row ContextConflict) bool {
		return row.Observed == ref && row.Field == field
	}), nil
}

func appendSnapshotConflicts(ctx context.Context, tx ReadTx, task *domain.Task, out *ContextSnapshot) error {
	if len(out.Conflicts) == MaxSnapshotConflicts {
		out.MoreConflicts = true
		return nil
	}
	rows, omitted, err := sourceConflicts(ctx, tx, task)
	if err != nil {
		return err
	}
	remaining := MaxSnapshotConflicts - len(out.Conflicts)
	out.MoreConflicts = out.MoreConflicts || omitted || len(rows) > remaining
	var names []string
	var loaded, more bool
	for i := range rows[:min(remaining, len(rows))] {
		if rows[i].Field != ContextConflictAssignee {
			continue
		}
		if !loaded {
			names, more, err = conflictAssignees(ctx, tx, task.WorkspaceID(), task.ID())
			if err != nil {
				return err
			}
			loaded = true
		}
		rows[i].TaskAssignees, rows[i].MoreAssignees = names, more
	}
	out.Conflicts = append(out.Conflicts, rows[:min(remaining, len(rows))]...)
	return nil
}

type linkedSource struct {
	accepted domain.EvidenceRef
	base     EvidenceRevision
	current  Evidence
}

// Snapshot and resolution use the same bounded set of accessible sources.
func sourceConflicts(ctx context.Context, tx ReadTx, task *domain.Task) ([]ContextConflict, bool, error) {
	ws := task.WorkspaceID()
	proposals, err := tx.Proposals(ctx, ws, ProposalFilter{Task: task.ID()}, maxConflictSources+1)
	if err != nil {
		return nil, false, err
	}
	var sources []*linkedSource
	for i := range min(len(proposals), maxConflictSources) {
		source, found, err := loadLinkedSource(ctx, tx, ws, &proposals[i])
		if err != nil {
			return nil, false, err
		}
		if found {
			sources = append(sources, source)
		}
	}
	var out []ContextConflict
	for _, source := range sources {
		rows := source.compare(task, sources)
		if len(rows) == 0 {
			continue
		}
		kept, err := tx.RetainedFields(ctx, ws, task.ID(), task.Revision(), rows[0].Observed)
		if err != nil {
			return nil, false, err
		}
		for i := range rows {
			if !slices.Contains(kept, rows[i].Field) {
				out = append(out, rows[i])
			}
		}
	}
	return out, len(proposals) > maxConflictSources, nil
}

func conflictAssignees(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, task domain.TaskID) ([]string, bool, error) {
	bindings, err := tx.TaskContacts(ctx, ws, task)
	if err != nil {
		return nil, false, err
	}
	var names []string
	for i := range bindings {
		contact := bindings[i].Record()
		if contact.Role != domain.RoleAssignee {
			continue
		}
		if len(names) == MaxConflictAssignees {
			return names, true, nil
		}
		held, err := tx.Contact(ctx, ws, contact.ContactID)
		if err != nil {
			return nil, false, err
		}
		names = append(names, held.DisplayName())
	}
	return names, false, nil
}

func loadLinkedSource(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, p *domain.CaptureProposal,
) (*linkedSource, bool, error) {
	ref := domain.EvidenceRef{Evidence: p.Evidence(), Revision: p.Record().EvidenceRevision}
	e, err := tx.Evidence(ctx, ws, ref.Evidence)
	if err != nil || e.State != EvidencePresent || e.VerifiedAt.IsZero() {
		return nil, false, err
	}
	available, err := contextInputAvailable(ctx, tx, e)
	if err != nil || !available {
		return nil, false, err
	}
	base, err := tx.EvidenceRevision(ctx, ws, ref)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil // No history for pre-migration acceptances.
	}
	if err != nil {
		return nil, false, err
	}
	return &linkedSource{accepted: ref, base: base, current: e}, true, nil
}

// Absence on a different source proves nothing. Compare two known deadlines,
// explicit open/done states and assignees in the same identity namespace.
func (s *linkedSource) differences(others []*linkedSource) (status, owner, deadline bool) {
	e := &s.current
	base := &s.base
	status = base.Status == contract.StatusOpen
	owner = differentOwners(base.AssigneeFingerprint, assigneeFingerprint(e))
	deadline = base.DueDate != e.DueDate || !base.DueAt.Equal(e.DueAt)
	for _, other := range others {
		peer := &other.current
		status = status || peer.Status == contract.StatusOpen
		owner = owner || (e.Connection == peer.Connection && differentOwners(assigneeFingerprint(peer), assigneeFingerprint(e)))
		deadline = deadline || differentDeadlines(e, peer)
	}
	return status && e.Status == contract.StatusDone, owner, deadline
}

func differentDeadlines(a, b *Evidence) bool {
	if a.DueDate == "" && a.DueAt.IsZero() || b.DueDate == "" && b.DueAt.IsZero() {
		return false
	}
	return a.DueDate != b.DueDate || !a.DueAt.Equal(b.DueAt)
}

func differentOwners(a, b string) bool { return a != "" && b != "" && a != b }

func (s *linkedSource) compare(task *domain.Task, others []*linkedSource) []ContextConflict {
	e := &s.current
	status, changedOwner, deadlineChanged := s.differences(others)
	row := ContextConflict{
		Task: task.ID(), TaskRevision: task.Revision(), Title: task.Record().Title, Accepted: s.accepted,
		Observed: domain.EvidenceRef{Evidence: e.ID, Revision: e.Revision}, VerifiedAt: e.VerifiedAt,
	}
	if domain.CheckWebURL(e.URL, "source_url") == nil {
		row.SourceURL = e.URL
	}
	var rows []ContextConflict
	if task.Alertable() && status {
		row.Field = ContextConflictStatus
		rows = append(rows, row)
	}
	if changedOwner {
		owner := row
		owner.Field = ContextConflictAssignee
		source := contract.Assignee(e.Attributes)
		owner.SourceAssignee = source.Name
		if owner.SourceAssignee == "" {
			owner.SourceAssignee = source.Handle
		}
		rows = append(rows, owner)
	}
	if deadlineChanged && !sameDeadline(task.Record().Deadline, e) {
		row.Field = ContextConflictDeadline
		deadline := task.Record().Deadline
		if deadline.Kind() == domain.DeadlineDate {
			row.TaskDueDate = deadline.Date().String()
		}
		row.TaskDueAt, row.SourceDueDate, row.SourceDueAt = deadline.At(), e.DueDate, e.DueAt
		rows = append(rows, row)
	}
	return rows
}

func sameDeadline(deadline domain.Deadline, e *Evidence) bool {
	switch deadline.Kind() {
	case domain.DeadlineDate:
		return deadline.Date().String() == e.DueDate
	case domain.DeadlineDatetime:
		return deadline.At().Equal(e.DueAt)
	case domain.DeadlineNone:
		return e.DueDate == "" && e.DueAt.IsZero()
	}
	return false
}
