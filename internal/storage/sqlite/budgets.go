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

// budgetColumns selects the credential budget of the alias b.
const budgetColumns = `b.revision, b.window_seconds, b.window_tokens, b.max_in_flight, b.window_start, b.spent,
       b.reserved, b.in_flight, b.updated_at`

// storedBudget is a credential budget as its columns hold it.
type storedBudget struct {
	revision, window, tokens, spent, reserved int64
	maxInFlight, inFlight                     int
	start, updatedAt                          string
}

func (b *storedBudget) dest() []any {
	return []any{
		&b.revision, &b.window, &b.tokens, &b.maxInFlight, &b.start, &b.spent, &b.reserved, &b.inFlight,
		&b.updatedAt,
	}
}

func (b *storedBudget) restore(ws domain.WorkspaceID, id domain.CredentialID) (domain.CredentialBudget, error) {
	r := domain.CredentialBudgetRecord{
		Credential: id, WorkspaceID: ws, Revision: domain.Revision(b.revision), Window: time.Duration(b.window) * time.Second,
		WindowTokens: b.tokens, MaxInFlight: b.maxInFlight, Spent: b.spent, Reserved: b.reserved, InFlight: b.inFlight,
	}
	start, serr := parseTime(b.start)
	updated, uerr := parseTime(b.updatedAt)
	if err := errors.Join(serr, uerr); err != nil {
		return domain.CredentialBudget{}, corrupt("read credential budget "+id.String(), err)
	}
	r.WindowStart, r.UpdatedAt = start, updated
	budget, err := domain.RestoreCredentialBudget(r)
	if err != nil {
		return domain.CredentialBudget{}, corrupt("read a credential budget", err)
	}
	return budget, nil
}

// budgetArgs returns the columns of a budget from the revision to the
// update time, then its keys.
func budgetArgs(b domain.CredentialBudgetRecord) []any {
	return []any{
		int64(b.Revision), int64(b.Window / time.Second), b.WindowTokens, b.MaxInFlight, formatTime(b.WindowStart),
		b.Spent, b.Reserved, b.InFlight, formatTime(b.UpdatedAt), b.WorkspaceID.String(), b.Credential.String(),
	}
}

func (t txn) UpdateCredentialBudget(ctx context.Context, budget domain.CredentialBudget, expected domain.Revision) error {
	b := budget.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE credential_budgets SET revision = ?, window_seconds = ?, window_tokens = ?, max_in_flight = ?,
		        window_start = ?, spent = ?, reserved = ?, in_flight = ?, updated_at = ?
		  WHERE workspace_id = ? AND credential_id = ? AND revision = ?`,
		append(budgetArgs(b), int64(expected))...)
	return updated("credential budget "+b.Credential.String(), expected, res, err)
}

// inferenceRunColumns selects an inference run.
const inferenceRunColumns = `workspace_id, id, revision, purpose, state, max_attempts, max_tokens, deadline, attempts, spent,
       reserved, created_at, updated_at`

func (t txn) InferenceRun(ctx context.Context, ws domain.WorkspaceID, id domain.RunID) (domain.InferenceRun, error) {
	r, err := scanInferenceRun(t.tx.QueryRowContext(ctx,
		`SELECT `+inferenceRunColumns+` FROM inference_runs WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.InferenceRun{}, errx.Classify(errors.New("the run "+id.String()+" does not exist"), application.ErrNotFound)
	}
	return r, err
}

func (t txn) InsertInferenceRun(ctx context.Context, run domain.InferenceRun) error {
	r := run.Record()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO inference_runs (`+inferenceRunColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID.String(), r.ID.String(), int64(r.Revision), string(r.Purpose), string(r.State), r.MaxAttempts,
		r.MaxTokens, formatTime(r.Deadline), r.Attempts, r.Spent, r.Reserved, formatTime(r.CreatedAt), formatTime(r.UpdatedAt))
	return insertError("insert inference run "+r.ID.String(), err)
}

func (t txn) UpdateInferenceRun(ctx context.Context, run domain.InferenceRun, expected domain.Revision) error {
	r := run.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE inference_runs SET revision = ?, state = ?, attempts = ?, spent = ?, reserved = ?, updated_at = ?
		  WHERE workspace_id = ? AND id = ? AND revision = ?`,
		int64(r.Revision), string(r.State), r.Attempts, r.Spent, r.Reserved, formatTime(r.UpdatedAt),
		r.WorkspaceID.String(), r.ID.String(), int64(expected))
	return updated("inference run "+r.ID.String(), expected, res, err)
}

func scanInferenceRun(row scanner) (domain.InferenceRun, error) {
	var (
		ws, id, purpose, state, deadline, createdAt, updatedAt string
		revision, maxTokens, spent, reserved                   int64
		maxAttempts, attempts                                  int
	)
	err := row.Scan(&ws, &id, &revision, &purpose, &state, &maxAttempts, &maxTokens, &deadline, &attempts, &spent,
		&reserved, &createdAt, &updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.InferenceRun{}, err
		}
		return domain.InferenceRun{}, errx.Wrap("read an inference run", err)
	}
	r := domain.InferenceRunRecord{
		Revision: domain.Revision(revision), Purpose: domain.InferencePurpose(purpose), State: domain.RunState(state),
		MaxAttempts: maxAttempts, MaxTokens: maxTokens, Attempts: attempts, Spent: spent, Reserved: reserved,
	}
	var errs [6]error
	r.WorkspaceID, errs[0] = domain.ParseWorkspaceID(ws)
	r.ID, errs[1] = domain.ParseRunID(id)
	r.Deadline, errs[2] = parseTime(deadline)
	r.CreatedAt, errs[3] = parseTime(createdAt)
	r.UpdatedAt, errs[4] = parseTime(updatedAt)
	if parseErr := errors.Join(errs[:]...); parseErr != nil {
		return domain.InferenceRun{}, corrupt("read inference run "+id, parseErr)
	}
	run, err := domain.RestoreInferenceRun(r)
	if err != nil {
		return domain.InferenceRun{}, corrupt("read an inference run", err)
	}
	return run, nil
}

// reservationColumns selects a reservation.
const reservationColumns = `workspace_id, id, run_id, credential_id, generation, probe, tokens, state, accounting, charged,
       created_at, settled_at`

func (t txn) Reservation(ctx context.Context, ws domain.WorkspaceID, id domain.ReservationID) (domain.Reservation, error) {
	r, err := scanReservation(t.tx.QueryRowContext(ctx,
		`SELECT `+reservationColumns+` FROM inference_reservations WHERE workspace_id = ? AND id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Reservation{}, errx.Classify(
			errors.New("the reservation "+id.String()+" does not exist"), application.ErrNotFound)
	}
	return r, err
}

func (t txn) OpenReservations(ctx context.Context) ([]domain.Reservation, error) {
	return queryAll(ctx, t.tx, "list open reservations", scanReservation,
		`SELECT `+reservationColumns+` FROM inference_reservations WHERE state = 'open' ORDER BY created_at, id`)
}

func (t txn) InsertReservation(ctx context.Context, res domain.Reservation) error {
	r := res.Record()
	_, err := t.tx.ExecContext(ctx,
		`INSERT INTO inference_reservations (`+reservationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID.String(), r.ID.String(), r.Run.String(), r.Credential.String(), r.Generation, r.Probe, r.Tokens,
		string(r.State), nullable(string(r.Accounting)), r.Charged, formatTime(r.CreatedAt), nullableTime(r.SettledAt))
	return insertError("insert reservation "+r.ID.String(), err)
}

func (t txn) SettleReservation(ctx context.Context, res domain.Reservation) error {
	r := res.Record()
	result, err := t.tx.ExecContext(ctx,
		`UPDATE inference_reservations SET state = ?, accounting = ?, charged = ?, settled_at = ?
		  WHERE workspace_id = ? AND id = ? AND state = 'open'`,
		string(r.State), nullable(string(r.Accounting)), r.Charged, nullableTime(r.SettledAt),
		r.WorkspaceID.String(), r.ID.String())
	if err != nil {
		return errx.Wrap("settle reservation "+r.ID.String(), err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return errx.Wrap("settle reservation "+r.ID.String(), err)
	}
	if n != 1 {
		return errx.Classify(errors.New("the reservation "+r.ID.String()+" is not open"), application.ErrRevisionConflict)
	}
	return nil
}

func scanReservation(row scanner) (domain.Reservation, error) {
	var (
		ws, id, run, credential, state, createdAt string
		accounting, settledAt                     sql.NullString
		generation, tokens, charged               int64
		probe                                     bool
	)
	err := row.Scan(&ws, &id, &run, &credential, &generation, &probe, &tokens, &state, &accounting, &charged,
		&createdAt, &settledAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Reservation{}, err
		}
		return domain.Reservation{}, errx.Wrap("read a reservation", err)
	}
	r := domain.ReservationRecord{
		Generation: generation, Probe: probe, Tokens: tokens, State: domain.ReservationState(state),
		Accounting: domain.UsageAccounting(accounting.String), Charged: charged,
	}
	var errs [6]error
	r.WorkspaceID, errs[0] = domain.ParseWorkspaceID(ws)
	r.ID, errs[1] = domain.ParseReservationID(id)
	r.Run, errs[2] = domain.ParseRunID(run)
	r.Credential, errs[3] = domain.ParseCredentialID(credential)
	r.CreatedAt, errs[4] = parseTime(createdAt)
	if settledAt.Valid {
		r.SettledAt, errs[5] = parseTime(settledAt.String)
	}
	if parseErr := errors.Join(errs[:]...); parseErr != nil {
		return domain.Reservation{}, corrupt("read reservation "+id, parseErr)
	}
	res, err := domain.RestoreReservation(r)
	if err != nil {
		return domain.Reservation{}, corrupt("read a reservation", err)
	}
	return res, nil
}

func restoreInferenceRun(row scanner) error {
	_, err := scanInferenceRun(row)
	return err
}

func restoreReservation(row scanner) error {
	_, err := scanReservation(row)
	return err
}
