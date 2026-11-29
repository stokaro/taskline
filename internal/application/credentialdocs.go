package application

import (
	"encoding/json/v2"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// credentialDoc is the stored form of a managed credential in a receipt
// result: its control and its health. It holds the reference of the key,
// never the key.
type credentialDoc struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Revision    int64     `json:"revision"`
	Generation  int64     `json:"generation"`
	Name        string    `json:"name"`
	Provider    string    `json:"provider"`
	Priority    int       `json:"priority"`
	State       string    `json:"state"`
	PausedUntil time.Time `json:"paused_until,omitzero"`
	SecretRef   string    `json:"secret_ref,omitzero"`
	CreatedAt   time.Time `json:"created_at"`
	CreatedBy   string    `json:"created_by"`
	UpdatedAt   time.Time `json:"updated_at"`
	UpdatedBy   string    `json:"updated_by"`
	Health      healthDoc `json:"health"`
	Budget      budgetDoc `json:"budget"`
}

// budgetDoc is a credential's budget and the use of its window.
type budgetDoc struct {
	Revision     int64     `json:"revision"`
	Window       int64     `json:"window_seconds"`
	WindowTokens int64     `json:"window_tokens"`
	MaxInFlight  int       `json:"max_in_flight"`
	WindowStart  time.Time `json:"window_start"`
	Spent        int64     `json:"spent"`
	Reserved     int64     `json:"reserved"`
	InFlight     int       `json:"in_flight"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type healthDoc struct {
	Revision            int64     `json:"revision"`
	Generation          int64     `json:"generation"`
	State               string    `json:"state"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	BackoffAttempt      int       `json:"backoff_attempt"`
	LastAttemptAt       time.Time `json:"last_attempt_at,omitzero"`
	LastSuccessAt       time.Time `json:"last_success_at,omitzero"`
	LastFailureAt       time.Time `json:"last_failure_at,omitzero"`
	LastFailure         string    `json:"last_failure,omitzero"`
	LastFailureReason   string    `json:"last_failure_reason,omitzero"`
	NextRetryAt         time.Time `json:"next_retry_at,omitzero"`
	RetryAfterUntil     time.Time `json:"retry_after_until,omitzero"`
	ProbeUntil          time.Time `json:"probe_until,omitzero"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func encodeCredential(m ManagedCredential) ([]byte, error) {
	c, h, b := m.Control.Record(), m.Health.Record(), m.Budget.Record()
	return encodeDoc(credentialDoc{
		ID: c.ID.String(), WorkspaceID: c.WorkspaceID.String(), Revision: int64(c.Revision), Generation: c.Generation,
		Name: c.Name, Provider: string(c.Provider), Priority: c.Priority, State: string(c.State), PausedUntil: c.PausedUntil,
		SecretRef: c.SecretRef, CreatedAt: c.CreatedAt, CreatedBy: c.CreatedBy.String(), UpdatedAt: c.UpdatedAt,
		UpdatedBy: c.UpdatedBy.String(),
		Health: healthDoc{
			Revision: int64(h.Revision), Generation: h.Generation, State: string(h.State),
			ConsecutiveFailures: h.ConsecutiveFailures, BackoffAttempt: h.BackoffAttempt, LastAttemptAt: h.LastAttemptAt,
			LastSuccessAt: h.LastSuccessAt, LastFailureAt: h.LastFailureAt, LastFailure: string(h.LastFailure),
			LastFailureReason: h.LastFailureReason, NextRetryAt: h.NextRetryAt, RetryAfterUntil: h.RetryAfterUntil,
			ProbeUntil: h.ProbeUntil, UpdatedAt: h.UpdatedAt,
		},
		Budget: budgetDoc{
			Revision: int64(b.Revision), Window: int64(b.Window / time.Second), WindowTokens: b.WindowTokens,
			MaxInFlight: b.MaxInFlight, WindowStart: b.WindowStart, Spent: b.Spent, Reserved: b.Reserved,
			InFlight: b.InFlight, UpdatedAt: b.UpdatedAt,
		},
	})
}

// decodeCredentialEntity restores the credential stored in a receipt
// result. Any failure means the stored result is corrupt.
func decodeCredentialEntity(b []byte) (Entity, error) {
	m, err := restoreCredentialDoc(b)
	if err != nil {
		return nil, errx.ClassifyNew("decode the receipt result: "+err.Error(), domain.ErrCorruptRecord)
	}
	return CredentialEntity{Credential: m}, nil
}

func restoreCredentialDoc(b []byte) (ManagedCredential, error) {
	var d credentialDoc
	if err := json.Unmarshal(b, &d, json.RejectUnknownMembers(true)); err != nil {
		return ManagedCredential{}, err
	}
	c := domain.CredentialControlRecord{
		Revision: domain.Revision(d.Revision), Generation: d.Generation, Name: d.Name,
		Provider: domain.CredentialProvider(d.Provider), Priority: d.Priority, State: domain.CredentialState(d.State),
		PausedUntil: d.PausedUntil, SecretRef: d.SecretRef, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	var ids idParser
	c.ID = parseIDOf(&ids, "id", d.ID, domain.ParseCredentialID)
	c.WorkspaceID = parseIDOf(&ids, "workspace_id", d.WorkspaceID, domain.ParseWorkspaceID)
	c.CreatedBy = parseIDOf(&ids, "created_by", d.CreatedBy, domain.ParsePrincipalID)
	c.UpdatedBy = parseIDOf(&ids, "updated_by", d.UpdatedBy, domain.ParsePrincipalID)
	if ids.err != nil {
		return ManagedCredential{}, ids.err
	}
	ctl, err := domain.RestoreCredentialControl(c)
	if err != nil {
		return ManagedCredential{}, err
	}
	h := d.Health
	health, err := domain.RestoreCredentialHealth(domain.CredentialHealthRecord{
		Credential: c.ID, WorkspaceID: c.WorkspaceID, Revision: domain.Revision(h.Revision), Generation: h.Generation,
		State: domain.CredentialHealthState(h.State), ConsecutiveFailures: h.ConsecutiveFailures,
		BackoffAttempt: h.BackoffAttempt, LastAttemptAt: h.LastAttemptAt, LastSuccessAt: h.LastSuccessAt,
		LastFailureAt: h.LastFailureAt, LastFailure: domain.CredentialFailure(h.LastFailure),
		LastFailureReason: h.LastFailureReason, NextRetryAt: h.NextRetryAt, RetryAfterUntil: h.RetryAfterUntil,
		ProbeUntil: h.ProbeUntil, UpdatedAt: h.UpdatedAt,
	})
	if err != nil {
		return ManagedCredential{}, err
	}
	bd := d.Budget
	budget, err := domain.RestoreCredentialBudget(domain.CredentialBudgetRecord{
		Credential: c.ID, WorkspaceID: c.WorkspaceID, Revision: domain.Revision(bd.Revision),
		Window: time.Duration(bd.Window) * time.Second, WindowTokens: bd.WindowTokens, MaxInFlight: bd.MaxInFlight,
		WindowStart: bd.WindowStart, Spent: bd.Spent, Reserved: bd.Reserved, InFlight: bd.InFlight, UpdatedAt: bd.UpdatedAt,
	})
	if err != nil {
		return ManagedCredential{}, err
	}
	return ManagedCredential{Control: ctl, Health: health, Budget: budget}, nil
}
