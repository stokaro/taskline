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

// The columns of a reminder joined with its latest occurrence, which may
// be missing.
const reminderColumns = `r.id, r.workspace_id, r.task_id, r.recipient_id, r.remind_at, r.state, r.generation, r.by_snooze,
       r.revision, r.created_at, r.created_by, r.updated_at,
       o.id, o.generation, o.activation_seq, o.due_at, o.snoozed_until, o.acknowledged_at, o.state`

// The join of a reminder with its latest occurrence: the one of the
// highest generation, which is the only one that can be open.
const reminderFrom = ` FROM reminders r
       LEFT JOIN reminder_occurrences o ON o.workspace_id = r.workspace_id AND o.reminder_id = r.id
        AND o.generation = (SELECT max(generation) FROM reminder_occurrences
                             WHERE workspace_id = r.workspace_id AND reminder_id = r.id)`

func (t txn) Reminders(
	ctx context.Context, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID,
) ([]domain.Reminder, error) {
	return queryAll(ctx, t.tx, "list the reminders of task "+task.String(), scanReminder,
		`SELECT `+reminderColumns+reminderFrom+`
		 WHERE r.workspace_id = ?1 AND r.task_id = ?2 AND (?3 = '' OR r.recipient_id = ?3)
		   AND r.state IN ('active', 'disabled')
		 ORDER BY r.created_at, r.id`,
		ws.String(), task.String(), recipientArg(recipient))
}

func (t txn) Reminder(ctx context.Context, ws domain.WorkspaceID, id domain.ReminderID) (domain.Reminder, error) {
	m, err := scanReminder(t.tx.QueryRowContext(ctx, `SELECT `+reminderColumns+reminderFrom+`
		 WHERE r.workspace_id = ? AND r.id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Reminder{}, errx.Classify(errors.New("the reminder does not exist"), application.ErrNotFound)
	}
	return m, err
}

// recipientArg is the recipient as a query argument: "" for every one.
func recipientArg(p domain.PrincipalID) string {
	if p.IsZero() {
		return ""
	}
	return p.String()
}

func (t txn) PassedReminders(
	ctx context.Context, ws domain.WorkspaceID, by time.Time, after domain.ReminderID, limit int,
) ([]domain.Reminder, error) {
	return queryAll(ctx, t.tx, "list the reminders whose time passed", scanReminder,
		`SELECT `+reminderColumns+reminderFrom+`
		 WHERE r.workspace_id = ?1 AND r.state = 'active' AND r.remind_at <= ?2 AND r.id > ?3
		   AND NOT EXISTS (SELECT 1 FROM reminder_occurrences p
		                    WHERE p.workspace_id = r.workspace_id AND p.reminder_id = r.id AND p.state IN ('pending', 'snoozed'))
		 ORDER BY r.id LIMIT ?4`,
		ws.String(), formatTime(by), afterArg(after), limit)
}

// afterArg is a cursor as a query argument: "" sorts before every ID.
func afterArg(id domain.ReminderID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

func (t txn) Occurrence(ctx context.Context, ws domain.WorkspaceID, id domain.OccurrenceID) (application.StoredOccurrence, error) {
	var (
		reminder, task, oid, dueAt, state string
		snoozedUntil, acknowledgedAt      sql.NullString
		generation, activation            int64
	)
	err := t.tx.QueryRowContext(ctx, `SELECT o.reminder_id, r.task_id, o.id, o.generation, o.activation_seq, o.due_at,
		       o.snoozed_until, o.acknowledged_at, o.state
		  FROM reminder_occurrences o
		  JOIN reminders r ON r.workspace_id = o.workspace_id AND r.id = o.reminder_id
		 WHERE o.workspace_id = ? AND o.id = ?`, ws.String(), id.String()).
		Scan(&reminder, &task, &oid, &generation, &activation, &dueAt, &snoozedUntil, &acknowledgedAt, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return application.StoredOccurrence{}, errx.Classify(errors.New("the occurrence "+id.String()+" does not exist"),
			application.ErrNotFound)
	}
	if err != nil {
		return application.StoredOccurrence{}, errx.Wrap("read an occurrence", err)
	}
	o := application.StoredOccurrence{}
	var errs []error
	o.Reminder, err = domain.ParseReminderID(reminder)
	errs = append(errs, err)
	o.Task, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	o.OccurrenceRecord, err = occurrenceRecord(storedOccurrence{
		id: sql.NullString{String: oid, Valid: true}, generation: sql.NullInt64{Int64: generation, Valid: true},
		activation: sql.NullInt64{Int64: activation, Valid: true}, dueAt: sql.NullString{String: dueAt, Valid: true},
		snoozedUntil: snoozedUntil, acknowledgedAt: acknowledgedAt, state: sql.NullString{String: state, Valid: true},
	})
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return application.StoredOccurrence{}, corrupt("read occurrence "+id.String(), joined)
	}
	return o, nil
}

func (t txn) InsertReminder(ctx context.Context, m domain.Reminder) error {
	r := m.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO reminders (workspace_id, id, task_id, recipient_id, remind_at, state, generation,
		       by_snooze, revision, created_at, created_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID.String(), r.ID.String(), r.TaskID.String(), r.Recipient.String(), formatTime(r.At), string(r.State),
		r.Generation, r.BySnooze, int64(r.Revision), formatTime(r.CreatedAt), r.CreatedBy.String(), formatTime(r.UpdatedAt))
	if err != nil {
		return insertError("insert a reminder", err)
	}
	return t.saveOccurrence(ctx, r)
}

func (t txn) UpdateReminder(ctx context.Context, m domain.Reminder, expected domain.Revision) error {
	r := m.Record()
	res, err := t.tx.ExecContext(ctx, `UPDATE reminders
		   SET remind_at = ?, state = ?, generation = ?, by_snooze = ?, revision = ?, updated_at = ?
		 WHERE workspace_id = ? AND id = ? AND revision = ?`,
		formatTime(r.At), string(r.State), r.Generation, r.BySnooze, int64(r.Revision), formatTime(r.UpdatedAt),
		r.WorkspaceID.String(), r.ID.String(), int64(expected))
	if uerr := updated("reminder "+r.ID.String(), expected, res, err); uerr != nil {
		return uerr
	}
	return t.saveOccurrence(ctx, r)
}

// saveOccurrence stores the current occurrence of the reminder, new or
// changed. An occurrence keeps its reminder, generation, activation and
// due time; only its state and its times change.
func (t txn) saveOccurrence(ctx context.Context, r domain.ReminderRecord) error {
	o := r.Current
	if o.ID.IsZero() {
		return nil
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO reminder_occurrences (workspace_id, id, reminder_id, generation, activation_seq,
		       due_at, snoozed_until, acknowledged_at, state)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, id) DO UPDATE SET
		  snoozed_until = excluded.snoozed_until, acknowledged_at = excluded.acknowledged_at, state = excluded.state`,
		r.WorkspaceID.String(), o.ID.String(), r.ID.String(), o.Generation, o.ActivationSeq, formatTime(o.DueAt),
		nullableTime(o.SnoozedUntil), nullableTime(o.AcknowledgedAt), string(o.State))
	if err != nil {
		return errx.Wrap("save the occurrence of a reminder", err)
	}
	return nil
}

// storedOccurrence is an occurrence as the joined columns hold it; every
// column is NULL for a reminder without one.
type storedOccurrence struct {
	id, dueAt, snoozedUntil, acknowledgedAt, state sql.NullString
	generation, activation                         sql.NullInt64
}

func occurrenceRecord(s storedOccurrence) (domain.OccurrenceRecord, error) {
	if !s.id.Valid {
		return domain.OccurrenceRecord{}, nil
	}
	o := domain.OccurrenceRecord{
		Generation: s.generation.Int64, ActivationSeq: s.activation.Int64, State: domain.OccurrenceState(s.state.String),
	}
	var errs []error
	var err error
	o.ID, err = domain.ParseOccurrenceID(s.id.String)
	errs = append(errs, err)
	o.DueAt, err = parseTime(s.dueAt.String)
	errs = append(errs, err)
	if s.snoozedUntil.Valid {
		o.SnoozedUntil, err = parseTime(s.snoozedUntil.String)
		errs = append(errs, err)
	}
	if s.acknowledgedAt.Valid {
		o.AcknowledgedAt, err = parseTime(s.acknowledgedAt.String)
		errs = append(errs, err)
	}
	return o, errors.Join(errs...)
}

func scanReminder(row scanner) (domain.Reminder, error) {
	var (
		id, ws, task, recipient, at, state, createdAt, createdBy, updatedAt string
		generation, revision                                                int64
		bySnooze                                                            bool
		o                                                                   storedOccurrence
	)
	err := row.Scan(&id, &ws, &task, &recipient, &at, &state, &generation, &bySnooze, &revision, &createdAt, &createdBy,
		&updatedAt, &o.id, &o.generation, &o.activation, &o.dueAt, &o.snoozedUntil, &o.acknowledgedAt, &o.state)
	if err != nil {
		return domain.Reminder{}, errx.Wrap("read a reminder", err)
	}
	r := domain.ReminderRecord{
		State: domain.ReminderState(state), Generation: generation, BySnooze: bySnooze, Revision: domain.Revision(revision),
	}
	var errs []error
	r.ID, err = domain.ParseReminderID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.TaskID, err = domain.ParseTaskID(task)
	errs = append(errs, err)
	r.Recipient, err = domain.ParsePrincipalID(recipient)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.At, err = parseTime(at)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	r.Current, err = occurrenceRecord(o)
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.Reminder{}, corrupt("read reminder "+id, joined)
	}
	m, err := domain.NewReminder(r)
	if err != nil {
		return domain.Reminder{}, corrupt("read reminder "+id, err)
	}
	return m, nil
}
