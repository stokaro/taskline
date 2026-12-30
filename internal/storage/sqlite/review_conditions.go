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

const reviewColumns = `workspace_id, id, task_id, recipient_id, revision, state, review_at, time_zone, started_at, updated_at,
       predicate_kind, predicate_connection_id, predicate_resource, predicate_thread, predicate_object, predicate_actor,
       reminder_id, resolved_by, evidence_id, evidence_revision`

func (t txn) ReviewCondition(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID,
	recipient domain.PrincipalID,
) (domain.ReviewCondition, bool, error) {
	r, err := scanReview(t.tx.QueryRowContext(ctx, `SELECT `+reviewColumns+` FROM review_conditions
        WHERE workspace_id = ? AND task_id = ? AND recipient_id = ?`, ws.String(), task.String(), recipient.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ReviewCondition{}, false, nil
	}
	return r, err == nil, err
}

func (t txn) Reviews(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, after domain.ReviewConditionID,
	limit int,
) ([]domain.ReviewCondition, error) {
	return queryAll(ctx, t.tx, "list review conditions", scanReview, `SELECT `+reviewColumns+` FROM review_conditions
          WHERE workspace_id = ? AND recipient_id = ? AND id > ?
            AND NOT EXISTS (SELECT 1 FROM task_aliases a WHERE a.workspace_id=review_conditions.workspace_id
                            AND a.member_id=review_conditions.task_id)
          ORDER BY id LIMIT ?`, ws.String(), recipient.String(),
		after.String(), limit)
}

func (t txn) ReviewsToCheck(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, through time.Time,
	limit int,
) ([]domain.ReviewCondition, error) {
	return queryAll(ctx, t.tx, "find reviews ready for a source check", scanReview, `SELECT `+reviewColumns+`
          FROM review_conditions
          WHERE workspace_id = ? AND recipient_id = ? AND state = 'waiting'
            AND predicate_kind IS NOT NULL AND review_at <= ?
            AND NOT EXISTS (SELECT 1 FROM review_source_checks AS c
                WHERE c.workspace_id = review_conditions.workspace_id AND c.review_id = review_conditions.id
                  AND c.review_revision = review_conditions.revision)
            AND EXISTS (SELECT 1 FROM tasks AS t
                WHERE t.workspace_id = review_conditions.workspace_id AND t.id = review_conditions.task_id
                  AND t.status IN ('open', 'in_progress', 'waiting') AND t.deleted_at IS NULL AND t.archived_at IS NULL)
          ORDER BY review_at, id LIMIT ?`, ws.String(), recipient.String(), formatTime(through), limit)
}

func (t txn) RecordReviewSourceCheck(ctx context.Context, r *domain.ReviewCondition, at time.Time) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO review_source_checks (workspace_id, review_id, review_revision, checked_at)
          VALUES (?, ?, ?, ?)
          ON CONFLICT (workspace_id, review_id) DO UPDATE SET
            review_revision = excluded.review_revision, checked_at = excluded.checked_at
          WHERE review_source_checks.review_revision < excluded.review_revision`,
		r.Workspace.String(), r.ID.String(), int64(r.Revision), formatTime(at))
	return insertError("record the review source check", err)
}

func (t txn) ReviewTimes(ctx context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID,
	tasks []domain.TaskID,
) (map[domain.TaskID]time.Time, error) {
	if len(tasks) == 0 {
		return map[domain.TaskID]time.Time{}, nil
	}
	args := []any{ws.String(), recipient.String()}
	for _, id := range tasks {
		args = append(args, id.String())
	}
	rows, err := queryAll(ctx, t.tx, "read pending review times", scanReviewTime,
		`SELECT task_id, review_at FROM review_conditions WHERE workspace_id = ? AND recipient_id = ? AND state = 'waiting'
          AND task_id IN (`+placeholders(len(tasks))+`)`, args...)
	if err != nil {
		return nil, err
	}
	out := make(map[domain.TaskID]time.Time, len(rows))
	for _, row := range rows {
		out[row.task] = row.at
	}
	return out, nil
}

type pendingReviewTime struct {
	task domain.TaskID
	at   time.Time
}

func scanReviewTime(row scanner) (pendingReviewTime, error) {
	var id, at string
	if err := row.Scan(&id, &at); err != nil {
		return pendingReviewTime{}, errx.Wrap("read pending review time", err)
	}
	task, idErr := domain.ParseTaskID(id)
	instant, timeErr := parseTime(at)
	if err := errors.Join(idErr, timeErr); err != nil {
		return pendingReviewTime{}, corrupt("read pending review time", err)
	}
	return pendingReviewTime{task: task, at: instant}, nil
}

func (t txn) ReviewForReminder(ctx context.Context, ws domain.WorkspaceID, reminder domain.ReminderID,
) (domain.ReviewCondition, bool, error) {
	r, err := scanReview(t.tx.QueryRowContext(ctx, `SELECT `+reviewColumns+` FROM review_conditions
          WHERE workspace_id = ? AND reminder_id = ?`, ws.String(), reminder.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ReviewCondition{}, false, nil
	}
	return r, err == nil, err
}

func (t txn) MatchingReviews(
	ctx context.Context, event application.ReviewObservation, after domain.ReviewConditionID, limit int,
) ([]domain.ReviewCondition, error) {
	p := event.Predicate
	args := []any{event.Workspace.String(), p.Connection.String(), p.Resource, formatTime(event.At), after.String()}
	query := `SELECT ` + reviewColumns + ` FROM review_conditions
        WHERE workspace_id = ? AND predicate_connection_id = ? AND predicate_resource = ?
          AND started_at < ? AND state = 'waiting' AND id > ?`
	switch p.Kind {
	case domain.ReviewReply:
		query += ` AND predicate_kind = 'reply' AND predicate_thread = ? AND (predicate_actor IS NULL OR predicate_actor = ?)`
		args = append(args, p.Thread, p.ExpectedActor)
	case domain.ReviewSourceDone:
		query += ` AND predicate_kind = 'source_done' AND predicate_object = ?`
		args = append(args, p.ExternalID)
	default:
		return []domain.ReviewCondition{}, nil
	}
	return queryAll(ctx, t.tx, "find reviews for source event", scanReview, query+` ORDER BY id LIMIT ?`, append(args, limit)...)
}

func (t txn) OpenReviewsOnTask(ctx context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ReviewCondition, error) {
	return queryAll(ctx, t.tx, "read task's waiting reviews", scanReview, `SELECT `+reviewColumns+` FROM review_conditions
        WHERE workspace_id = ? AND task_id = ? AND state = 'waiting' ORDER BY recipient_id`, ws.String(), task.String())
}

func (t txn) SaveReview(ctx context.Context, r domain.ReviewCondition) error {
	p := r.Predicate
	res, err := t.tx.ExecContext(ctx, `INSERT INTO review_conditions (`+reviewColumns+`)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT (workspace_id, id) DO UPDATE SET
            revision = excluded.revision, state = excluded.state, review_at = excluded.review_at, time_zone = excluded.time_zone,
            started_at = excluded.started_at, updated_at = excluded.updated_at, predicate_kind = excluded.predicate_kind,
            predicate_connection_id = excluded.predicate_connection_id, predicate_resource = excluded.predicate_resource,
            predicate_thread = excluded.predicate_thread, predicate_object = excluded.predicate_object,
            predicate_actor = excluded.predicate_actor, reminder_id = excluded.reminder_id, resolved_by = excluded.resolved_by,
            evidence_id = excluded.evidence_id, evidence_revision = excluded.evidence_revision
        WHERE review_conditions.revision = excluded.revision - 1 AND review_conditions.task_id = excluded.task_id
          AND review_conditions.recipient_id = excluded.recipient_id`,
		r.Workspace.String(), r.ID.String(), r.Task.String(), r.Recipient.String(), int64(r.Revision), string(r.State),
		formatTime(r.ReviewAt), r.TimeZone, formatTime(r.StartedAt), formatTime(r.UpdatedAt), nullable(string(p.Kind)),
		nullable(p.Connection.String()), nullable(p.Resource), nullable(p.Thread), nullable(p.ExternalID), nullable(p.ExpectedActor),
		nullable(r.Reminder.String()), nullable(r.ResolvedBy.String()), nullable(r.Evidence.Evidence.String()),
		optionalReviewRevision(r.Evidence.Revision))
	count, err := rowsOf(res, err)
	if err != nil {
		return insertError("save review condition", err)
	}
	if count != 1 {
		return application.ErrRevisionConflict
	}
	return nil
}

func optionalReviewRevision(revision domain.Revision) any {
	if revision == 0 {
		return nil
	}
	return int64(revision)
}

type storedReview struct {
	ws, id, task, recipient, state, at, started, updated   string
	predicate, connection, resource, thread, object, actor sql.NullString
	reminder, resolvedBy, evidence                         sql.NullString
	evidenceRevision                                       sql.NullInt64
}

func scanReview(row scanner) (domain.ReviewCondition, error) {
	var r domain.ReviewCondition
	var v storedReview
	err := row.Scan(&v.ws, &v.id, &v.task, &v.recipient, &r.Revision, &v.state, &v.at, &r.TimeZone, &v.started, &v.updated,
		&v.predicate, &v.connection, &v.resource, &v.thread, &v.object, &v.actor, &v.reminder, &v.resolvedBy, &v.evidence,
		&v.evidenceRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if err != nil {
		return r, errx.Wrap("read review condition", err)
	}
	r.State = domain.ReviewState(v.state)
	r.Predicate = domain.ReviewPredicate{
		Kind: domain.ReviewPredicateKind(v.predicate.String), Resource: v.resource.String,
		Thread: v.thread.String, ExternalID: v.object.String, ExpectedActor: v.actor.String,
	}
	r.Evidence.Revision = domain.Revision(v.evidenceRevision.Int64)
	if err := errors.Join(decodeReviewIDs(&r, v), decodeReviewTimes(&r, v)); err != nil {
		return domain.ReviewCondition{}, corruptRow("review condition", v.id, err)
	}
	if err := r.Check(); err != nil {
		return domain.ReviewCondition{}, corruptRow("review condition", v.id, err)
	}
	return r, nil
}

func decodeReviewIDs(r *domain.ReviewCondition, v storedReview) error {
	var errs []error
	var err error
	r.Workspace, err = domain.ParseWorkspaceID(v.ws)
	errs = append(errs, err)
	r.ID, err = domain.ParseReviewConditionID(v.id)
	errs = append(errs, err)
	r.Task, err = domain.ParseTaskID(v.task)
	errs = append(errs, err)
	r.Recipient, err = domain.ParsePrincipalID(v.recipient)
	errs = append(errs, err)
	r.Predicate.Connection, err = parseOptional(v.connection, domain.ParseSourceConnectionID)
	errs = append(errs, err)
	r.Reminder, err = parseOptional(v.reminder, domain.ParseReminderID)
	errs = append(errs, err)
	r.ResolvedBy, err = parseOptional(v.resolvedBy, domain.ParsePrincipalID)
	errs = append(errs, err)
	r.Evidence.Evidence, err = parseOptional(v.evidence, domain.ParseEvidenceID)
	return errors.Join(append(errs, err)...)
}

func decodeReviewTimes(r *domain.ReviewCondition, v storedReview) error {
	var errAt, errStarted, errUpdated error
	r.ReviewAt, errAt = parseTime(v.at)
	r.StartedAt, errStarted = parseTime(v.started)
	r.UpdatedAt, errUpdated = parseTime(v.updated)
	return errors.Join(errAt, errStarted, errUpdated)
}

func restoreReviewConditions(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "review condition", `SELECT id, `+reviewColumns+` FROM review_conditions`, func(row scanner) error {
		r, err := scanReview(row)
		if err != nil || r.Reminder.IsZero() {
			return err
		}
		m, err := (txn{tx: tx}).Reminder(ctx, r.Workspace, r.Reminder)
		if err != nil {
			return err
		}
		plan := m.Record()
		if plan.TaskID != r.Task || plan.Recipient != r.Recipient {
			return errors.New("review and reminder must share a task and recipient")
		}
		if plan.State == domain.ReminderActive && (r.State != domain.ReviewWaiting || !plan.At.Equal(r.ReviewAt)) {
			return errors.New("the active reminder must use the waiting review time")
		}
		return nil
	})
}

func restoreReviewSourceChecks(ctx context.Context, tx *sql.Tx) error {
	return eachRecord(ctx, tx, "review source check", `SELECT c.review_id, c.review_revision, c.checked_at, r.revision, r.started_at
          FROM review_source_checks AS c JOIN review_conditions AS r
            ON r.workspace_id = c.workspace_id AND r.id = c.review_id`, func(row scanner) error {
		var checked, started string
		var checkRevision, revision domain.Revision
		if err := row.Scan(&checkRevision, &checked, &revision, &started); err != nil {
			return err
		}
		at, checkErr := parseTime(checked)
		start, startErr := parseTime(started)
		if err := errors.Join(checkErr, startErr); err != nil {
			return err
		}
		if checkRevision > revision || (checkRevision == revision && at.Before(start)) {
			return errors.New("review source check must belong to a saved review revision")
		}
		return nil
	})
}
