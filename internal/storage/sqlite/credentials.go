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

// managedColumns selects a credential control of the alias c, and the
// health h and the budget b that belong to it.
const managedColumns = `c.credential_id, c.workspace_id, c.revision, c.generation, c.name, c.provider, c.priority,
       c.state, c.paused_until, c.secret_ref, c.created_at, c.created_by, c.updated_at, c.updated_by,
       h.revision, h.generation, h.state, h.consecutive_failures, h.backoff_attempt, h.last_attempt_at,
       h.last_success_at, h.last_failure_at, h.last_failure_class, h.last_failure_reason, h.next_retry_at,
       h.retry_after_until, h.probe_until, h.updated_at,
       b.revision, b.window_seconds, b.window_tokens, b.max_in_flight, b.window_start, b.spent,
       b.reserved, b.in_flight, b.updated_at`

const managedFrom = ` FROM credential_controls c
  JOIN credential_health h ON h.workspace_id = c.workspace_id AND h.credential_id = c.credential_id
  JOIN credential_budgets b ON b.workspace_id = c.workspace_id AND b.credential_id = c.credential_id`

func (t txn) ManagedCredential(
	ctx context.Context, ws domain.WorkspaceID, id domain.CredentialID,
) (application.ManagedCredential, error) {
	m, err := scanManaged(t.tx.QueryRowContext(ctx,
		`SELECT `+managedColumns+managedFrom+` WHERE c.workspace_id = ? AND c.credential_id = ?`, ws.String(), id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.ManagedCredential{}, noRow("credential", id.String())
	}
	return m, err
}

func (t txn) ManagedCredentials(ctx context.Context, ws domain.WorkspaceID) ([]application.ManagedCredential, error) {
	return queryAll(ctx, t.tx, "list managed credentials", scanManaged,
		`SELECT `+managedColumns+managedFrom+` WHERE c.workspace_id = ? ORDER BY c.credential_id`, ws.String())
}

func (t txn) CredentialSecretRefs(ctx context.Context) ([]string, error) {
	return queryAll(ctx, t.tx, "list credential secret references", func(r scanner) (string, error) {
		var ref string
		err := r.Scan(&ref)
		return ref, err
	}, `SELECT secret_ref FROM credential_controls WHERE secret_ref IS NOT NULL ORDER BY secret_ref`)
}

func (t txn) InsertManagedCredential(ctx context.Context, m application.ManagedCredential) error {
	c := m.Control.Record()
	what := "insert credential control " + c.ID.String()
	_, err := t.tx.ExecContext(ctx, `INSERT INTO credential_controls (workspace_id, credential_id, revision, generation,
		    name, provider, priority, state, paused_until, secret_ref, created_at, created_by, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		controlArgs(c)...)
	if err != nil {
		return insertError(what, err)
	}
	h := m.Health.Record()
	_, err = t.tx.ExecContext(ctx, `INSERT INTO credential_health (workspace_id, credential_id, revision, generation,
		    state, consecutive_failures, backoff_attempt, last_attempt_at, last_success_at, last_failure_at,
		    last_failure_class, last_failure_reason, next_retry_at, retry_after_until, probe_until, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		append([]any{h.WorkspaceID.String(), h.Credential.String()}, credentialHealthArgs(h)...)...)
	if err != nil {
		return insertRow("credential health", c.ID.String(), err)
	}
	b := m.Budget.Record()
	_, err = t.tx.ExecContext(ctx, `INSERT INTO credential_budgets (revision, window_seconds, window_tokens,
		    max_in_flight, window_start, spent, reserved, in_flight, updated_at, workspace_id, credential_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, budgetArgs(b)...)
	return insertRow("credential budget", c.ID.String(), err)
}

func controlArgs(c domain.CredentialControlRecord) []any {
	return []any{
		c.WorkspaceID.String(), c.ID.String(), int64(c.Revision), c.Generation, c.Name, string(c.Provider), c.Priority,
		string(c.State), nullableTime(c.PausedUntil), nullable(c.SecretRef), formatTime(c.CreatedAt), c.CreatedBy.String(),
		formatTime(c.UpdatedAt), c.UpdatedBy.String(),
	}
}

// credentialHealthArgs returns the columns of a health after its keys, from the
// revision to the update time.
func credentialHealthArgs(h domain.CredentialHealthRecord) []any {
	return []any{
		int64(h.Revision), h.Generation, string(h.State), h.ConsecutiveFailures, h.BackoffAttempt,
		nullableTime(h.LastAttemptAt), nullableTime(h.LastSuccessAt), nullableTime(h.LastFailureAt),
		nullable(string(h.LastFailure)), nullable(h.LastFailureReason), nullableTime(h.NextRetryAt),
		nullableTime(h.RetryAfterUntil), nullableTime(h.ProbeUntil), formatTime(h.UpdatedAt),
	}
}

func (t txn) UpdateCredentialControl(ctx context.Context, ctl domain.CredentialControl, expected domain.Revision) error {
	c := ctl.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE credential_controls SET revision = ?, generation = ?, name = ?, provider = ?, priority = ?, state = ?,
		        paused_until = ?, secret_ref = ?, updated_at = ?, updated_by = ?
		  WHERE workspace_id = ? AND credential_id = ? AND revision = ?`,
		int64(c.Revision), c.Generation, c.Name, string(c.Provider), c.Priority, string(c.State),
		nullableTime(c.PausedUntil), nullable(c.SecretRef), formatTime(c.UpdatedAt), c.UpdatedBy.String(),
		c.WorkspaceID.String(), c.ID.String(), int64(expected))
	return updated("credential control "+c.ID.String(), expected, res, err)
}

func (t txn) UpdateCredentialHealth(ctx context.Context, health domain.CredentialHealth, expected domain.Revision) error {
	h := health.Record()
	res, err := t.tx.ExecContext(ctx,
		`UPDATE credential_health SET revision = ?, generation = ?, state = ?, consecutive_failures = ?,
		        backoff_attempt = ?, last_attempt_at = ?, last_success_at = ?, last_failure_at = ?,
		        last_failure_class = ?, last_failure_reason = ?, next_retry_at = ?, retry_after_until = ?,
		        probe_until = ?, updated_at = ?
		  WHERE workspace_id = ? AND credential_id = ? AND revision = ?`,
		append(credentialHealthArgs(h), h.WorkspaceID.String(), h.Credential.String(), int64(expected))...)
	return updated("credential health "+h.Credential.String(), expected, res, err)
}

func scanManaged(row scanner) (application.ManagedCredential, error) {
	var (
		id, ws, name, provider, state, createdAt, createdBy, updatedAt, updatedBy, hState, hUpdatedAt string
		pausedUntil, secretRef, lastAttempt, lastSuccess, lastFailure, failureClass, failureReason    sql.NullString
		nextRetry, retryAfter, probeUntil                                                             sql.NullString
		revision, generation, hRevision, hGeneration                                                  int64
		priority, failures, attempt                                                                   int
		b                                                                                             storedBudget
	)
	err := row.Scan(append([]any{
		&id, &ws, &revision, &generation, &name, &provider, &priority, &state, &pausedUntil,
		&secretRef, &createdAt, &createdBy, &updatedAt, &updatedBy,
		&hRevision, &hGeneration, &hState, &failures, &attempt, &lastAttempt, &lastSuccess, &lastFailure, &failureClass,
		&failureReason, &nextRetry, &retryAfter, &probeUntil, &hUpdatedAt,
	}, b.dest()...)...)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return application.ManagedCredential{}, err
		}
		return application.ManagedCredential{}, errx.Wrap("read a managed credential", err)
	}
	c := domain.CredentialControlRecord{
		Revision: domain.Revision(revision), Generation: generation, Name: name, Provider: domain.CredentialProvider(provider),
		Priority: priority, State: domain.CredentialState(state), SecretRef: secretRef.String,
	}
	h := domain.CredentialHealthRecord{
		Revision: domain.Revision(hRevision), Generation: hGeneration, State: domain.CredentialHealthState(hState),
		ConsecutiveFailures: failures, BackoffAttempt: attempt, LastFailure: domain.CredentialFailure(failureClass.String),
		LastFailureReason: failureReason.String,
	}
	var errs []error
	c.ID, err = domain.ParseCredentialID(id)
	errs = append(errs, err)
	c.WorkspaceID, err = domain.ParseWorkspaceID(ws)
	errs = append(errs, err)
	c.CreatedBy, err = domain.ParsePrincipalID(createdBy)
	errs = append(errs, err)
	c.UpdatedBy, err = domain.ParsePrincipalID(updatedBy)
	errs = append(errs, err)
	c.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	c.UpdatedAt, err = parseTime(updatedAt)
	errs = append(errs, err)
	h.UpdatedAt, err = parseTime(hUpdatedAt)
	errs = append(errs, err)
	for _, f := range []struct {
		dst *time.Time
		src sql.NullString
	}{
		{&c.PausedUntil, pausedUntil},
		{&h.LastAttemptAt, lastAttempt},
		{&h.LastSuccessAt, lastSuccess},
		{&h.LastFailureAt, lastFailure},
		{&h.NextRetryAt, nextRetry},
		{&h.RetryAfterUntil, retryAfter},
		{&h.ProbeUntil, probeUntil},
	} {
		if f.src.Valid {
			*f.dst, err = parseTime(f.src.String)
			errs = append(errs, err)
		}
	}
	if joined := errors.Join(errs...); joined != nil {
		return application.ManagedCredential{}, corruptRow("managed credential", id, joined)
	}
	h.Credential, h.WorkspaceID = c.ID, c.WorkspaceID
	ctl, err := domain.RestoreCredentialControl(c)
	if err != nil {
		return application.ManagedCredential{}, corrupt("read a credential control", err)
	}
	health, err := domain.RestoreCredentialHealth(h)
	if err != nil {
		return application.ManagedCredential{}, corrupt("read a credential health", err)
	}
	budget, err := b.restore(c.WorkspaceID, c.ID)
	if err != nil {
		return application.ManagedCredential{}, err
	}
	return application.ManagedCredential{Control: ctl, Health: health, Budget: budget}, nil
}

func restoreManaged(row scanner) error {
	_, err := scanManaged(row)
	return err
}
