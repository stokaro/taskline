package sqlite

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"
	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/postgres"
)

// Update runs fn in a write transaction. The writer has one connection and
// begins with BEGIN IMMEDIATE, so transactions are serialized and take the
// write lock before reading, which the receipt check relies on. Closing
// the store cancels the context of fn, and rolls the transaction back.
func (s *Store) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	ctx, stop, err := s.bind(ctx)
	if err != nil {
		return errx.Wrap("begin a transaction", err)
	}
	defer stop()
	var seqs commitSeqs
	err = s.update(ctx, func(tx *sql.Tx) error {
		seqs = commitSeqs{}
		return fn(ctx, txn{tx: tx, serverSQL: s.installation != "", seqs: &seqs})
	})
	if err == nil {
		s.raiseMark(&seqs)
	}
	return err
}

// View runs fn in a read transaction on a query-only connection. Closing
// the store cancels the context of fn, and ends the transaction.
func (s *Store) View(ctx context.Context, fn func(ctx context.Context, tx application.ReadTx) error) error {
	ctx, stop, err := s.bind(ctx)
	if err != nil {
		return errx.Wrap("begin a read transaction", err)
	}
	defer stop()
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errx.Wrap("begin a read transaction", err)
	}
	return finish(tx, fn(ctx, txn{tx: tx, serverSQL: s.installation != ""}))
}

// bind returns ctx for a transaction, canceled as well when the store
// closes, and the function that releases it once the transaction ended.
// The database/sql package rolls back a transaction whose context is
// canceled, so closing the store ends a transaction whose function never
// returns, such as one stuck in a loop. A transaction cannot begin once Close has
// begun, because Close would not cancel it.
func (s *Store) bind(ctx context.Context) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, errClosed
	}
	ctx, cancel := context.WithCancelCause(ctx)
	r := &running{cancel: cancel}
	s.running[r] = struct{}{}
	return ctx, func() {
		s.mu.Lock()
		delete(s.running, r)
		s.mu.Unlock()
		cancel(nil)
	}, nil
}

func (s *Store) update(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return errx.Wrap("begin a transaction", err)
	}
	if err := fn(tx); err != nil {
		return finish(tx, err)
	}
	if err := tx.Commit(); err != nil {
		return errx.Wrap("commit", err)
	}
	return nil
}

// finish rolls tx back. It returns fnErr unchanged unless the rollback
// itself failed; a transaction that database/sql already ended because its
// context was canceled is not a failure.
func finish(tx *sql.Tx, fnErr error) error {
	err := tx.Rollback()
	if err == nil || errors.Is(err, sql.ErrTxDone) {
		return fnErr
	}
	return errors.Join(fnErr, errx.Wrap("roll back", err))
}

// txn implements application.Tx over one SQL transaction. Its seqs, nil
// in a read transaction, collects the change sequences it takes.
type txn struct {
	serverSQL bool
	tx        *sql.Tx
	seqs      *commitSeqs
}

var _ application.Tx = txn{}

func (t txn) IsMember(ctx context.Context, ws domain.WorkspaceID, p domain.PrincipalID) (bool, error) {
	var one int
	err := t.tx.QueryRowContext(ctx,
		`SELECT 1 FROM workspace_members WHERE workspace_id = ? AND principal_id = ? AND state = 'active'`,
		ws.String(), p.String()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, errx.Wrap("read the membership", err)
}

func (t txn) Workspaces(ctx context.Context, p domain.PrincipalID) (out []domain.WorkspaceID, err error) {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT workspace_id FROM workspace_members WHERE principal_id = ? AND state = 'active' ORDER BY workspace_id`,
		p.String())
	if err != nil {
		return nil, errx.Wrap("list workspaces", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, errx.Wrap("list workspaces", err)
		}
		id, err := domain.ParseWorkspaceID(s)
		if err != nil {
			return nil, corrupt("list workspaces", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("list workspaces", err)
	}
	return out, nil
}

const taskColumns = `id, workspace_id, revision, title, excerpt, details, status, urgency,
       created_at, created_by, updated_at, updated_by, completed_at, canceled_at,
       archived_at, deleted_at, activation_seq, pinned,
       deadline_kind, deadline_date, deadline_at, deadline_zone, deadline_overdue_at,
       group_id, sort_key, organization_assignment, organization_id, resume_note, resume_updated_at, collection_guide`

func (t txn) Task(ctx context.Context, ws domain.WorkspaceID, id domain.TaskID) (domain.Task, error) {
	row := t.tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE workspace_id = ? AND id = ?`,
		ws.String(), id.String())
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Task{}, t.missingTask(ctx, ws, id)
	}
	return task, err
}

func (t txn) Tasks(
	ctx context.Context, ws domain.WorkspaceID, filter application.TaskFilter, after application.Cursor, limit int,
) (out []domain.Task, err error) {
	query, args, err := tasksQuery(ws, filter, after, limit)
	if err != nil {
		return nil, err
	}
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, errx.Wrap("list tasks", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("list tasks", err)
	}
	return out, nil
}

func (t txn) DateDeadlineTasks(
	ctx context.Context, ws domain.WorkspaceID, after domain.TaskID, limit int,
) (out []domain.Task, err error) {
	// The conditions match the partial index tasks_with_date_deadlines,
	// so the query reads only the tasks with a date deadline.
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE workspace_id = ? AND deadline_kind = 'date'`
	args := []any{ws.String()}
	if !after.IsZero() {
		query += ` AND id > ?`
		args = append(args, after.String())
	}
	query += ` ORDER BY id LIMIT ?`
	rows, err := t.tx.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, errx.Wrap("list the tasks with a date deadline", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, task)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("list the tasks with a date deadline", err)
	}
	return out, nil
}

// tasksQuery builds the query of one page of a list.
func tasksQuery(ws domain.WorkspaceID, filter application.TaskFilter, after application.Cursor, limit int) (string, []any, error) {
	cond, err := visibilityCondition(filter.Visibility)
	if err != nil {
		return "", nil, err
	}
	query := `SELECT ` + taskColumns + ` FROM tasks WHERE workspace_id = ? AND ` + cond
	args := []any{ws.String()}
	if len(filter.Statuses) > 0 {
		query += ` AND status IN (?` + strings.Repeat(`, ?`, len(filter.Statuses)-1) + `)`
		for _, st := range filter.Statuses {
			args = append(args, string(st))
		}
	}
	if filter.Inbox {
		query += ` AND group_id IS NULL`
	}
	if len(filter.Groups) > 0 {
		query += ` AND group_id IN (?` + strings.Repeat(`, ?`, len(filter.Groups)-1) + `)`
		for _, g := range filter.Groups {
			args = append(args, g.String())
		}
	}
	if !filter.SnoozedBy.IsZero() {
		query += ` AND EXISTS (
		    SELECT 1 FROM reminders r
		    JOIN reminder_occurrences o ON o.workspace_id = r.workspace_id AND o.reminder_id = r.id
		    WHERE r.workspace_id = tasks.workspace_id AND r.task_id = tasks.id AND r.recipient_id = ?
		      AND o.state = 'snoozed' AND o.snoozed_until > ?
		)`
		args = append(args, filter.SnoozedBy.String(), formatTime(filter.SnoozedAt))
	}
	if filter.Order == application.OrderNext {
		// The order of Next in the app (application.OrderNext); one page
		// from the start.
		query += ` ORDER BY pinned DESC, CASE urgency WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END,
		                    created_at, id LIMIT ?`
		return query, append(args, limit), nil
	}
	if filter.Order == application.OrderManual {
		if !after.IsZero() {
			query += ` AND (sort_key, id) > (?, ?)`
			args = append(args, string(after.Key()), after.TaskID().String())
		}
		query += ` ORDER BY sort_key, id LIMIT ?`
		return query, append(args, limit), nil
	}
	if !after.IsZero() {
		query += ` AND (created_at, id) > (?, ?)`
		args = append(args, formatTime(after.At()), after.TaskID().String())
	}
	query += ` ORDER BY created_at, id LIMIT ?`
	return query, append(args, limit), nil
}

// visibilityCondition returns the condition of the partial index of a
// list. The query repeats it word for word, so SQLite can use the index.
// The application checks the visibility; an unknown one is refused rather
// than listing every task.
func visibilityCondition(v domain.Visibility) (string, error) {
	switch v {
	case domain.VisibilityWorking:
		return `archived_at IS NULL AND deleted_at IS NULL`, nil
	case domain.VisibilityArchived:
		return `archived_at IS NOT NULL AND deleted_at IS NULL AND NOT EXISTS (
                SELECT 1 FROM task_aliases a WHERE a.workspace_id=tasks.workspace_id AND a.member_id=tasks.id)`, nil
	case domain.VisibilityDeleted:
		return `deleted_at IS NOT NULL`, nil
	}
	return "", errors.New("list tasks: unknown visibility " + strconv.Quote(string(v)))
}

type scanner interface {
	Scan(dest ...any) error
}

func scanTask(row scanner) (domain.Task, error) { return scanTaskWith(row) }

// scanTaskWith reads the columns of [taskColumns], and then the columns
// of extra, from row.
func scanTaskWith(row scanner, extra ...any) (domain.Task, error) {
	var (
		id, ws, title, status, urgency string
		createdAt, createdBy           string
		updatedAt, updatedBy           string
		excerpt, details               sql.NullString
		completedAt, canceledAt        sql.NullString
		archivedAt, deletedAt          sql.NullString
		revision, activation           int64
		pinned                         bool
		collectionGuide                bool
		deadline                       storedDeadline
		place                          storedPlace
		resume                         storedResume
	)
	dest := append([]any{
		&id, &ws, &revision, &title, &excerpt, &details, &status, &urgency,
		&createdAt, &createdBy, &updatedAt, &updatedBy, &completedAt, &canceledAt,
		&archivedAt, &deletedAt, &activation, &pinned,
		&deadline.kind, &deadline.date, &deadline.at, &deadline.zone, &deadline.overdueAt,
		&place.group, &place.key, &place.assignment, &place.organization, &resume.note, &resume.at, &collectionGuide,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Task{}, err
		}
		return domain.Task{}, errx.Wrap("read a task", err)
	}
	r := domain.TaskRecord{
		Revision:      domain.Revision(revision),
		Title:         title,
		Excerpt:       excerpt.String,
		Details:       details.String,
		Status:        domain.Status(status),
		Urgency:       domain.Urgency(urgency),
		Pinned:        pinned,
		ActivationSeq: activation,

		CollectionGuide: collectionGuide,
	}
	var errs []error
	var err error
	r.ID, err = domain.ParseTaskID(id)
	errs = append(errs, err)
	r.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	r.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	r.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	r.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	r.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	if completedAt.Valid {
		r.CompletedAt, err = parseTime(completedAt.String)
		errs = append(errs, err)
	}
	if canceledAt.Valid {
		r.CanceledAt, err = parseTime(canceledAt.String)
		errs = append(errs, err)
	}
	if archivedAt.Valid {
		r.ArchivedAt, err = parseTime(archivedAt.String)
		errs = append(errs, err)
	}
	if deletedAt.Valid {
		r.DeletedAt, err = parseTime(deletedAt.String)
		errs = append(errs, err)
	}
	r.Deadline, err = deadline.restore()
	errs = append(errs, err, place.restore(&r))
	r.Resume, err = resume.restore()
	errs = append(errs, err)
	if joined := errors.Join(errs...); joined != nil {
		return domain.Task{}, corruptRow("task", id, joined)
	}
	task, err := domain.RestoreTask(r)
	if err != nil {
		return domain.Task{}, corrupt("read a task", err)
	}
	return task, nil
}

func nullable(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// storedResume is a resume note as its two columns hold it, for a task
// and for a group.
type storedResume struct{ note, at sql.NullString }

// resumeArgs returns the values of the resume columns: both NULL for no
// note.
func resumeArgs(n domain.ResumeNote) []any { return []any{nullable(n.Text), nullableTime(n.UpdatedAt)} }

func (s storedResume) restore() (domain.ResumeNote, error) {
	n := domain.ResumeNote{Text: s.note.String}
	if !s.at.Valid {
		return n, nil
	}
	var err error
	n.UpdatedAt, err = parseTime(s.at.String)
	return n, err
}

// storedDeadline is a deadline as the deadline columns hold it.
type storedDeadline struct {
	kind                      string
	date, at, zone, overdueAt sql.NullString
}

// deadlineArgs returns the values of the deadline columns, in the order
// of taskColumns.
func deadlineArgs(d domain.Deadline) []any {
	var date sql.NullString
	if d.Kind() == domain.DeadlineDate {
		date = sql.NullString{String: d.Date().String(), Valid: true}
	}
	return []any{string(d.Kind()), date, nullableTime(d.At()), nullable(d.Zone()), nullableTime(d.OverdueAt())}
}

func (s storedDeadline) restore() (domain.Deadline, error) {
	var (
		date          domain.CivilDate
		at, overdueAt time.Time
		errs          []error
		err           error
	)
	if s.date.Valid {
		date, err = domain.ParseCivilDate(s.date.String)
		errs = append(errs, err)
	}
	if s.at.Valid {
		at, err = parseTime(s.at.String)
		errs = append(errs, err)
	}
	if s.overdueAt.Valid {
		overdueAt, err = parseTime(s.overdueAt.String)
		errs = append(errs, err)
	}
	if err = errors.Join(errs...); err != nil {
		return domain.Deadline{}, errx.Wrap("deadline", err)
	}
	d, err := domain.RestoreDeadline(domain.DeadlineKind(s.kind), date, at, s.zone.String, overdueAt)
	if err != nil {
		return domain.Deadline{}, errx.Wrap("deadline", err)
	}
	return d, nil
}

func nullableTime(t time.Time) sql.NullString {
	if t.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: formatTime(t), Valid: true}
}

func (t txn) InsertTask(ctx context.Context, task domain.Task) error {
	r := task.Record()
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO tasks (`+taskColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		slices.Concat([]any{
			r.ID.String(), r.WorkspaceID.String(), int64(r.Revision), r.Title, nullable(r.Excerpt), nullable(r.Details),
			string(r.Status), string(r.Urgency), formatTime(r.CreatedAt), r.CreatedBy.String(),
			formatTime(r.UpdatedAt), r.UpdatedBy.String(), nullableTime(r.CompletedAt), nullableTime(r.CanceledAt),
			nullableTime(r.ArchivedAt), nullableTime(r.DeletedAt), r.ActivationSeq, r.Pinned,
		}, deadlineArgs(r.Deadline), placeArgs(r), resumeArgs(r.Resume), []any{r.CollectionGuide})...)
	if isUniqueViolation(err) {
		return errx.Wrap("insert task "+r.ID.String(), err, application.ErrDuplicate)
	}
	// The only trigger on inserted tasks refuses the IDs of purged ones.
	if isTriggerAbort(err) || postgres.Purged(err) {
		return errx.Wrap("insert task "+r.ID.String(), err, application.ErrPurged)
	}
	if err != nil {
		return wrapRow("insert task", r.ID.String(), err)
	}
	return nil
}

func (t txn) UpdateTask(ctx context.Context, task domain.Task, expected domain.Revision) error {
	r := task.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE tasks SET revision = ?, title = ?, excerpt = ?, details = ?, status = ?, urgency = ?,
		        updated_at = ?, updated_by = ?, completed_at = ?, canceled_at = ?,
		        archived_at = ?, deleted_at = ?, activation_seq = ?, pinned = ?,
		        deadline_kind = ?, deadline_date = ?, deadline_at = ?, deadline_zone = ?, deadline_overdue_at = ?,
		        group_id = ?, sort_key = ?, organization_assignment = ?, organization_id = ?,
		        resume_note = ?, resume_updated_at = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		slices.Concat([]any{
			int64(r.Revision), r.Title, nullable(r.Excerpt), nullable(r.Details), string(r.Status), string(r.Urgency),
			formatTime(r.UpdatedAt), r.UpdatedBy.String(), nullableTime(r.CompletedAt), nullableTime(r.CanceledAt),
			nullableTime(r.ArchivedAt), nullableTime(r.DeletedAt), r.ActivationSeq, r.Pinned,
		}, deadlineArgs(r.Deadline), placeArgs(r), resumeArgs(r.Resume),
			[]any{r.WorkspaceID.String(), r.ID.String(), int64(expected)})...)
	return updated("task "+r.ID.String(), expected, res, err)
}

func (t txn) CommitSeq(ctx context.Context, ws domain.WorkspaceID) (int64, error) {
	var seq int64
	if err := t.tx.QueryRowContext(ctx, `SELECT change_seq FROM workspaces WHERE id = ?`, ws.String()).Scan(&seq); err != nil {
		return 0, errx.Wrap("read the change sequence", err)
	}
	return seq, nil
}

func (t txn) BumpCommitSeq(ctx context.Context, ws domain.WorkspaceID) (int64, error) {
	var seq int64
	err := t.tx.QueryRowContext(ctx, `UPDATE workspaces SET change_seq = change_seq + 1 WHERE id = ? RETURNING change_seq`,
		ws.String()).Scan(&seq)
	if err != nil {
		return 0, errx.Wrap("advance the change sequence", err)
	}
	t.seqs.took(ws.String(), seq)
	return seq, nil
}

// affectedDoc is the stored form of application.Affected.
type affectedDoc struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// receiptColumns are the columns of a receipt that [scanReceipt] reads;
// the key columns are the caller's.
const receiptColumns = `request_hash, command_type, workspace_id, outcome, commit_seq, affected, affected_truncated, result,
       created_at`

func (t txn) Receipt(ctx context.Context, key application.ReceiptKey) (application.Receipt, bool, error) {
	r, err := scanReceipt(t.tx.QueryRowContext(ctx,
		`SELECT `+receiptColumns+`
		   FROM command_receipts
		  WHERE authority_lineage = ? AND actor_id = ? AND ifnull(client_id, '') = ? AND idempotency_key = ?`,
		key.Lineage, key.Actor.String(), key.Client.String(), key.Key.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.Receipt{}, false, nil
	}
	if err != nil {
		return application.Receipt{}, false, err
	}
	r.Key = key
	return r, true, nil
}

// scanReceipt reads the [receiptColumns] of one receipt. The key is left
// zero.
func scanReceipt(row scanner) (application.Receipt, error) {
	var (
		r                     application.Receipt
		ws, outcome, affected string
		createdAt             string
		result                sql.NullString
	)
	// A missing row stays visible to errors.Is through the wrap.
	err := row.Scan(&r.RequestHash, &r.CommandType, &ws, &outcome, &r.CommitSeq, &affected, &r.AffectedTruncated, &result,
		&createdAt)
	if err != nil {
		return application.Receipt{}, errx.Wrap("read a receipt", err)
	}
	r.Outcome = application.Outcome(outcome)
	if result.Valid {
		r.Result = []byte(result.String)
	}
	var docs []affectedDoc
	err = json.Unmarshal([]byte(affected), &docs, json.RejectUnknownMembers(true))
	if err != nil {
		return application.Receipt{}, corrupt("read a receipt", err)
	}
	for _, d := range docs {
		r.Affected = append(r.Affected, application.Affected{Kind: d.Kind, ID: d.ID, Revision: domain.Revision(d.Revision)})
	}
	if r.WorkspaceID, err = domain.ParseWorkspaceID(ws); err != nil {
		return application.Receipt{}, corrupt("read a receipt", err)
	}
	if r.CreatedAt, err = parseTime(createdAt); err != nil {
		return application.Receipt{}, err
	}
	return r, nil
}

func (t txn) SaveReceipt(ctx context.Context, r application.Receipt) error {
	docs := make([]affectedDoc, 0, len(r.Affected))
	for _, a := range r.Affected {
		docs = append(docs, affectedDoc{Kind: a.Kind, ID: a.ID, Revision: int64(a.Revision)})
	}
	affected, err := json.Marshal(docs)
	if err != nil {
		return errx.Wrap("encode a receipt", err)
	}
	var result sql.NullString
	if r.Result != nil {
		result = sql.NullString{String: string(r.Result), Valid: true}
	}
	_, err = t.tx.ExecContext(ctx,
		`INSERT INTO command_receipts (authority_lineage, actor_id, client_id, idempotency_key, request_hash, command_type,
		     workspace_id, outcome, commit_seq, affected, affected_truncated, result, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Key.Lineage, r.Key.Actor.String(), nullable(r.Key.Client.String()), r.Key.Key.String(), r.RequestHash, r.CommandType,
		r.WorkspaceID.String(), string(r.Outcome), r.CommitSeq, string(affected), r.AffectedTruncated, result,
		formatTime(r.CreatedAt))
	if isUniqueViolation(err) {
		return errx.Wrap("save a receipt", err, application.ErrDuplicate)
	}
	if err != nil {
		return errx.Wrap("save a receipt", err)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	if postgres.UniqueViolation(err) {
		return true
	}
	var se *msqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	return se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || se.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
}
