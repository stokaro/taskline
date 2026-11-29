package application

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ClientState is the lifecycle state of a registered MCP client.
type ClientState string

// Client states. A revoked client keeps its record, so audit records still
// name it; its name may be registered again as a new client.
const (
	ClientActive  ClientState = "active"
	ClientRevoked ClientState = "revoked"
)

// Client is a registered MCP client: one named instance of an agent with
// its own token and scopes (docs/api-and-mcp.md). Its identity is the ID
// and the name, never the agent's executable, the machine or the OS user.
type Client struct {
	ID        domain.ClientID
	Principal domain.PrincipalID
	Name      domain.ClientName
	Scopes    domain.Scopes
	State     ClientState
	// TokenHash is the hash of the current token; zero once revoked.
	TokenHash     domain.ClientTokenHash
	CreatedAt     time.Time
	TokenIssuedAt time.Time
	// LastUsedAt is when the client last connected or changed something;
	// zero when it never has.
	LastUsedAt time.Time
	RevokedAt  time.Time
}

// TokenFiles keeps the token file of each MCP client, which the client's
// bridge reads. Only the core writes it.
type TokenFiles interface {
	// Stage writes the token to a new file that replaces the client's
	// token file only when published.
	Stage(name domain.ClientName, token domain.ClientToken) (StagedToken, error)
	// Remove deletes the client's token file. A missing file is not an
	// error.
	Remove(name domain.ClientName) error
	// Path returns the location of the client's token file.
	Path(name domain.ClientName) string
}

// StagedToken is a token file that waits to replace the current one.
type StagedToken interface {
	// Publish replaces the client's token file durably.
	Publish() error
	// Discard removes the staged file. It does nothing after Publish.
	Discard() error
}

// RegisterClient asks for a new MCP client.
type RegisterClient struct {
	Name string
	// Scopes are the client's scopes; zero means [domain.DefaultScopes].
	Scopes domain.Scopes
}

// IssuedClient is a client with a newly written token file.
type IssuedClient struct {
	Client    Client
	TokenFile string
}

// checkClient checks that the client the actor acts through, if any, is
// still active with the token it authenticated with and holds the scopes in
// need. It returns the client, or the zero Client for an actor without one.
func checkClient(ctx context.Context, tx ReadTx, actor Actor, need domain.Scopes) (Client, error) {
	if actor.Client.IsZero() {
		return Client{}, nil
	}
	c, err := tx.Client(ctx, actor.Client)
	if errors.Is(err, ErrNotFound) {
		return Client{}, errUnauthenticated()
	}
	if err != nil {
		return Client{}, err
	}
	if c.State != ClientActive || c.Principal != actor.Principal || !c.TokenHash.Equal(actor.token) {
		return Client{}, errUnauthenticated()
	}
	if !c.Scopes.Has(need) {
		return Client{}, errDenied(ReasonMissingScope,
			"the MCP client "+c.Name.String()+" does not have the "+(need&^c.Scopes).String()+" scope")
	}
	return c, nil
}

// requireOwner refuses the command to an actor that acts through an MCP
// client: clients are managed by the owner only, so no client can widen
// its own scopes. The refusal is audited ([Service.refuse]) with the
// client name the command names, if a client was registered by it.
func (s *Service) requireOwner(ctx context.Context, actor Actor, command string, t target) error {
	if actor.Client.IsZero() {
		return nil
	}
	return s.refuse(ctx, actor, command, t,
		errDenied(ReasonOwnerOnly, "only the owner manages MCP clients, from the taskline command line"))
}

// AuthenticateClient checks an MCP client's name and token and returns the
// actor that the client's requests run as. Every failure is reported the
// same way, so the answer does not tell which part was wrong.
func (s *Service) AuthenticateClient(ctx context.Context, name, token string) (Actor, Client, error) {
	n, err := domain.ParseClientName(name)
	if err != nil {
		return Actor{}, Client{}, errUnauthenticated()
	}
	// A malformed token is refused like a wrong one, after the lookup, so
	// a registered client's token file that was cut short or edited is
	// logged too.
	tok, tokErr := domain.ParseClientToken(token)
	var (
		c       Client
		refused bool
	)
	check := func(ctx context.Context, tx Tx) error {
		found, ok, err := tx.ActiveClient(ctx, n)
		if err != nil {
			return err
		}
		if !ok {
			return errUnauthenticated()
		}
		if tokErr != nil || !found.TokenHash.Matches(tok) {
			c, refused = found, true
			return errUnauthenticated()
		}
		found.LastUsedAt = s.now()
		c = found
		return tx.UpdateClient(ctx, found)
	}
	if err := s.store.Update(ctx, check); err != nil {
		if refused {
			// A stale token file, or someone trying tokens: the owner
			// rotates the token in either case.
			s.log.LogAttrs(ctx, slog.LevelWarn, "refused the token of a registered MCP client", RequestAttrs(ctx, clientAttrs(c)...)...)
		}
		return Actor{}, Client{}, err
	}
	return Actor{Principal: c.Principal, Client: c.ID, token: c.TokenHash}, c, nil
}

// Command types of the MCP client commands in audit records. They act
// outside any workspace and take no idempotency key. Only the record of a
// denial names the type of the list command.
const (
	CommandRegisterClient  = "clients.register"
	CommandSetClientScopes = "clients.set_scopes"
	CommandRotateClient    = "clients.rotate"
	CommandRevokeClient    = "clients.revoke"
	CommandListClients     = "clients.list"
)

// auditClient stores the audit record of an MCP client command at the
// time now of the command: the client and the names of the fields the
// command changed. The owner runs these commands directly, never through
// an MCP client.
func (s *Service) auditClient(ctx context.Context, tx Tx, actor Actor, command string, outcome Outcome, c Client,
	now time.Time, fields ...string,
) error {
	entry := AuditEntry{Kind: KindClient, ID: c.ID.String(), Fields: fields}
	rec := auditActorOf(actor, Client{}).record(command, outcome, []AuditEntry{entry}, now)
	if outcome == OutcomeUnchanged {
		rec.Reason = ReasonUnchanged
	}
	return s.audit(ctx, tx, rec)
}

// clientAttrs are the audit log attributes of a client. The token and its
// hash are never among them.
func clientAttrs(c Client, more ...slog.Attr) []slog.Attr {
	return append([]slog.Attr{
		slog.String("client", c.Name.String()), slog.String("client_id", c.ID.String()),
	}, more...)
}

// RegisterClient creates an MCP client and writes its token file. It takes
// effect at once; a name that an active client has is refused.
func (s *Service) RegisterClient(ctx context.Context, actor Actor, cmd RegisterClient) (IssuedClient, error) {
	if err := s.requireOwner(ctx, actor, CommandRegisterClient, clientTarget(cmd.Name)); err != nil {
		return IssuedClient{}, err
	}
	name, err := domain.ParseClientName(cmd.Name)
	if err != nil {
		return IssuedClient{}, err
	}
	scopes := cmd.Scopes
	if scopes == 0 {
		scopes = domain.DefaultScopes
	}
	if !scopes.Valid() {
		return IssuedClient{}, invalidScopes()
	}
	u, err := s.ids.NewUUID()
	if err != nil {
		return IssuedClient{}, errx.Wrap("generate a client ID", err)
	}
	id, err := domain.ClientIDFrom(u)
	if err != nil {
		return IssuedClient{}, errx.Wrap("generate a client ID", err)
	}
	registered := func(ctx context.Context, c Client) {
		s.log.LogAttrs(ctx, slog.LevelInfo, "registered an MCP client",
			RequestAttrs(ctx, clientAttrs(c, slog.String("scopes", c.Scopes.String()))...)...)
	}
	return s.issue(ctx, name, registered, func(ctx context.Context, tx Tx, hash domain.ClientTokenHash, now time.Time) (Client, error) {
		_, found, err := tx.ActiveClient(ctx, name)
		if err != nil {
			return Client{}, err
		}
		if found {
			return Client{}, duplicateName()
		}
		c := Client{
			ID: id, Principal: actor.Principal, Name: name, Scopes: scopes, State: ClientActive,
			TokenHash: hash, CreatedAt: now, TokenIssuedAt: now,
		}
		err = tx.InsertClient(ctx, c)
		if errors.Is(err, ErrDuplicate) {
			return Client{}, duplicateName()
		}
		if err != nil {
			return Client{}, err
		}
		return c, s.auditClient(ctx, tx, actor, CommandRegisterClient, OutcomeApplied, c, now, "name", "scopes", "token")
	})
}

// duplicateName is the error for a name an active client has. The
// transport tells it apart by its field and reason.
func duplicateName() error {
	return domain.Invalid("name", domain.ReasonDuplicate, "an MCP client with this name is already registered")
}

func invalidScopes() error {
	return domain.Invalid("scopes", domain.ReasonInvalidValue,
		"a client has the read scope, the read and write scopes, or the admin scope alone")
}

// adminFixed is the error for a change of scopes that would grant or take
// away the admin scope. Only a registration grants it, so a client that
// was registered for tasks never reaches the administrative controls.
func adminFixed() error {
	return domain.Invalid("scopes", domain.ReasonInvalidValue,
		"only a registration grants the admin scope, and an admin client keeps it; register another client instead")
}

// RotateClient gives an MCP client a new token and rewrites its token file.
// The old token stops working at once, including on open connections.
func (s *Service) RotateClient(ctx context.Context, actor Actor, name string) (IssuedClient, error) {
	if err := s.requireOwner(ctx, actor, CommandRotateClient, clientTarget(name)); err != nil {
		return IssuedClient{}, err
	}
	n, err := domain.ParseClientName(name)
	if err != nil {
		return IssuedClient{}, err
	}
	rotated := func(ctx context.Context, c Client) {
		s.log.LogAttrs(ctx, slog.LevelInfo, "rotated the token of an MCP client", RequestAttrs(ctx, clientAttrs(c)...)...)
	}
	return s.issue(ctx, n, rotated, func(ctx context.Context, tx Tx, hash domain.ClientTokenHash, now time.Time) (Client, error) {
		c, err := activeClient(ctx, tx, actor, n)
		if err != nil {
			return Client{}, err
		}
		c.TokenHash, c.TokenIssuedAt = hash, now
		if err := tx.UpdateClient(ctx, c); err != nil {
			return Client{}, err
		}
		return c, s.auditClient(ctx, tx, actor, CommandRotateClient, OutcomeApplied, c, now, "token")
	})
}

// issue generates a token, runs change to store its hash, and replaces the
// token file. The new file is staged before the transaction commits and
// published after, so a failed commit leaves the old file in place. A
// failure to publish leaves the new hash with the old file, which the
// error says how to repair. The callback committed runs once the change
// commits.
func (s *Service) issue(ctx context.Context, name domain.ClientName, committed func(context.Context, Client),
	change func(ctx context.Context, tx Tx, hash domain.ClientTokenHash, now time.Time) (Client, error),
) (IssuedClient, error) {
	if s.tokens == nil {
		return IssuedClient{}, errors.New("this core cannot write MCP token files")
	}
	tok, err := domain.NewClientToken(s.random)
	if err != nil {
		return IssuedClient{}, err
	}
	s.clients.Lock()
	defer s.clients.Unlock()
	var (
		c      Client
		staged StagedToken
	)
	record := func(ctx context.Context, tx Tx) (err error) {
		if c, err = change(ctx, tx, tok.Hash(), s.now()); err != nil {
			return err
		}
		if staged, err = s.tokens.Stage(name, tok); err != nil {
			return errx.Wrap("write the token file of MCP client "+name.String(), err, ErrTokenFile)
		}
		return nil
	}
	if err := s.store.Update(ctx, record); err != nil {
		if staged != nil {
			err = errors.Join(err, staged.Discard())
		}
		return IssuedClient{}, err
	}
	committed(ctx, c)
	if err := staged.Publish(); err != nil {
		return IssuedClient{}, errx.Wrap("the token of MCP client "+name.String()+
			" changed, but its token file could not be written; rotate the token again", err, ErrTokenFile)
	}
	return IssuedClient{Client: c, TokenFile: s.tokens.Path(name)}, nil
}

// activeClient returns the actor's active client with the name.
func activeClient(ctx context.Context, tx ReadTx, actor Actor, name domain.ClientName) (Client, error) {
	c, found, err := tx.ActiveClient(ctx, name)
	if err != nil {
		return Client{}, err
	}
	if !found || c.Principal != actor.Principal {
		return Client{}, errNotFound("MCP client " + name.String())
	}
	return c, nil
}

// RevokeClient invalidates an MCP client's token and removes the client
// and its token file. The record stays, revoked, so audit records keep
// the client's name; the name may be registered again. The revocation
// commits first: when the file cannot be removed afterwards, the client is
// revoked all the same and the error is classified [ErrTokenFile].
func (s *Service) RevokeClient(ctx context.Context, actor Actor, name string) (Client, error) {
	if err := s.requireOwner(ctx, actor, CommandRevokeClient, clientTarget(name)); err != nil {
		return Client{}, err
	}
	n, err := domain.ParseClientName(name)
	if err != nil {
		return Client{}, err
	}
	s.clients.Lock()
	defer s.clients.Unlock()
	var c Client
	revoke := func(ctx context.Context, tx Tx) (err error) {
		if c, err = activeClient(ctx, tx, actor, n); err != nil {
			return err
		}
		now := s.now()
		c.State, c.TokenHash, c.RevokedAt = ClientRevoked, domain.ClientTokenHash{}, now
		if err := tx.UpdateClient(ctx, c); err != nil {
			return err
		}
		return s.auditClient(ctx, tx, actor, CommandRevokeClient, OutcomeApplied, c, now, "state", "token")
	}
	if err := s.store.Update(ctx, revoke); err != nil {
		return Client{}, err
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, "revoked an MCP client", RequestAttrs(ctx, clientAttrs(c)...)...)
	if s.tokens == nil {
		return c, nil
	}
	if err := s.tokens.Remove(n); err != nil {
		return c, errx.Wrap("MCP client "+n.String()+" is revoked and its token no longer works, but its token file remains",
			err, ErrTokenFile)
	}
	return c, nil
}

// SetClientScopes replaces an MCP client's scopes. The change applies at
// once, to the client's open connections too.
func (s *Service) SetClientScopes(ctx context.Context, actor Actor, name string, scopes domain.Scopes) (Client, error) {
	if err := s.requireOwner(ctx, actor, CommandSetClientScopes, clientTarget(name)); err != nil {
		return Client{}, err
	}
	n, err := domain.ParseClientName(name)
	if err != nil {
		return Client{}, err
	}
	if !scopes.Valid() {
		return Client{}, invalidScopes()
	}
	var (
		c   Client
		old domain.Scopes
	)
	replace := func(ctx context.Context, tx Tx) (err error) {
		if c, err = activeClient(ctx, tx, actor, n); err != nil {
			return err
		}
		if c.Scopes.Has(domain.ScopeAdmin) != scopes.Has(domain.ScopeAdmin) {
			return adminFixed()
		}
		old, c.Scopes = c.Scopes, scopes
		if err := tx.UpdateClient(ctx, c); err != nil {
			return err
		}
		outcome, fields := OutcomeUnchanged, []string(nil)
		if old != scopes {
			outcome, fields = OutcomeApplied, []string{"scopes"}
		}
		return s.auditClient(ctx, tx, actor, CommandSetClientScopes, outcome, c, s.now(), fields...)
	}
	if err := s.store.Update(ctx, replace); err != nil {
		return Client{}, err
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, "changed the scopes of an MCP client", RequestAttrs(ctx,
		clientAttrs(c, slog.String("old_scopes", old.String()), slog.String("scopes", c.Scopes.String()))...)...)
	return c, nil
}

// ListClients lists the owner's active MCP clients by name.
func (s *Service) ListClients(ctx context.Context, actor Actor) ([]Client, error) {
	if err := s.requireOwner(ctx, actor, CommandListClients, target{}); err != nil {
		return nil, err
	}
	var out []Client
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		var err error
		out, err = tx.Clients(ctx, actor.Principal)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
