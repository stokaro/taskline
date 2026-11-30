package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	// MethodCredentialsList returns managed inference credentials and health.
	MethodCredentialsList = "credentials.list"
	// MethodCredentialsAdd registers an inference credential and its key.
	MethodCredentialsAdd = "credentials.add"
)

// CredentialMethods returns the administrative methods of key management.
func CredentialMethods() []string { return []string{MethodCredentialsList, MethodCredentialsAdd} }

// CredentialProvider identifies an inference provider.
type CredentialProvider string

// Enum returns the providers the API knows.
func (CredentialProvider) Enum() []string { return names(domain.CredentialProviders()) }

// CredentialScope identifies the notes the key is eligible to process.
type CredentialScope string

// Enum returns the credential scopes.
func (CredentialScope) Enum() []string { return names(domain.CredentialScopes()) }

// ListCredentialsParams asks for the credential status of a workspace.
type ListCredentialsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
}

// AddCredentialParams registers a key with the authorized scope.
// Leaving the organization empty makes the key general.
type AddCredentialParams struct {
	WorkspaceID    string             `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string             `json:"idempotency_key" jsonschema:"format=uuid"`
	Name           string             `json:"name" jsonschema:"minLength=1,maxLength=100"`
	Provider       CredentialProvider `json:"provider"`
	OrganizationID string             `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	Priority       int                `json:"priority,omitzero" jsonschema:"minimum=0,maximum=999"`
	Models         []string           `json:"models" jsonschema:"maxItems=50"`
	Endpoints      []string           `json:"endpoints" jsonschema:"maxItems=10"`
	Secret         Token              `json:"secret" jsonschema:"minLength=1,maxLength=16384"`
}

// CredentialHealth reports the effective availability and redacted history.
type CredentialHealth struct {
	State        string    `json:"state"`
	Usable       bool      `json:"usable"`
	Probe        bool      `json:"probe,omitzero"`
	Excluded     string    `json:"excluded,omitzero"`
	Until        time.Time `json:"until,omitzero"`
	LastSuccess  time.Time `json:"last_success_at,omitzero"`
	LastFailure  string    `json:"last_failure,omitzero"`
	NextRetryAt  time.Time `json:"next_retry_at,omitzero"`
	FailureCount int       `json:"failure_count,omitzero"`
}

// CredentialBudget reports the limits and consumption of the current window.
type CredentialBudget struct {
	WindowSeconds int64     `json:"window_seconds"`
	WindowTokens  int64     `json:"window_tokens"`
	MaxInFlight   int       `json:"max_in_flight"`
	StartedAt     time.Time `json:"started_at"`
	Spent         int64     `json:"spent"`
	Reserved      int64     `json:"reserved"`
	InFlight      int       `json:"in_flight"`
}

// CredentialStatus contains the public configuration, health and budget.
// The list does not expose a key or its secret reference.
type CredentialStatus struct {
	ID             string             `json:"id" jsonschema:"format=uuid"`
	Revision       int64              `json:"revision" jsonschema:"minimum=1"`
	Name           string             `json:"name"`
	Provider       CredentialProvider `json:"provider"`
	Scope          CredentialScope    `json:"scope"`
	OrganizationID string             `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	ModelCount     int                `json:"model_count"`
	EndpointCount  int                `json:"endpoint_count"`
	Priority       int                `json:"priority"`
	State          string             `json:"state"`
	PausedUntil    time.Time          `json:"paused_until,omitzero"`
	Health         CredentialHealth   `json:"health"`
	Budget         CredentialBudget   `json:"budget"`
}

// ListCredentialsResult returns the managed credentials.
type ListCredentialsResult struct {
	Credentials []CredentialStatus `json:"credentials"`
}

// CredentialStatusOf renders the metadata an administrator may see.
func CredentialStatusOf(status application.CredentialStatus) CredentialStatus {
	c, e := status.Credential.Control.Record(), status.Eligibility.Record()
	h, b := status.Credential.Health.Record(), status.Credential.Budget.Record()
	a := status.Availability
	return CredentialStatus{
		ID: c.ID.String(), Revision: int64(c.Revision), Name: c.Name, Provider: CredentialProvider(c.Provider),
		Scope: CredentialScope(e.Scope), OrganizationID: e.Organization.String(), ModelCount: len(e.Models), EndpointCount: len(e.Endpoints),
		Priority: c.Priority, State: string(c.State), PausedUntil: c.PausedUntil,
		Health: CredentialHealth{
			State: string(h.State), Usable: a.Usable, Probe: a.Probe, Excluded: string(a.Reason), Until: a.Until,
			LastSuccess: h.LastSuccessAt, LastFailure: string(h.LastFailure), NextRetryAt: h.NextRetryAt, FailureCount: h.ConsecutiveFailures,
		},
		Budget: CredentialBudget{
			WindowSeconds: int64(b.Window / time.Second), WindowTokens: b.WindowTokens, MaxInFlight: b.MaxInFlight,
			StartedAt: b.WindowStart, Spent: b.Spent, Reserved: b.Reserved, InFlight: b.InFlight,
		},
	}
}
