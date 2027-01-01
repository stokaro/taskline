package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const pendingEvidence = ` FROM effect_outbox w
 LEFT JOIN source_evidence e ON e.workspace_id=w.workspace_id AND e.id=json_extract(w.payload,'$.evidence_id')
 LEFT JOIN source_schedules s ON s.workspace_id=e.workspace_id AND s.connection_id=e.connection_id AND s.resource=e.resource
 LEFT JOIN source_interpretations i ON i.effect_id=w.id
 WHERE w.kind='source.evidence_changed' AND w.state='pending' AND w.workspace_id=?1
 AND w.not_before<=?2 AND w.created_at<=?3 AND COALESCE(s.enabled,1)=1`

func (t txn) DueEvidence(ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int) ([]string, error) {
	const query = `SELECT w.id` + pendingEvidence + ` ORDER BY w.not_before,w.created_at,w.id LIMIT ?4`
	cutoff := now.Add(-application.ProcessingDebounce)
	return queryAll(ctx, t.tx, "select pending source changes", scanEffectID, query,
		ws.String(), formatTime(now), formatTime(cutoff), limit)
}

func scanEffectID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func (t txn) EvidenceWork(ctx context.Context, ws domain.WorkspaceID, id string, now time.Time) (application.EvidenceWork, bool, error) {
	w := application.EvidenceWork{ID: id, Workspace: ws}
	var evidence string
	var interpreted sql.NullString
	err := t.tx.QueryRowContext(ctx, `SELECT json_extract(w.payload,'$.evidence_id'),json_extract(w.payload,'$.revision'),
 COALESCE(json_extract(w.payload,'$.reason'),'material'),COALESCE(i.rule_id,''),COALESCE(i.rule_version,0),
 COALESCE(i.decision,''),i.interpreted_at`+pendingEvidence+` AND w.id=?4`,
		ws.String(), formatTime(now), formatTime(now.Add(-application.ProcessingDebounce)), id).Scan(
		&evidence, &w.Target.Revision, &w.Reason, &w.RuleID, &w.RuleVersion, &w.Decision, &interpreted)
	if errors.Is(err, sql.ErrNoRows) {
		return w, false, nil
	}
	if err != nil {
		return w, false, err
	}
	if w.Target.Evidence, err = domain.ParseEvidenceID(evidence); err != nil {
		return w, false, err
	}
	w.InterpretedAt, err = parseOptionalTime(interpreted)
	return w, true, err
}

func (t txn) SaveProcessing(ctx context.Context, w *application.EvidenceWork, now time.Time) error {
	state := "pending"
	if w.Superseded {
		state = "canceled"
	} else {
		if err := t.storeReading(ctx, w); err != nil {
			return err
		}
		if !w.ReconciledAt.IsZero() {
			state = "done"
		}
	}
	_, err := t.tx.ExecContext(ctx, `UPDATE effect_outbox SET state=?,updated_at=?,last_error=NULL
 WHERE workspace_id=? AND id=? AND state='pending' AND kind='source.evidence_changed'`,
		state, formatTime(now), w.Workspace.String(), w.ID)
	return err
}

func (t txn) storeReading(ctx context.Context, w *application.EvidenceWork) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_interpretations
 (effect_id,workspace_id,evidence_id,revision,reason,rule_id,rule_version,decision,
  interpreted_at,reconciled_at,result,task_id,task_revision)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(effect_id) DO UPDATE SET rule_id=excluded.rule_id, rule_version=excluded.rule_version,
 decision=excluded.decision,interpreted_at=excluded.interpreted_at,reconciled_at=excluded.reconciled_at,
 result=excluded.result,task_id=excluded.task_id,task_revision=excluded.task_revision`,
		w.ID, w.Workspace.String(), w.Target.Evidence.String(), w.Target.Revision, w.Reason, w.RuleID, w.RuleVersion, w.Decision,
		formatTime(w.InterpretedAt), nullableTime(w.ReconciledAt), nullable(w.Result),
		nullable(w.Task.String()), optionalReviewRevision(w.TaskRevision))
	return insertError("store the source interpretation", err)
}

func (t txn) DeferProcessing(ctx context.Context, ws domain.WorkspaceID, id string, now time.Time) error {
	// Never persist provider text in an outbox error. A poisoned row
	// cannot monopolize a pass, and a later material revision has its own entry.
	_, err := t.tx.ExecContext(ctx, `UPDATE effect_outbox SET attempts=attempts+1,updated_at=?,
 not_before=?,last_error='processing_failed',state=CASE WHEN attempts>=2 THEN 'failed' ELSE 'pending' END
 WHERE workspace_id=? AND id=? AND kind='source.evidence_changed' AND state='pending' AND not_before<=?`,
		formatTime(now), formatTime(now.Add(time.Minute)), ws.String(), id, formatTime(now))
	return err
}

func (t txn) RecheckTargets(ctx context.Context, scope application.FlowScope, limit int) ([]domain.EvidenceRef, error) {
	return queryAll(ctx, t.tx, "select retained evidence to review", scanRecheckTarget, `SELECT e.id,e.revision
 FROM source_evidence e WHERE e.workspace_id=? AND e.connection_id=? AND e.resource=?
 AND e.state='present' AND e.content_removed_at IS NULL
 AND NOT EXISTS (SELECT 1 FROM effect_outbox w WHERE w.workspace_id=e.workspace_id
 AND w.kind='source.evidence_changed' AND json_extract(w.payload,'$.evidence_id')=e.id
 AND json_extract(w.payload,'$.revision')=e.revision AND w.state='pending'
 AND json_extract(w.payload,'$.reason') IN ('review','rule_changed'))
 ORDER BY (SELECT MAX(i.interpreted_at) FROM source_interpretations i
 WHERE i.workspace_id=e.workspace_id AND i.evidence_id=e.id AND i.revision=e.revision) NULLS FIRST,e.id LIMIT ?`,
		scope.Workspace.String(), scope.Connection.String(), scope.Resource, limit)
}

func scanRecheckTarget(row scanner) (domain.EvidenceRef, error) {
	var id string
	var ref domain.EvidenceRef
	if err := row.Scan(&id, &ref.Revision); err != nil {
		return ref, err
	}
	evidence, err := domain.ParseEvidenceID(id)
	ref.Evidence = evidence
	return ref, err
}

func (t txn) SourceProcessing(ctx context.Context, scope application.FlowScope) (application.ProcessingProgress, error) {
	var p application.ProcessingProgress
	var interpreted, reconciled, oldest sql.NullString
	err := t.tx.QueryRowContext(ctx, `WITH work AS (
 SELECT w.id,w.state,w.created_at,w.last_error,i.interpreted_at,i.reconciled_at,
 json_extract(w.payload,'$.revision')=e.revision AND
 (w.state<>'failed' OR NOT EXISTS (SELECT 1 FROM source_interpretations later
  WHERE later.workspace_id=e.workspace_id AND later.evidence_id=e.id AND later.revision=e.revision
  AND later.reconciled_at>=w.updated_at)) AS current_version
 FROM source_evidence e JOIN effect_outbox w ON w.workspace_id=e.workspace_id
 AND w.kind='source.evidence_changed' AND json_extract(w.payload,'$.evidence_id')=e.id
 LEFT JOIN source_interpretations i ON i.effect_id=w.id
 WHERE e.workspace_id=? AND e.connection_id=? AND e.resource=?)
 SELECT MAX(interpreted_at),MAX(reconciled_at),MIN(created_at) FILTER(WHERE current_version AND state IN ('pending','failed')),
 count(*) FILTER(WHERE current_version AND state='pending' AND interpreted_at IS NULL),
 count(*) FILTER(WHERE current_version AND state='pending' AND interpreted_at IS NOT NULL),
 count(*) FILTER(WHERE current_version AND state='failed'),
 count(*) FILTER(WHERE current_version AND state='pending' AND last_error IS NOT NULL),
 count(interpreted_at),count(reconciled_at),count(*) FILTER(WHERE state='canceled') FROM work`,
		scope.Workspace.String(), scope.Connection.String(), scope.Resource).Scan(
		&interpreted, &reconciled, &oldest, &p.PendingInterpretation, &p.PendingReconciliation, &p.Blocked, &p.Deferred,
		&p.Interpreted, &p.Reconciled, &p.Superseded)
	if err != nil {
		return p, err
	}
	if p.InterpretedAt, err = parseOptionalTime(interpreted); err != nil {
		return p, err
	}
	if p.ReconciledAt, err = parseOptionalTime(reconciled); err != nil {
		return p, err
	}
	p.OldestDirty, err = parseOptionalTime(oldest)
	return p, err
}

// A valid outbox entry and a valid evidence revision may still belong to
// different work. Do not resume a checkpoint against the wrong target.
func restoreProcessing(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "source interpretation", `SELECT i.effect_id,'evidence',i.evidence_id
 FROM source_interpretations i JOIN effect_outbox w ON i.effect_id=w.id
 LEFT JOIN tasks t ON t.workspace_id=i.workspace_id AND t.id=i.task_id
 WHERE w.kind<>'source.evidence_changed' OR i.workspace_id<>w.workspace_id
 OR i.evidence_id IS NOT json_extract(w.payload,'$.evidence_id')
 OR i.revision IS NOT json_extract(w.payload,'$.revision')
 OR i.reason<>COALESCE(json_extract(w.payload,'$.reason'),'material')
 OR (w.state='done')<>(i.reconciled_at IS NOT NULL)
 OR i.task_revision>t.revision OR julianday(i.interpreted_at) IS NULL
 OR (i.reconciled_at IS NOT NULL AND julianday(i.reconciled_at) IS NULL)`, missingTarget)
}

// PendingEvidenceStage reads only this revision, so work on other objects
// in the same mailbox cannot make a current task look stale.
func (t txn) PendingEvidenceStage(ctx context.Context, ws domain.WorkspaceID, target domain.EvidenceRef) (string, error) {
	var stage string
	err := t.tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(CASE
 WHEN w.state='failed' THEN 'blocked'
 WHEN i.interpreted_at IS NULL THEN 'interpreting' ELSE 'reconciling' END),'')
 FROM effect_outbox w LEFT JOIN source_interpretations i ON i.effect_id=w.id
 WHERE w.workspace_id=?1 AND w.kind='source.evidence_changed'
 AND json_extract(w.payload,'$.evidence_id')=?2 AND json_extract(w.payload,'$.revision')=?3
 AND (w.state='pending' OR (w.state='failed' AND NOT EXISTS (
 SELECT 1 FROM source_interpretations later WHERE later.workspace_id=?1 AND later.evidence_id=?2
 AND later.revision=?3 AND later.reconciled_at>=w.updated_at)))`,
		ws.String(), target.Evidence.String(), int64(target.Revision)).Scan(&stage)
	return stage, err
}
