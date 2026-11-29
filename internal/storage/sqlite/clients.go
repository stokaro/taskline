package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const clientColumns = `id, principal_id, name, scopes, state, token_hash,
       created_at, token_issued_at, last_used_at, revoked_at`

func (t txn) Client(ctx context.Context, id domain.ClientID) (application.Client, error) {
	c, err := scanClient(t.tx.QueryRowContext(ctx, `SELECT `+clientColumns+` FROM mcp_clients WHERE id = ?`, id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.Client{}, errx.Classify(errors.New("the MCP client does not exist"), application.ErrNotFound)
	}
	return c, err
}

func (t txn) ActiveClient(ctx context.Context, name domain.ClientName) (application.Client, bool, error) {
	c, err := scanClient(t.tx.QueryRowContext(ctx,
		`SELECT `+clientColumns+` FROM mcp_clients WHERE name = ? AND state = 'active'`, name.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return application.Client{}, false, nil
	}
	if err != nil {
		return application.Client{}, false, err
	}
	return c, true, nil
}

func (t txn) HasClient(ctx context.Context, p domain.PrincipalID, name domain.ClientName) (bool, error) {
	var found bool
	err := t.tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM mcp_clients WHERE principal_id = ? AND name = ?)`, p.String(), name.String()).Scan(&found)
	if err != nil {
		return false, errx.Wrap("look up an MCP client by name", err)
	}
	return found, nil
}

func (t txn) Clients(ctx context.Context, p domain.PrincipalID) (out []application.Client, err error) {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT `+clientColumns+` FROM mcp_clients WHERE principal_id = ? AND state = 'active' ORDER BY name`, p.String())
	if err != nil {
		return nil, errx.Wrap("list MCP clients", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		c, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, errx.Wrap("list MCP clients", err)
	}
	return out, nil
}

func (t txn) InsertClient(ctx context.Context, c application.Client) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO mcp_clients (`+clientColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID.String(), c.Principal.String(), c.Name.String(), c.Scopes.String(), string(c.State), tokenHash(c.TokenHash),
		formatTime(c.CreatedAt), formatTime(c.TokenIssuedAt), nullableTime(c.LastUsedAt), nullableTime(c.RevokedAt))
	if isUniqueViolation(err) {
		return errx.Wrap("insert MCP client "+c.Name.String(), err, application.ErrDuplicate)
	}
	if err != nil {
		return errx.Wrap("insert MCP client "+c.Name.String(), err)
	}
	return nil
}

// UpdateClient changes what may change: the name, the owner and the
// creation time are fixed.
func (t txn) UpdateClient(ctx context.Context, c application.Client) error {
	res, err := t.tx.ExecContext(ctx,
		`UPDATE mcp_clients SET scopes = ?, state = ?, token_hash = ?, token_issued_at = ?, last_used_at = ?, revoked_at = ?
		  WHERE id = ?`,
		c.Scopes.String(), string(c.State), tokenHash(c.TokenHash), formatTime(c.TokenIssuedAt),
		nullableTime(c.LastUsedAt), nullableTime(c.RevokedAt), c.ID.String())
	if err != nil {
		return errx.Wrap("update MCP client "+c.Name.String(), err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errx.Wrap("update MCP client "+c.Name.String(), err)
	}
	if n != 1 {
		return errx.Classify(errors.New("the MCP client "+c.Name.String()+" does not exist"), application.ErrNotFound)
	}
	return nil
}

func tokenHash(h domain.ClientTokenHash) sql.NullString {
	if h.IsZero() {
		return sql.NullString{}
	}
	return sql.NullString{String: h.String(), Valid: true}
}

func scanClient(row scanner) (application.Client, error) {
	var (
		id, principal, name, scopes, state string
		createdAt, issuedAt                string
		hash, lastUsed, revokedAt          sql.NullString
	)
	if err := row.Scan(&id, &principal, &name, &scopes, &state, &hash, &createdAt, &issuedAt, &lastUsed, &revokedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return application.Client{}, err
		}
		return application.Client{}, errx.Wrap("read an MCP client", err)
	}
	c := application.Client{State: application.ClientState(state)}
	var errs []error
	var err error
	c.ID, err = domain.ParseClientID(id)
	errs = append(errs, err)
	c.Principal, err = domain.ParsePrincipalID(principal)
	errs = append(errs, err)
	c.Name, err = domain.ParseClientName(name)
	errs = append(errs, err)
	c.Scopes, err = domain.ParseScopeString(scopes)
	errs = append(errs, err)
	if hash.Valid {
		c.TokenHash, err = domain.ParseClientTokenHash(hash.String)
		errs = append(errs, err)
	}
	c.CreatedAt, err = parseTime(createdAt)
	errs = append(errs, err)
	c.TokenIssuedAt, err = parseTime(issuedAt)
	errs = append(errs, err)
	if lastUsed.Valid {
		c.LastUsedAt, err = parseTime(lastUsed.String)
		errs = append(errs, err)
	}
	if revokedAt.Valid {
		c.RevokedAt, err = parseTime(revokedAt.String)
		errs = append(errs, err)
	}
	if c.State != application.ClientActive && c.State != application.ClientRevoked {
		errs = append(errs, errors.New("unknown state "+state))
	}
	if joined := errors.Join(errs...); joined != nil {
		return application.Client{}, corrupt("read MCP client "+id, joined)
	}
	return c, nil
}
