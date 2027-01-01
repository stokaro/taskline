package sqlite

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/go-extras/errx"
	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (t txn) PurgeableTasks(ctx context.Context, ws domain.WorkspaceID, deletedBy time.Time, limit int) ([]domain.Task, error) {
	// The conditions match the partial index tasks_by_deletion. Stored
	// times have a fixed width, so text order is time order.
	return queryAll(ctx, t.tx, "list the purgeable tasks", scanTask,
		`SELECT `+taskColumns+` FROM tasks
		  WHERE workspace_id = ? AND deleted_at IS NOT NULL AND deleted_at <= ?
		  ORDER BY deleted_at, id LIMIT ?`, ws.String(), formatTime(deletedBy), limit)
}

// The purge of one task, as SQL over the workspace (?1) and the task (?2).
// Every table that refers to tasks without a cascade takes part, and so
// does every column that names a source origin. A migration that adds
// such a table or column adds it here: a step that deletes the task's rows
// to purgeSteps, a branch to taskOrigins when the rows name an origin, and
// a clause to deleteOrphanOrigin. TestPurgeRemovesADeletedTaskAndWhatRefersToIt
// lists both kinds of reference from the schema and fails on a new one.
//
// The query taskOrigins reads the source origins that the task's rows
// name.
const taskOrigins = `SELECT source_origin_id FROM provenance_edges
		WHERE workspace_id = ?1 AND task_id = ?2 AND source_origin_id IS NOT NULL
		UNION SELECT base_origin_id FROM field_overrides
		WHERE workspace_id = ?1 AND task_id = ?2 AND base_origin_id IS NOT NULL
		UNION SELECT source_origin_id FROM task_links
		WHERE workspace_id = ?1 AND task_id = ?2 AND source_origin_id IS NOT NULL
		ORDER BY 1`

// The statement deleteOrphanOrigin deletes the source origin ?2 when no
// row names it any more. A link of another task that names the origin
// keeps it, as an edge does: the foreign key of task_links would refuse
// the delete otherwise.
const deleteOrphanOrigin = `DELETE FROM source_origins WHERE workspace_id = ?1 AND id = ?2
		AND NOT EXISTS (SELECT 1 FROM provenance_edges WHERE workspace_id = ?1 AND source_origin_id = ?2)
		AND NOT EXISTS (SELECT 1 FROM field_overrides WHERE workspace_id = ?1 AND base_origin_id = ?2)
		AND NOT EXISTS (SELECT 1 FROM task_links WHERE workspace_id = ?1 AND source_origin_id = ?2)`

// purgeSteps are the statements that remove the task, in order: first the
// rows that refer to it, the occurrences of its reminders before the
// reminders, then the task. The contacts the task relates stay: a contact
// belongs to the workspace, not to one task. So does the proposal the task
// came from, without the task.
func purgeSteps() []string {
	return []string{
		`UPDATE command_receipts SET result = NULL
		    WHERE workspace_id = ?1 AND result IS NOT NULL
		      AND json_extract(affected, '$[0].kind') = 'review_condition'
		      AND json_extract(affected, '$[0].id') IN
		        (SELECT id FROM review_conditions WHERE workspace_id = ?1 AND task_id = ?2)`,
		`DELETE FROM review_conditions WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM reminder_occurrences WHERE workspace_id = ?1
		    AND reminder_id IN (SELECT id FROM reminders WHERE workspace_id = ?1 AND task_id = ?2)`,
		`DELETE FROM reminders WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM channel_deliveries WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM task_contacts WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM task_links WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM field_overrides WHERE workspace_id = ?1 AND task_id = ?2`,
		`DELETE FROM provenance_edges WHERE workspace_id = ?1 AND task_id = ?2`,
		// The proposal that became the task stays accepted without it, so
		// the source object is not proposed again.
		`UPDATE capture_proposals SET task_id = NULL WHERE workspace_id = ?1 AND task_id = ?2`,
		`UPDATE source_interpretations SET task_id=NULL,task_revision=NULL,result='no_action'
          WHERE workspace_id=?1 AND task_id=?2`,
		`DELETE FROM collection_guides WHERE workspace_id=?1 AND task_id=?2`,
		`DELETE FROM tasks WHERE workspace_id = ?1 AND id = ?2`,
	}
}

// The statement pruneResults drops the stored results that hold one of
// the tasks in the JSON list ?2. A result holds the entity of its command,
// which its affected list names first, so the first ID decides, and the
// index command_receipts_by_result_entity finds the rows without a scan
// of the receipts. A pruned result keeps its key and hash, so a replay is
// still answered with already_applied, but no longer with the task.
const pruneResults = `UPDATE command_receipts SET result = NULL
		WHERE workspace_id = ?1 AND result IS NOT NULL
		  AND json_extract(affected, '$[0].id') IN (SELECT value FROM json_each(?2))`

// PurgeTasks purges each task ([txn.purgeTask]) and then drops the stored
// results that hold any of them in one statement.
func (t txn) PurgeTasks(ctx context.Context, ws domain.WorkspaceID, tasks []domain.Task, at time.Time) error {
	ids := make([]string, 0, len(tasks))
	for i := range tasks {
		if err := t.purgeTask(ctx, tasks[i], at); err != nil {
			return err
		}
		ids = append(ids, tasks[i].ID().String())
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return errx.Wrap("list the purged tasks", err)
	}
	_, err = t.tx.ExecContext(ctx, pruneResults, ws.String(), string(list))
	return errx.Wrap("drop the stored results of the purged tasks", err)
}

// purgeTask writes the ledger entry first, from the task row, and only for
// a task that is deleted at its revision, so a task that a restore brought
// back since it was read is refused before anything is removed. Then it
// removes the task with the rows that refer to it ([purgeSteps]) and the
// source origins that only those rows named. The triggers of migration
// 0010 let the provenance edges go only while the task is deleted, a
// source origin only once no edge names it, and the task only with its
// ledger entry.
func (t txn) purgeTask(ctx context.Context, task domain.Task, at time.Time) error {
	r := task.Record()
	ws, id := r.WorkspaceID.String(), r.ID.String()
	what := "purge task " + id
	res, err := t.tx.ExecContext(ctx,
		`INSERT INTO deleted_ids (workspace_id, entity_kind, id, revision, deleted_at, purged_at)
		 SELECT workspace_id, 'task', id, ?, deleted_at, ? FROM tasks
		  WHERE workspace_id = ? AND id = ? AND revision = ? AND deleted_at IS NOT NULL`,
		int64(r.Revision+1), formatTime(at), ws, id, int64(r.Revision))
	err = updated("deleted task "+id, r.Revision, res, err)
	if err != nil {
		return err
	}
	origins, err := queryAll(ctx, t.tx, what, scanString, taskOrigins, ws, id)
	if err != nil {
		return err
	}
	for _, stmt := range purgeSteps() {
		if _, err := t.tx.ExecContext(ctx, stmt, ws, id); err != nil {
			return errx.Wrap(what, err)
		}
	}
	for _, origin := range origins {
		if _, err := t.tx.ExecContext(ctx, deleteOrphanOrigin, ws, origin); err != nil {
			return errx.Wrap(what, err)
		}
	}
	return nil
}

func scanString(row scanner) (string, error) {
	var s string
	err := row.Scan(&s)
	return s, err
}

// missingTask describes a task that has no row: one the purge removed,
// which the deleted-ID ledger names, or one that never existed. Both are
// [application.ErrNotFound].
func (t txn) missingTask(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) error {
	var one int
	err := t.tx.QueryRowContext(ctx, `SELECT 1 FROM deleted_ids WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()).
		Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return noRow("task", id.String())
	}
	if err != nil {
		return errx.Wrap("look up the task in the deleted-ID ledger", err)
	}
	return errx.Classify(errors.New("the task "+id.String()+" was deleted and purged after its retention window"),
		application.ErrNotFound)
}

// isTriggerAbort reports whether err is the abort of a trigger, such as
// the refusal of an ID that the deleted-ID ledger holds.
func isTriggerAbort(err error) bool {
	var se *msqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_TRIGGER
}
