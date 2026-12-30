package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) TaskIdentity(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) (application.TaskIdentity, error) {
	var out application.TaskIdentity
	var root string
	err := t.tx.QueryRowContext(ctx, `SELECT canonical_id FROM task_aliases WHERE workspace_id=? AND member_id=?`,
		ws.String(), id.String()).Scan(&root)
	if err == nil {
		out.MergedInto, err = domain.ParseTaskID(root)
		return out, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	out.Aliases, err = queryAll(ctx, t.tx, "read merged tasks", scanSourceTaskID,
		`SELECT member_id FROM task_aliases WHERE workspace_id=? AND canonical_id=? ORDER BY member_id`, ws.String(), id.String())
	return out, err
}

func (t txn) RecordTaskIdentity(ctx context.Context, d application.TaskIdentityDecision) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO task_identity_decisions
  (workspace_id,member_id,member_revision,canonical_id,canonical_revision,merged,actor_id,decided_at)
  VALUES (?,?,?,?,?,?,?,?)`, d.Workspace.String(), d.Member.String(), d.MemberRevision, d.Canonical.String(), d.CanonicalRevision,
		d.Merged, d.Actor.String(), formatTime(d.At))
	return insertError("record the task identity decision", err)
}

func restoreTaskAliases(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "merged task", `SELECT a.member_id, 'task', a.canonical_id FROM task_aliases a
  LEFT JOIN tasks m ON m.workspace_id=a.workspace_id AND m.id=a.member_id
  LEFT JOIN tasks c ON c.workspace_id=a.workspace_id AND c.id=a.canonical_id
  WHERE m.id IS NULL OR c.id IS NULL OR m.archived_at IS NULL OR m.deleted_at IS NOT NULL OR c.deleted_at IS NOT NULL
     OR m.revision<a.member_revision OR c.revision<a.canonical_revision
     OR EXISTS (SELECT 1 FROM task_aliases p WHERE p.workspace_id=a.workspace_id AND p.member_id=a.canonical_id)`,
		missingTarget)
}
