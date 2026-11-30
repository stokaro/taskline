package application

import (
	"context"
	"errors"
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
	key := domain.NewTaskDedupeKey(e.Connection, e.ExternalID)
	proposal, found, err := tx.ProposalByKey(ctx, ws, key)
	if err != nil {
		return err
	}
	if !found || proposal.State() != domain.ProposalAccepted || proposal.Task() != task.ID() || proposal.Evidence() != ref.Evidence {
		return stale()
	}
	rows, err := acceptedSourceConflicts(ctx, tx, task, &proposal)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].Field == ContextConflictDeadline {
			return nil
		}
	}
	return stale()
}

func appendSnapshotConflicts(ctx context.Context, tx ReadTx, task *domain.Task, out *ContextSnapshot) error {
	if len(out.Conflicts) == MaxSnapshotConflicts {
		out.MoreConflicts = true
		return nil
	}
	ws := task.Record().WorkspaceID
	proposals, err := tx.Proposals(ctx, ws, ProposalFilter{Task: task.ID()}, maxConflictSources+1)
	if err != nil {
		return err
	}
	out.MoreConflicts = out.MoreConflicts || len(proposals) > maxConflictSources
	var names []string
	var loaded, more bool
	for i := range min(len(proposals), maxConflictSources) {
		rows, err := acceptedSourceConflicts(ctx, tx, task, &proposals[i])
		if err != nil {
			return err
		}
		remaining := MaxSnapshotConflicts - len(out.Conflicts)
		for j := range rows[:min(remaining, len(rows))] {
			if rows[j].Field != ContextConflictAssignee {
				continue
			}
			if !loaded {
				names, more, err = conflictAssignees(ctx, tx, ws, task.ID())
				if err != nil {
					return err
				}
				loaded = true
			}
			rows[j].TaskAssignees, rows[j].MoreAssignees = names, more
		}
		out.Conflicts = append(out.Conflicts, rows[:min(remaining, len(rows))]...)
		out.MoreConflicts = out.MoreConflicts || len(rows) > remaining
	}
	return nil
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

func acceptedSourceConflicts(ctx context.Context, tx ReadTx, task *domain.Task, p *domain.CaptureProposal) ([]ContextConflict, error) {
	ws := task.Record().WorkspaceID
	accepted := domain.EvidenceRef{Evidence: p.Evidence(), Revision: p.Record().EvidenceRevision}
	e, err := tx.Evidence(ctx, ws, p.Evidence())
	if err != nil || e.Revision <= accepted.Revision || e.State != EvidencePresent || e.VerifiedAt.IsZero() {
		return nil, err
	}
	base, err := tx.EvidenceRevision(ctx, ws, accepted)
	if errors.Is(err, ErrNotFound) {
		// A proposal accepted before evidence history may cite an older,
		// unavailable revision. Its state cannot establish a conflict.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	available, err := contextInputAvailable(ctx, tx, e)
	if err != nil || !available {
		return nil, err
	}
	return compareAcceptedSource(task, accepted, &base, &e), nil
}

func compareAcceptedSource(task *domain.Task, accepted domain.EvidenceRef, base *EvidenceRevision, e *Evidence) []ContextConflict {
	row := ContextConflict{
		Task: task.ID(), TaskRevision: task.Revision(), Title: task.Record().Title, Accepted: accepted,
		Observed: domain.EvidenceRef{Evidence: e.ID, Revision: e.Revision}, VerifiedAt: e.VerifiedAt,
	}
	if domain.CheckWebURL(e.URL, "source_url") == nil {
		row.SourceURL = e.URL
	}
	var rows []ContextConflict
	if task.Alertable() && base.Status == contract.StatusOpen && e.Status == contract.StatusDone {
		row.Field = ContextConflictStatus
		rows = append(rows, row)
	}
	if assignee := assigneeFingerprint(e); base.AssigneeFingerprint != "" && assignee != "" && assignee != base.AssigneeFingerprint {
		owner := row
		owner.Field = ContextConflictAssignee
		source := contract.Assignee(e.Attributes)
		owner.SourceAssignee = source.Name
		if owner.SourceAssignee == "" {
			owner.SourceAssignee = source.Handle
		}
		rows = append(rows, owner)
	}
	if (base.DueDate != e.DueDate || !base.DueAt.Equal(e.DueAt)) && !sameDeadline(task.Record().Deadline, e) {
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
