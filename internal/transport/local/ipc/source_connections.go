package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

const (
	// MethodSourcesAdd registers a source and its access profile.
	MethodSourcesAdd = "sources.add"
	// MethodSourcesSetToken stores a connector token independently of
	// the registration. Both methods require the admin scope.
	MethodSourcesSetToken = "sources.set_token"
)

// ProfilePrefix marks a base64-encoded local launcher profile on the
// write-only source secret transport. An MCP session cannot install one.
const ProfilePrefix = "taskline-profile-v1."

// AcquisitionEngine identifies which implementation uses the identity.
type AcquisitionEngine string

// Enum lists the engines for the schema.
func (AcquisitionEngine) Enum() []string { return names(domain.AcquisitionEngines()) }

// AddSourceParams is the metadata of both records. The selected resources
// are provider-specific, and an empty organization means personal.
type AddSourceParams struct {
	WorkspaceID    string                  `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string                  `json:"idempotency_key" jsonschema:"format=uuid"`
	OrganizationID string                  `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	Provider       string                  `json:"provider" jsonschema:"minLength=1,maxLength=64"`
	Account        string                  `json:"account" jsonschema:"minLength=1,maxLength=500"`
	Resources      []string                `json:"resources" jsonschema:"maxItems=100"`
	Engine         AcquisitionEngine       `json:"engine"`
	Host           string                  `json:"host" jsonschema:"minLength=1,maxLength=255"`
	Capabilities   []AcquisitionCapability `json:"capabilities" jsonschema:"maxItems=5"`
}

// SourceConnection is a registered source and its acquisition profile ID.
type SourceConnection struct {
	ID              string    `json:"id" jsonschema:"format=uuid"`
	Revision        int64     `json:"revision" jsonschema:"minimum=1"`
	OrganizationID  string    `json:"organization_id,omitzero" jsonschema:"format=uuid"`
	Provider        string    `json:"provider"`
	Account         string    `json:"account"`
	Resources       []string  `json:"resources"`
	AccessProfileID string    `json:"access_profile_id" jsonschema:"format=uuid"`
	CreatedAt       time.Time `json:"created_at"`
}

// SourceConnectionOf renders public source metadata.
func SourceConnectionOf(c domain.SourceConnection) SourceConnection {
	r := c.Record()
	return SourceConnection{
		ID: r.ID.String(), Revision: int64(r.Revision), OrganizationID: r.Organization.String(),
		Provider: r.Provider, Account: r.Account, Resources: r.Resources, AccessProfileID: r.AccessProfile.String(), CreatedAt: r.CreatedAt,
	}
}

// SetSourceTokenParams writes the token for a registered source. The
// token is never stored with the command metadata.
type SetSourceTokenParams struct {
	WorkspaceID  string `json:"workspace_id" jsonschema:"format=uuid"`
	ConnectionID string `json:"connection_id" jsonschema:"format=uuid"`
	Token        Token  `json:"token" jsonschema:"minLength=1,maxLength=16384"`
}
