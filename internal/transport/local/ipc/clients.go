package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Credential authenticates a registered MCP client in hello. The session
// then runs every request as that client, with its scopes. A session
// without one runs as the owner.
type Credential struct {
	Client string `json:"client" jsonschema:"minLength=1,maxLength=64"`
	// Token is the content of the client's token file. A server never
	// returns it or writes it to a log.
	Token string `json:"token" jsonschema:"minLength=1,maxLength=128"`
}

// ActorKind says who a session runs as.
type ActorKind string

// Actor kinds.
const (
	// ActorOwner is the local owner acting directly, as the CLI does.
	ActorOwner ActorKind = "owner"
	// ActorClient is the owner acting through a registered MCP client.
	ActorClient ActorKind = "mcp_client"
)

// Enum lists every kind.
func (ActorKind) Enum() []string { return []string{string(ActorOwner), string(ActorClient)} }

// Actor describes who the session runs as and what it may do.
type Actor struct {
	Kind ActorKind `json:"kind"`
	// Client names the MCP client of an mcp_client session.
	Client *ClientRef `json:"client,omitzero"`
	// Scopes are the scopes of the session at hello. The owner holds
	// every scope; a client's may change during the session.
	Scopes []Scope `json:"scopes"`
}

// ClientRef names an MCP client.
type ClientRef struct {
	ID   string `json:"id" jsonschema:"format=uuid"`
	Name string `json:"name" jsonschema:"minLength=1,maxLength=64"`
}

// Scope is a permission of an MCP client.
type Scope string

// Enum lists every scope. A client holds read, read and write, or admin
// alone.
func (Scope) Enum() []string { return domain.AllScopes.Names() }

// Client is a registered MCP client. It never carries the token.
type Client struct {
	ID            string    `json:"id" jsonschema:"format=uuid"`
	Name          string    `json:"name" jsonschema:"minLength=1,maxLength=64"`
	Scopes        []Scope   `json:"scopes"`
	CreatedAt     time.Time `json:"created_at"`
	TokenIssuedAt time.Time `json:"token_issued_at"`
	// LastUsedAt is when the client last connected or changed something;
	// absent when it never has.
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	// RevokedAt is present in the answer to clients.revoke.
	RevokedAt time.Time `json:"revoked_at,omitzero"`
}

// RegisterClientParams registers an MCP client. It takes effect at once.
type RegisterClientParams struct {
	Name string `json:"name" jsonschema:"minLength=1,maxLength=64"`
	// Scopes default to read and write. An admin client has the admin
	// scope alone; only a registration grants it.
	Scopes []Scope `json:"scopes,omitzero"`
}

// ClientParams names the client of clients.rotate and clients.revoke.
type ClientParams struct {
	Name string `json:"name" jsonschema:"minLength=1,maxLength=64"`
}

// SetClientScopesParams replaces a client's scopes. The change applies at
// once, to the client's open sessions too.
type SetClientScopesParams struct {
	Name   string  `json:"name" jsonschema:"minLength=1,maxLength=64"`
	Scopes []Scope `json:"scopes"`
}

// ListClientsParams lists the active MCP clients. It has no members.
type ListClientsParams struct{}

// ListClientsResult lists the active MCP clients by name.
type ListClientsResult struct {
	Clients []Client `json:"clients"`
}

// RevokedClient is a client that clients.revoke revoked.
type RevokedClient struct {
	Client Client `json:"client"`
	// Warning says what is left over, such as a token file that could
	// not be removed; the revocation took effect all the same.
	Warning string `json:"warning,omitzero"`
}

// IssuedClient is a client whose token file was just written.
type IssuedClient struct {
	Client Client `json:"client"`
	// TokenFile is the absolute path of the token file.
	TokenFile string `json:"token_file" jsonschema:"minLength=1"`
}

// ClientOf renders a client.
func ClientOf(c application.Client) Client {
	return Client{
		ID:            c.ID.String(),
		Name:          c.Name.String(),
		Scopes:        ScopesOf(c.Scopes),
		CreatedAt:     c.CreatedAt,
		TokenIssuedAt: c.TokenIssuedAt,
		LastUsedAt:    c.LastUsedAt,
		RevokedAt:     c.RevokedAt,
	}
}

// ScopesOf renders a scope set.
func ScopesOf(s domain.Scopes) []Scope {
	names := s.Names()
	out := make([]Scope, len(names))
	for i, n := range names {
		out[i] = Scope(n)
	}
	return out
}

// ParseScopes parses scopes from the wire.
func ParseScopes(scopes []Scope) (domain.Scopes, error) { return domain.ParseScopes(names(scopes)) }
