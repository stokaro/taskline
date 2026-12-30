package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) ProposalCandidate(
	ctx context.Context, ws domain.WorkspaceID, id domain.ProposalID,
) (application.ProposalCandidate, error) {
	var candidate application.ProposalCandidate
	var key string
	var task sql.NullString
	err := t.tx.QueryRowContext(ctx, `SELECT c.id, COALESCE(a.canonical_id,c.task_id) FROM proposal_candidates c
 LEFT JOIN task_aliases a ON a.workspace_id=c.workspace_id AND a.member_id=c.task_id
		WHERE c.workspace_id = ? AND c.id = (
		    SELECT candidate_id FROM proposal_identity_decisions WHERE workspace_id = ? AND proposal_id = ?
		    ORDER BY revision DESC LIMIT 1)`, ws.String(), ws.String(), id.String()).Scan(&key, &task)
	if errors.Is(err, sql.ErrNoRows) {
		return candidate, nil
	}
	if err != nil {
		return candidate, errx.Wrap("read the proposal candidate", err)
	}
	if candidate.ID, err = domain.ParseProposalCandidateID(key); err != nil {
		return candidate, corrupt("read the proposal candidate ID", err)
	}
	if task.Valid {
		if candidate.Task, err = domain.ParseTaskID(task.String); err != nil {
			return candidate, corrupt("read the candidate's task ID", err)
		}
	}
	return candidate, nil
}

func (t txn) InsertProposalCandidate(ctx context.Context, ws domain.WorkspaceID, id domain.ProposalCandidateID) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO proposal_candidates (workspace_id, id) VALUES (?, ?)`, ws.String(), id.String())
	return insertError("add the proposal candidate", err)
}

func (t txn) RecordProposalIdentity(ctx context.Context, d application.ProposalIdentityDecision) error {
	var candidate any
	if !d.Candidate.IsZero() {
		candidate = d.Candidate.String()
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO proposal_identity_decisions
		(workspace_id, proposal_id, revision, candidate_id, decided_by, decided_at) VALUES (?, ?, ?, ?, ?, ?)`,
		d.Workspace.String(), d.Proposal.String(), d.Revision, candidate, d.Actor.String(), formatTime(d.At))
	return insertError("record the proposal identity decision", err)
}

func (t txn) BindProposalCandidate(
	ctx context.Context, ws domain.WorkspaceID, id domain.ProposalCandidateID, task domain.TaskID,
) error {
	count, err := rowsOf(t.tx.ExecContext(ctx, `UPDATE proposal_candidates SET task_id = ?
		WHERE workspace_id = ? AND id = ? AND (task_id IS NULL OR task_id = ?)`, task.String(), ws.String(), id.String(), task.String()))
	if err != nil {
		return errx.Wrap("bind the proposal candidate", err)
	}
	if count != 1 {
		return errx.ClassifyNew("the proposal candidate changed", application.ErrRevisionConflict)
	}
	return nil
}
