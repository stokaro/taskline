package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

const evidenceRevisionColumns = `revision, version, fingerprint, state, status, due_date, due_at,
       source_updated_at, observed_at, verified_at, recorded_at, change, assignee_fingerprint`

func (t txn) RecordEvidenceRevision(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID,
	r application.EvidenceRevision,
) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_evidence_revisions
        (workspace_id, evidence_id, `+evidenceRevisionColumns+`)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ws.String(), id.String(), int64(r.Revision), r.Version, r.Fingerprint, string(r.State),
		nullable(string(r.Status)), nullable(r.DueDate), nullableTime(r.DueAt), formatTime(r.SourceUpdatedAt),
		formatTime(r.ObservedAt), nullableTime(r.VerifiedAt), formatTime(r.RecordedAt), string(r.Change),
		nullable(r.AssigneeFingerprint))
	return insertError("record material revision of evidence "+id.String(), err)
}

func (t txn) EvidenceRevisions(ctx context.Context, ws domain.WorkspaceID, id domain.EvidenceID, before domain.Revision,
	limit int,
) ([]application.EvidenceRevision, error) {
	query := `SELECT ` + evidenceRevisionColumns + ` FROM source_evidence_revisions WHERE workspace_id = ? AND evidence_id = ?`
	args := []any{ws.String(), id.String()}
	if before != 0 {
		query += ` AND revision < ?`
		args = append(args, int64(before))
	}
	return queryAll(ctx, t.tx, "list evidence revisions", scanEvidenceRevision,
		query+` ORDER BY revision DESC LIMIT ?`, append(args, limit)...)
}

func (t txn) EvidenceRevision(ctx context.Context, ws domain.WorkspaceID, ref domain.EvidenceRef) (application.EvidenceRevision, error) {
	r, err := scanEvidenceRevision(t.tx.QueryRowContext(ctx,
		`SELECT `+evidenceRevisionColumns+` FROM source_evidence_revisions WHERE workspace_id = ? AND evidence_id = ? AND revision = ?`,
		ws.String(), ref.Evidence.String(), int64(ref.Revision)))
	if errors.Is(err, sql.ErrNoRows) {
		return r, errx.Classify(errors.New("the cited evidence revision does not exist"), application.ErrNotFound)
	}
	return r, err
}

func scanEvidenceRevision(row scanner) (application.EvidenceRevision, error) {
	var r application.EvidenceRevision
	var status, dueDate, dueAt, verified, change, assignee sql.NullString
	var state, updated, observed, recorded string
	err := row.Scan(&r.Revision, &r.Version, &r.Fingerprint, &state, &status, &dueDate, &dueAt,
		&updated, &observed, &verified, &recorded, &change, &assignee)
	if err != nil {
		return r, errx.Wrap("read evidence revision", err)
	}
	r.State, r.Status, r.DueDate, r.Change = application.EvidenceState(state), contract.Status(status.String),
		dueDate.String, contract.Change(change.String)
	r.AssigneeFingerprint = assignee.String
	sourceUpdatedAt, updatedErr := parseTime(updated)
	observedAt, observedErr := parseTime(observed)
	recordedAt, recordedErr := parseTime(recorded)
	verifiedAt, verifiedErr := parseOptional(verified, parseTime)
	due, dueErr := parseOptional(dueAt, parseTime)
	if joined := errors.Join(updatedErr, observedErr, recordedErr, verifiedErr, dueErr); joined != nil {
		return application.EvidenceRevision{}, corrupt("read evidence revision", joined)
	}
	r.SourceUpdatedAt, r.ObservedAt, r.RecordedAt, r.VerifiedAt, r.DueAt = sourceUpdatedAt, observedAt, recordedAt, verifiedAt, due
	return r, nil
}

func restoreEvidenceRevisions(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "evidence revision",
		`SELECT evidence_id, `+evidenceRevisionColumns+` FROM source_evidence_revisions`, func(row scanner) error {
			_, err := scanEvidenceRevision(row)
			return err
		})
}
