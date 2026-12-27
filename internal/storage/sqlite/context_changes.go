package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) AppendContextChange(ctx context.Context, item *domain.ContextItem) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO context_changes
            (workspace_id, target_kind, target_id, item_id, item_revision, recorded_at)
          VALUES (?, ?, ?, ?, ?, ?)`, item.Workspace.String(), item.Target.Kind(), item.Target.ID(), item.ID.String(),
		int64(item.Revision), formatTime(item.RecordedAt))
	return insertError("append a material context change", err)
}

func (t txn) AppendEvidenceContextChanges(ctx context.Context, ws domain.WorkspaceID, source domain.EvidenceRef, at time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO context_changes
          (workspace_id, target_kind, target_id, item_id, item_revision, recorded_at, source_evidence_id, source_revision)
          SELECT d.workspace_id, CASE WHEN i.task_id IS NULL THEN 'group' ELSE 'task' END,
              coalesce(i.task_id, i.group_id), d.item_id, d.item_revision, max(v.recorded_at, ?4), d.evidence_id, ?3
          FROM context_item_evidence AS d
          JOIN context_items AS i ON i.workspace_id = d.workspace_id AND i.id = d.item_id
            AND i.head_revision = d.item_revision
          JOIN context_item_versions AS v ON v.workspace_id = d.workspace_id AND v.item_id = d.item_id
            AND v.revision = d.item_revision
          WHERE d.workspace_id = ?1 AND d.evidence_id = ?2 AND d.is_head = 1 AND d.evidence_revision < ?3
            AND (i.task_id IS NOT NULL OR i.group_id IS NOT NULL) AND v.state IN ('current', 'proposed', 'disputed')
          ORDER BY d.item_id
          ON CONFLICT (workspace_id, item_id, item_revision, source_evidence_id, source_revision)
            WHERE source_revision IS NOT NULL DO NOTHING`, ws.String(), source.Evidence.String(), int64(source.Revision), formatTime(at))
	return insertError("record affected context changes", err)
}

func (t txn) UnseenContextChanges(ctx context.Context, q application.ContextChangeQuery) ([]application.ContextChange, error) {
	return queryAll(ctx, t.tx, "list unseen context changes", scanContextChange, `
          SELECT c.sequence, c.item_id, c.item_revision, c.recorded_at, c.source_evidence_id, c.source_revision,
                 COALESCE(f.action,''), COALESCE(f.reason,''), f.defer_until
          FROM context_changes AS c
          LEFT JOIN context_feedback AS f ON f.sequence=(
              SELECT latest.sequence FROM context_feedback AS latest
              WHERE latest.workspace_id=c.workspace_id AND latest.principal_id=?
                AND latest.change_sequence=c.sequence ORDER BY latest.sequence DESC LIMIT 1)
          WHERE c.workspace_id = ? AND c.target_kind = ? AND c.target_id = ? AND c.sequence > ?
            AND NOT EXISTS (SELECT 1 FROM context_change_reads AS r
              WHERE r.workspace_id = c.workspace_id AND r.change_sequence = c.sequence AND r.principal_id = ?
                AND r.seen_at IS NOT NULL)
          AND COALESCE(f.action='suppress' OR (f.action='defer' AND f.defer_until>?),0)=?
          ORDER BY c.sequence LIMIT ?`, q.Principal.String(), q.Workspace.String(), q.Target.Kind(), q.Target.ID(), q.After,
		q.Principal.String(), formatTime(q.AsOf), q.Held, q.Limit)
}

func scanContextChange(row scanner) (application.ContextChange, error) {
	var r application.ContextChange
	var id, stamp string
	var evidenceID, until sql.NullString
	var revision sql.NullInt64
	if err := row.Scan(&r.Sequence, &id, &r.Revision, &stamp, &evidenceID, &revision, &r.Feedback, &r.FeedbackReason, &until); err != nil {
		return r, errx.Wrap("read a context change", err)
	}
	var idErr, stampErr error
	r.Item, idErr = domain.ParseContextItemID(id)
	r.ChangedAt, stampErr = parseTime(stamp)
	var evidenceErr error
	if evidenceID.Valid {
		r.Source.Evidence, evidenceErr = domain.ParseEvidenceID(evidenceID.String)
		r.Source.Revision = domain.Revision(revision.Int64)
	}
	var deferErr error
	if until.Valid {
		r.DeferredUntil, deferErr = parseTime(until.String)
	}
	if err := errors.Join(idErr, stampErr, evidenceErr, deferErr); err != nil {
		return application.ContextChange{}, corrupt("read a context change", err)
	}
	return r, nil
}

func (t txn) ExposeContextChange(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID, sequence int64, at time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO context_change_reads (workspace_id, principal_id, change_sequence, exposed_at)
          VALUES (?, ?, ?, ?) ON CONFLICT (workspace_id, principal_id, change_sequence) DO NOTHING`,
		ws.String(), p.String(), sequence, formatTime(at))
	return insertError("record the exposed context change", err)
}

func (t txn) MarkContextChangeSeen(ctx context.Context, q application.ContextChangeQuery, sequence int64, at time.Time) (bool, error) {
	var exposed, seen sql.NullString
	err := t.tx.QueryRowContext(ctx, `SELECT r.exposed_at, r.seen_at FROM context_change_reads AS r
          JOIN context_changes AS c ON c.workspace_id = r.workspace_id AND c.sequence = r.change_sequence
          WHERE r.workspace_id = ? AND r.principal_id = ? AND r.change_sequence = ?
            AND c.target_kind = ? AND c.target_id = ?`, q.Workspace.String(), q.Principal.String(), sequence,
		q.Target.Kind(), q.Target.ID()).Scan(&exposed, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, domain.Invalid("change_ids", domain.ReasonInvalidValue, "a change was not exposed in this context")
	}
	if err != nil {
		return false, errx.Wrap("read the exposed context change", err)
	}
	if seen.Valid {
		return false, nil
	}
	stamp, err := parseTime(exposed.String)
	if err != nil {
		return false, corrupt("read the exposure time", err)
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE context_change_reads SET seen_at = ?
          WHERE workspace_id = ? AND principal_id = ? AND change_sequence = ? AND seen_at IS NULL`,
		formatTime(maxInstant(at, stamp)), q.Workspace.String(), q.Principal.String(), sequence)
	if err != nil {
		return false, errx.Wrap("acknowledge the context change", err)
	}
	return true, nil
}

func maxInstant(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}

func restoreContextChanges(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "context change", `SELECT c.sequence, c.target_kind, c.target_id, c.recorded_at,
           i.task_id, i.group_id, v.recorded_at, c.source_revision, d.evidence_revision, r.recorded_at
           FROM context_changes AS c
           JOIN context_items AS i ON i.workspace_id = c.workspace_id AND i.id = c.item_id
           JOIN context_item_versions AS v ON v.workspace_id = c.workspace_id AND v.item_id = c.item_id
              AND v.revision = c.item_revision
           LEFT JOIN context_item_evidence AS d ON d.workspace_id = c.workspace_id AND d.item_id = c.item_id
              AND d.item_revision = c.item_revision AND d.evidence_id = c.source_evidence_id
           LEFT JOIN source_evidence_revisions AS r ON r.workspace_id = c.workspace_id
              AND r.evidence_id = c.source_evidence_id AND r.revision = c.source_revision`, restoreContextChange)
	if err != nil {
		return err
	}
	if err := eachRecord(ctx, tx, "context feedback",
		`SELECT sequence, action, recorded_at, defer_until, reason FROM context_feedback`, restoreContextFeedback); err != nil {
		return err
	}
	return eachRecord(ctx, tx, "context change acknowledgement",
		`SELECT change_sequence, exposed_at, seen_at FROM context_change_reads`, restoreContextChangeRead)
}

func restoreContextChange(row scanner) error {
	var kind, id, changed, recorded string
	var task, group, sourceAt sql.NullString
	var source, cited sql.NullInt64
	if err := row.Scan(&kind, &id, &changed, &task, &group, &recorded, &source, &cited, &sourceAt); err != nil {
		return err
	}
	if (kind != domain.ContextKindTask || task.String != id) && (kind != domain.ContextKindGroup || group.String != id) {
		return errors.New("context change target disagrees with its item")
	}
	at, atErr := parseTime(changed)
	version, versionErr := parseTime(recorded)
	if err := errors.Join(atErr, versionErr); err != nil {
		return err
	}
	if at.Before(version) {
		return errors.New("context change precedes the cited item version")
	}
	if source.Valid {
		updated, err := parseTime(sourceAt.String)
		if err != nil {
			return err
		}
		if !cited.Valid || source.Int64 <= cited.Int64 || !at.Equal(maxInstant(version, updated)) {
			return errors.New("context change disagrees with the source or cited evidence revision")
		}
	}
	return nil
}

func restoreContextChangeRead(row scanner) error {
	var exposed string
	var seen sql.NullString
	if err := row.Scan(&exposed, &seen); err != nil {
		return err
	}
	at, err := parseTime(exposed)
	if err != nil || !seen.Valid {
		return err
	}
	done, err := parseTime(seen.String)
	if err != nil {
		return err
	}
	if done.Before(at) {
		return errors.New("context acknowledgement precedes its exposure")
	}
	return nil
}
