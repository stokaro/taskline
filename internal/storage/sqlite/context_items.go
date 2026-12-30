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

const contextItemColumns = `i.workspace_id, i.id, i.task_id, i.group_id, v.revision, v.kind, v.state, v.text,
       v.reason, v.effective_from, v.effective_until, v.observed_at, v.recorded_at, v.recorded_by, v.keep_field, v.task_revision`

func (t txn) ContextItem(ctx context.Context, ws domain.WorkspaceID, id domain.ContextItemID, rev domain.Revision,
) (domain.ContextItem, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+contextItemColumns+` FROM context_items i JOIN context_item_versions v
           ON v.workspace_id = i.workspace_id AND v.item_id = i.id
         WHERE i.workspace_id = ?1 AND i.id = ?2 AND v.revision = COALESCE(NULLIF(?3, 0), i.head_revision)`,
		ws.String(), id.String(), int64(rev))
	return readContextItem(ctx, t.tx, row)
}

func (t txn) ContextItemIDs(ctx context.Context, ws domain.WorkspaceID, target domain.ContextTarget, after domain.ContextItemID,
	limit int, snapshotAt time.Time,
) ([]domain.ContextItemID, error) {
	if !snapshotAt.IsZero() {
		return queryAll(ctx, t.tx, "list applicable context items", scanContextItemID,
			`SELECT i.id FROM context_items i JOIN context_item_versions v
     ON v.workspace_id=i.workspace_id AND v.item_id=i.id AND v.revision=i.head_revision
    WHERE i.workspace_id=?1 AND i.task_id IS ?2 AND i.group_id IS ?3 AND i.id>?4
     AND v.state IN ('current','proposed','disputed')
     AND (v.effective_from IS NULL OR v.effective_from <= ?5)
     AND (v.effective_until IS NULL OR v.effective_until > ?5)
    ORDER BY i.id LIMIT ?6`, ws.String(), nullable(target.Task().String()), nullable(target.Group().String()),
			after.String(), formatTime(snapshotAt), limit)
	}
	return queryAll(ctx, t.tx, "list context items", scanContextItemID,
		`SELECT id FROM context_items WHERE workspace_id = ? AND task_id IS ? AND group_id IS ? AND id > ? ORDER BY id LIMIT ?`,
		ws.String(), nullable(target.Task().String()), nullable(target.Group().String()), after.String(), limit)
}

func (t txn) ContextItemDependents(ctx context.Context, ws domain.WorkspaceID, evidence domain.EvidenceID, after domain.ContextItemID,
	limit int,
) ([]domain.ContextItemID, error) {
	return queryAll(ctx, t.tx, "list context item dependents", scanContextItemID,
		`SELECT item_id FROM context_item_evidence WHERE workspace_id = ? AND evidence_id = ? AND is_head = 1
          AND item_id > ? ORDER BY item_id LIMIT ?`, ws.String(), evidence.String(), after.String(), limit)
}

func scanContextItemID(row scanner) (domain.ContextItemID, error) {
	var id string
	if err := row.Scan(&id); err != nil {
		return domain.ContextItemID{}, errx.Wrap("read context item ID", err)
	}
	value, err := domain.ParseContextItemID(id)
	if err != nil {
		return domain.ContextItemID{}, corrupt("read context item ID", err)
	}
	return value, nil
}

func (t txn) AppendContextItem(ctx context.Context, i domain.ContextItem) error {
	if i.Revision == 1 {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO context_items (workspace_id, id, task_id, group_id, head_revision)
            VALUES (?, ?, ?, ?, 1)`, i.Workspace.String(), i.ID.String(), nullable(i.Target.Task().String()),
			nullable(i.Target.Group().String()))
		if err != nil {
			return insertError("create context item", err)
		}
	}
	if err := t.insertContextItemRevision(ctx, i); err != nil {
		return err
	}
	if i.Revision > 1 {
		return t.advanceContextItemHead(ctx, i)
	}
	return nil
}

func (t txn) insertContextItemRevision(ctx context.Context, i domain.ContextItem) error {
	s := &i.Statement
	_, err := t.tx.ExecContext(ctx, `INSERT INTO context_item_versions
        (workspace_id, item_id, revision, kind, state, text, reason, effective_from, effective_until,
         observed_at, recorded_at, recorded_by, keep_field, task_revision)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.Workspace.String(), i.ID.String(), int64(i.Revision),
		string(s.Kind), string(s.State), s.Text, s.Reason, nullableTime(s.EffectiveFrom), nullableTime(s.EffectiveUntil),
		formatTime(i.ObservedAt), formatTime(i.RecordedAt), i.RecordedBy.String(), s.KeepField, s.TaskRevision)
	if err != nil {
		return insertError("record context item version", err)
	}
	for _, ref := range s.Evidence {
		_, err := t.tx.ExecContext(ctx, `INSERT INTO context_item_evidence
            (workspace_id, item_id, item_revision, evidence_id, evidence_revision, is_head) VALUES (?, ?, ?, ?, ?, 1)`,
			i.Workspace.String(), i.ID.String(), int64(i.Revision), ref.Evidence.String(), int64(ref.Revision))
		if err != nil {
			return insertError("record context item evidence", err)
		}
	}
	return nil
}

func (t txn) advanceContextItemHead(ctx context.Context, i domain.ContextItem) error {
	ws, id, previous := i.Workspace.String(), i.ID.String(), int64(i.Revision-1)
	result, err := t.tx.ExecContext(ctx, `UPDATE context_items SET head_revision = ? WHERE workspace_id = ? AND id = ?
          AND head_revision = ?`, int64(i.Revision), ws, id, previous)
	count, err := rowsOf(result, err)
	if err != nil {
		return errx.Wrap("advance context item head", err)
	}
	if count != 1 {
		return application.ErrRevisionConflict
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE context_item_evidence SET is_head = 0 WHERE workspace_id = ? AND item_id = ?
          AND item_revision = ?`, ws, id, previous)
	return errx.Wrap("replace context item evidence lookup", err)
}

func readContextItem(ctx context.Context, tx *sql.Tx, row scanner) (domain.ContextItem, error) {
	i, err := scanContextItem(row)
	if err != nil {
		return domain.ContextItem{}, err
	}
	refs, err := queryAll(ctx, tx, "list context item evidence", scanContextItemEvidence,
		`SELECT evidence_id, evidence_revision FROM context_item_evidence WHERE workspace_id = ? AND item_id = ?
          AND item_revision = ? ORDER BY evidence_id`, i.Workspace.String(), i.ID.String(), int64(i.Revision))
	if err != nil {
		return domain.ContextItem{}, err
	}
	i.Statement.Evidence = refs
	if err := i.Check(); err != nil {
		return domain.ContextItem{}, corrupt("read context item", err)
	}
	return i, nil
}

func scanContextItemEvidence(row scanner) (domain.EvidenceRef, error) {
	var raw string
	var revision domain.Revision
	if err := row.Scan(&raw, &revision); err != nil {
		return domain.EvidenceRef{}, errx.Wrap("read context item evidence", err)
	}
	id, err := domain.ParseEvidenceID(raw)
	if err != nil {
		return domain.EvidenceRef{}, corrupt("read context item evidence", err)
	}
	return domain.EvidenceRef{Evidence: id, Revision: revision}, nil
}

func scanContextItem(row scanner) (domain.ContextItem, error) {
	var i domain.ContextItem
	var ws, id, actor, observed, recorded string
	var task, group, from, until sql.NullString
	err := row.Scan(&ws, &id, &task, &group, &i.Revision, &i.Statement.Kind, &i.Statement.State, &i.Statement.Text,
		&i.Statement.Reason, &from, &until, &observed, &recorded, &actor, &i.Statement.KeepField, &i.Statement.TaskRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return i, errx.Classify(errors.New("the context item revision does not exist"), application.ErrNotFound)
	}
	if err != nil {
		return i, errx.Wrap("read context item version", err)
	}
	var errs []error
	i.Workspace, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	i.ID, err = domain.ParseContextItemID(id)
	errs = append(errs, err)
	i.RecordedBy, err = domain.ParsePrincipalID(actor)
	errs = append(errs, err)
	i.Target, err = storedContextItemTarget(task, group)
	errs = append(errs, err, readContextItemTimes(&i, from, until, observed, recorded))
	if err := errors.Join(errs...); err != nil {
		return i, corrupt("read context item version", err)
	}
	return i, nil
}

func storedContextItemTarget(task, group sql.NullString) (domain.ContextTarget, error) {
	switch {
	case task.Valid:
		return domain.ParseContextTarget(domain.ContextKindTask, task.String)
	case group.Valid:
		return domain.ParseContextTarget(domain.ContextKindGroup, group.String)
	default:
		return domain.ContextTarget{}, nil
	}
}

func readContextItemTimes(i *domain.ContextItem, from, until sql.NullString, observed, recorded string) error {
	var err error
	var errs []error
	i.ObservedAt, err = parseTime(observed)
	errs = append(errs, err)
	i.RecordedAt, err = parseTime(recorded)
	errs = append(errs, err)
	i.Statement.EffectiveFrom, err = parseOptional(from, parseTime)
	errs = append(errs, err)
	i.Statement.EffectiveUntil, err = parseOptional(until, parseTime)
	return errors.Join(append(errs, err)...)
}

func restoreContextItems(ctx context.Context, tx *sql.Tx) error {
	err := eachRecord(ctx, tx, "context item", `SELECT i.id, `+contextItemColumns+`
          FROM context_items i JOIN context_item_versions v ON v.workspace_id = i.workspace_id AND v.item_id = i.id`,
		func(row scanner) error {
			_, err := readContextItem(ctx, tx, row)
			return err
		})
	if err != nil {
		return err
	}
	var invalid bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM context_item_evidence e JOIN context_items i
        ON i.workspace_id = e.workspace_id AND i.id = e.item_id WHERE e.is_head <> (i.head_revision = e.item_revision))`).Scan(&invalid)
	if err != nil {
		return errx.Wrap("check context item evidence lookup", err)
	}
	if invalid {
		return corrupt("check context item evidence lookup", errors.New("a stored dependency disagrees with its item head"))
	}
	return nil
}

func (t txn) RetainedFields(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, revision domain.Revision,
	ref domain.EvidenceRef,
) ([]string, error) {
	return queryAll(ctx, t.tx, "read retained fields", func(row scanner) (string, error) {
		var field string
		err := row.Scan(&field)
		return field, err
	}, `SELECT DISTINCT v.keep_field FROM context_item_evidence e
   JOIN context_items i ON i.workspace_id=e.workspace_id AND i.id=e.item_id AND i.head_revision=e.item_revision
   JOIN context_item_versions v ON v.workspace_id=i.workspace_id AND v.item_id=i.id AND v.revision=i.head_revision
  WHERE e.workspace_id=? AND e.evidence_id=? AND e.evidence_revision=? AND e.is_head=1
    AND i.task_id=? AND v.task_revision=?`, ws.String(), ref.Evidence.String(), ref.Revision, task.String(), revision)
}
