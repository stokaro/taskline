package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/schedule"
	"github.com/stokaro/taskline/internal/domain"
)

// scheduleColumns selects a source schedule.
const scheduleColumns = `workspace_id, connection_id, resource, revision, kind, every_seconds, cron, zone, capability,
       jitter_seconds, enabled, last_slot, last_slot_at, pending_revision, pending_slot, attempts, failures, next_at, reason,
       generation, run_id, lease_until, dirty, last_attempt_at, last_complete_at, created_at, updated_at,
       adaptive_min_seconds, adaptive_max_seconds, adaptive_interval_seconds, adaptive_changed, adaptive_reason`

func (t txn) SourceSchedule(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string,
) (application.SourceSchedule, bool, error) {
	s, err := scanSchedule(t.tx.QueryRowContext(ctx, `SELECT `+scheduleColumns+` FROM source_schedules
		 WHERE workspace_id = ? AND connection_id = ? AND resource = ?`, ws.String(), c.String(), resource))
	if errors.Is(err, sql.ErrNoRows) {
		return application.SourceSchedule{}, false, nil
	}
	return s, err == nil, err
}

func (t txn) SourceSchedules(ctx context.Context, ws domain.WorkspaceID) ([]application.SourceSchedule, error) {
	return queryAll(ctx, t.tx, "list source schedules", scanSchedule, `SELECT `+scheduleColumns+` FROM source_schedules
		 WHERE workspace_id = ? ORDER BY connection_id, resource`, ws.String())
}

func (t txn) DueSourceSchedules(
	ctx context.Context, ws domain.WorkspaceID, now time.Time, limit int,
) ([]application.SourceSchedule, error) {
	return queryAll(ctx, t.tx, "list due source schedules", scanSchedule, `SELECT `+scheduleColumns+`
		  FROM source_schedules INDEXED BY source_schedules_by_due
		 WHERE workspace_id = ? AND enabled = 1 AND next_at IS NOT NULL AND next_at <= ?
		 ORDER BY next_at, connection_id, resource LIMIT ?`, ws.String(), formatTime(now), limit)
}

func (t txn) SourceTaskPriority(
	ctx context.Context, ws domain.WorkspaceID, connection domain.SourceConnectionID, resource string,
	now time.Time, horizon time.Duration,
) (application.CadenceReason, error) {
	var priority string
	err := t.tx.QueryRowContext(ctx, `WITH available AS (
	    SELECT workspace_id, id FROM source_evidence
	     WHERE workspace_id = ?1 AND connection_id = ?2 AND resource = ?3
	       AND state = 'present' AND verified_at IS NOT NULL
	), linked AS (
	    SELECT task.id, task.pinned, task.deadline_overdue_at
	      FROM available AS e
	      JOIN capture_proposals AS p ON p.workspace_id = e.workspace_id AND p.evidence_id = e.id AND p.state = 'accepted'
	      JOIN tasks AS task ON task.workspace_id = p.workspace_id AND task.id = p.task_id
	     WHERE task.status IN ('open', 'in_progress', 'waiting')
	       AND task.archived_at IS NULL AND task.deleted_at IS NULL
	)
	SELECT CASE
	    WHEN EXISTS (SELECT 1 FROM linked WHERE deadline_overdue_at > ?4 AND deadline_overdue_at <= ?5) THEN ?7
	    WHEN EXISTS (
	        SELECT 1 FROM available AS e
	          JOIN context_item_evidence AS d ON d.workspace_id = e.workspace_id AND d.evidence_id = e.id AND d.is_head = 1
	          JOIN context_item_versions AS v ON v.workspace_id = d.workspace_id AND v.item_id = d.item_id AND v.revision = d.item_revision
	         WHERE v.state = 'disputed' AND (v.effective_until IS NULL OR v.effective_until > ?4)
	    ) THEN ?8
	    WHEN EXISTS (SELECT 1 FROM linked WHERE pinned = 1) THEN ?9
	    WHEN EXISTS (
	        SELECT 1 FROM current_contexts AS current JOIN linked ON linked.id = current.target_id
	         WHERE current.workspace_id = ?1 AND current.target_kind = 'task' AND current.resumed_at >= ?6
	    ) THEN ?10
	    ELSE ''
	END`, ws.String(), connection.String(), resource, formatTime(now), formatTime(now.Add(horizon)),
		formatTime(now.Add(-horizon)), string(application.CadenceDeadline), string(application.CadenceDisputed),
		string(application.CadencePinned), string(application.CadenceCurrent)).Scan(&priority)
	return application.CadenceReason(priority), errx.Wrap("read the linked collection priority", err)
}

func (t txn) SaveSourceSchedule(ctx context.Context, s application.SourceSchedule) error {
	if err := s.Check(); err != nil {
		return errx.Wrap("save the source schedule of "+s.Connection.String(), err)
	}
	var every sql.NullInt64
	if s.Schedule.Kind == schedule.KindInterval {
		every = sql.NullInt64{Int64: int64(s.Schedule.Every / time.Second), Valid: true}
	}
	var pendingRevision sql.NullInt64
	if !s.Pending.IsZero() {
		pendingRevision = sql.NullInt64{Int64: int64(s.Pending.Revision), Valid: true}
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_schedules (`+scheduleColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, connection_id, resource) DO UPDATE SET revision = excluded.revision, kind = excluded.kind,
		    every_seconds = excluded.every_seconds, cron = excluded.cron, zone = excluded.zone, capability = excluded.capability,
		    jitter_seconds = excluded.jitter_seconds, enabled = excluded.enabled, last_slot = excluded.last_slot,
		    last_slot_at = excluded.last_slot_at, pending_revision = excluded.pending_revision,
		    pending_slot = excluded.pending_slot, attempts = excluded.attempts, failures = excluded.failures,
		    next_at = excluded.next_at, reason = excluded.reason, generation = excluded.generation, run_id = excluded.run_id,
		    lease_until = excluded.lease_until, dirty = excluded.dirty, last_attempt_at = excluded.last_attempt_at,
		    last_complete_at = excluded.last_complete_at, updated_at = excluded.updated_at,
		    adaptive_min_seconds = excluded.adaptive_min_seconds, adaptive_max_seconds = excluded.adaptive_max_seconds,
		    adaptive_interval_seconds = excluded.adaptive_interval_seconds, adaptive_changed = excluded.adaptive_changed,
		    adaptive_reason = excluded.adaptive_reason`,
		s.Workspace.String(), s.Connection.String(), s.Resource, int64(s.Revision), string(s.Schedule.Kind), every,
		nullable(s.Schedule.Cron), nullable(s.Schedule.Zone), string(s.Capability), int64(s.Jitter/time.Second), s.Enabled,
		nullable(s.Last.Local), formatTime(s.Last.At), pendingRevision, nullable(s.Pending.Slot), s.Attempts, s.Failures,
		nullableTime(s.NextAt), string(s.Reason), s.Generation, nullable(s.Run.String()), nullableTime(s.LeaseUntil), s.Dirty,
		nullableTime(s.LastAttemptAt), nullableTime(s.LastCompleteAt), formatTime(s.CreatedAt), formatTime(s.UpdatedAt),
		int64(s.Cadence.Minimum/time.Second), int64(s.Cadence.Maximum/time.Second), int64(s.Cadence.Interval/time.Second),
		s.Cadence.Changed, nullable(string(s.Cadence.Reason)))
	return errx.Wrap("save the source schedule of "+s.Connection.String(), err)
}

func scanSchedule(row scanner) (application.SourceSchedule, error) {
	var (
		s                                                application.SourceSchedule
		ws, conn, kind, capability, reason, lastAt       string
		createdAt, updatedAt                             string
		cron, zone, lastSlot, pendingSlot, run, lease    sql.NullString
		nextAt, lastAttempt, lastComplete                sql.NullString
		cadenceReason                                    sql.NullString
		every, pendingRevision                           sql.NullInt64
		revision, jitter, enabled, dirty, attempts, fail int64
		minimum, maximum, cadence                        int64
	)
	err := row.Scan(&ws, &conn, &s.Resource, &revision, &kind, &every, &cron, &zone, &capability, &jitter, &enabled, &lastSlot,
		&lastAt, &pendingRevision, &pendingSlot, &attempts, &fail, &nextAt, &reason, &s.Generation, &run, &lease, &dirty,
		&lastAttempt, &lastComplete, &createdAt, &updatedAt, &minimum, &maximum, &cadence, &s.Cadence.Changed, &cadenceReason)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return application.SourceSchedule{}, err
		}
		return application.SourceSchedule{}, errx.Wrap("read a source schedule", err)
	}
	s.Revision, s.Capability, s.Reason = domain.Revision(revision), domain.AcquisitionCapability(capability),
		application.RefreshReason(reason)
	s.Schedule = schedule.Schedule{
		Kind: schedule.Kind(kind), Every: time.Duration(every.Int64) * time.Second, Cron: cron.String, Zone: zone.String,
	}
	s.Cadence.AdaptiveBounds = application.AdaptiveBounds{
		Minimum: time.Duration(minimum) * time.Second, Maximum: time.Duration(maximum) * time.Second,
	}
	s.Cadence.Interval = time.Duration(cadence) * time.Second
	s.Cadence.Reason = application.CadenceReason(cadenceReason.String)
	s.Jitter, s.Enabled, s.Dirty = time.Duration(jitter)*time.Second, enabled != 0, dirty != 0
	s.Last.Local = lastSlot.String
	s.Pending = application.Occurrence{Revision: domain.Revision(pendingRevision.Int64), Slot: pendingSlot.String}
	s.Attempts, s.Failures = int(attempts), int(fail)
	var errs []error
	s.Workspace, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	s.Connection, err = domain.ParseSourceConnectionID(conn)
	errs = append(errs, err)
	s.Run, err = parseOptional(run, domain.ParseSourceRunID)
	errs = append(errs, err)
	s.Last.At, err = parseTime(lastAt)
	errs = append(errs, err)
	for _, f := range []struct {
		to   *time.Time
		from sql.NullString
	}{{&s.NextAt, nextAt}, {&s.LeaseUntil, lease}, {&s.LastAttemptAt, lastAttempt}, {&s.LastCompleteAt, lastComplete}} {
		*f.to, err = parseOptional(f.from, parseTime)
		errs = append(errs, err)
	}
	s.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	s.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err, s.Check())
	if joined := errors.Join(errs...); joined != nil {
		return application.SourceSchedule{}, corrupt("read the source schedule of "+conn+" "+strconv.Quote(s.Resource), joined)
	}
	return s, nil
}

// runColumns selects a source run.
const runColumns = `id, workspace_id, connection_id, resource, schedule_revision, slot, run_trigger, attempt, missed,
       missed_truncated, generation, state, started_at, lease_until, finished_at, coverage, pages, changes, expirations,
       in_flight, failure, retry_at`

func (t txn) SourceRun(ctx context.Context, ws domain.WorkspaceID, id domain.SourceRunID) (application.SourceRun, error) {
	r, err := scanRun(t.tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM source_runs WHERE workspace_id = ? AND id = ?`,
		ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.SourceRun{}, errx.Classify(errors.New("the source run "+id.String()+" does not exist"),
			application.ErrNotFound)
	}
	return r, err
}

func (t txn) SourceRuns(
	ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, limit int,
) ([]application.SourceRun, error) {
	return queryAll(ctx, t.tx, "list source runs", scanRun, `SELECT `+runColumns+` FROM source_runs
		 WHERE workspace_id = ? AND connection_id = ? AND resource = ?
		 ORDER BY started_at DESC, id DESC LIMIT ?`, ws.String(), c.String(), resource, limit)
}

func (t txn) SaveSourceRun(ctx context.Context, r application.SourceRun) error {
	if err := r.Check(); err != nil {
		return errx.Wrap("save source run "+r.ID.String(), err)
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO source_runs (`+runColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, id) DO UPDATE SET lease_until = excluded.lease_until, state = excluded.state,
		    finished_at = excluded.finished_at,
		    coverage = excluded.coverage, pages = excluded.pages, changes = excluded.changes,
		    expirations = excluded.expirations, in_flight = excluded.in_flight, failure = excluded.failure,
		    retry_at = excluded.retry_at`,
		r.ID.String(), r.Workspace.String(), r.Connection.String(), r.Resource, int64(r.Occurrence.Revision), r.Occurrence.Slot,
		string(r.Trigger), r.Attempt, r.Missed, r.MissedTruncated, r.Generation, string(r.State), formatTime(r.StartedAt),
		formatTime(r.LeaseUntil), nullableTime(r.FinishedAt), nullable(string(r.Coverage)), r.Pages, r.Changes, r.Expirations,
		r.InFlight, nullable(r.Failure), nullableTime(r.RetryAt))
	return errx.Wrap("save source run "+r.ID.String(), err)
}

func (t txn) TrimSourceRuns(ctx context.Context, ws domain.WorkspaceID, c domain.SourceConnectionID, resource string, keep int) error {
	_, err := t.tx.ExecContext(ctx, `DELETE FROM source_runs
		 WHERE workspace_id = ?1 AND connection_id = ?2 AND resource = ?3 AND state <> 'running'
		   AND id NOT IN (SELECT id FROM source_runs WHERE workspace_id = ?1 AND connection_id = ?2 AND resource = ?3
		                   ORDER BY started_at DESC, id DESC LIMIT ?4)`, ws.String(), c.String(), resource, keep)
	return errx.Wrap("trim the source runs of "+c.String(), err)
}

func scanRun(row scanner) (application.SourceRun, error) {
	var (
		r                                         application.SourceRun
		id, ws, conn, trigger, state, started     string
		lease                                     string
		finished, coverage, failure, retryAt      sql.NullString
		revision, truncated, pages, changes, expi int64
		attempt, missed, inFlight                 int64
	)
	err := row.Scan(&id, &ws, &conn, &r.Resource, &revision, &r.Occurrence.Slot, &trigger, &attempt, &missed, &truncated,
		&r.Generation, &state, &started, &lease, &finished, &coverage, &pages, &changes, &expi, &inFlight, &failure, &retryAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return application.SourceRun{}, err
		}
		return application.SourceRun{}, errx.Wrap("read a source run", err)
	}
	r.Occurrence.Revision, r.Trigger, r.State = domain.Revision(revision), application.RunTrigger(trigger), application.RunState(state)
	r.Attempt, r.Missed, r.MissedTruncated = int(attempt), int(missed), truncated != 0
	r.Coverage, r.Pages, r.Changes, r.Expirations = application.Coverage(coverage.String), int(pages), int(changes), int(expi)
	r.InFlight, r.Failure = inFlight != 0, failure.String
	var errs []error
	r.ID, err = domain.ParseSourceRunID(id)
	errs = append(errs, err)
	r.Workspace, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.Connection, err = domain.ParseSourceConnectionID(conn)
	errs = append(errs, err)
	r.StartedAt, err = parseTime(started)
	errs = append(errs, err)
	r.LeaseUntil, err = parseTime(lease)
	errs = append(errs, err)
	r.FinishedAt, err = parseOptional(finished, parseTime)
	errs = append(errs, err)
	r.RetryAt, err = parseOptional(retryAt, parseTime)
	errs = append(errs, err, r.Check())
	if joined := errors.Join(errs...); joined != nil {
		return application.SourceRun{}, corrupt("read source run "+id, joined)
	}
	return r, nil
}

// restoreSchedules reads every source schedule and run back through the
// checks of the command layer.
func restoreSchedules(ctx context.Context, tx *sql.Tx) error {
	const schedules = `SELECT connection_id || ' ' || resource, ` + scheduleColumns + ` FROM source_schedules`
	err := eachRecord(ctx, tx, "source schedule", schedules, func(row scanner) error {
		_, err := scanSchedule(row)
		return err
	})
	if err != nil {
		return err
	}
	return eachRecord(ctx, tx, "source run", `SELECT id, `+runColumns+` FROM source_runs`, func(row scanner) error {
		_, err := scanRun(row)
		return err
	})
}
