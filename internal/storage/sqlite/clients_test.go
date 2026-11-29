package sqlite_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func (f *fixture) clientID() domain.ClientID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.ClientIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

func (f *fixture) newClient(s *sqlite.Store, name string, seed byte) application.Client {
	f.c.Helper()
	n, err := domain.ParseClientName(name)
	f.c.Assert(err, qt.IsNil)
	tok, err := domain.NewClientToken(bytes.NewReader(bytes.Repeat([]byte{seed}, 32)))
	f.c.Assert(err, qt.IsNil)
	at := time.Date(2026, 11, 26, 9, 0, 0, int(seed)*1000, time.UTC)
	return application.Client{
		ID: f.clientID(), Principal: s.Info().Owner, Name: n, Scopes: domain.DefaultScopes, State: application.ClientActive,
		TokenHash: tok.Hash(), CreatedAt: at, TokenIssuedAt: at,
	}
}

func write(c *qt.C, s *sqlite.Store, fn func(ctx context.Context, tx application.Tx) error) error {
	c.Helper()
	return s.Update(bounded(c), fn)
}

func view[T any](c *qt.C, s *sqlite.Store, fn func(ctx context.Context, tx application.ReadTx) (T, error)) T {
	c.Helper()
	var out T
	c.Assert(s.View(bounded(c), func(ctx context.Context, tx application.ReadTx) (err error) {
		out, err = fn(ctx, tx)
		return err
	}), qt.IsNil)
	return out
}

func TestClientRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	a, b := f.newClient(s, "codex-personal", 1), f.newClient(s, "claude-acme", 2)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.InsertClient(ctx, a), tx.InsertClient(ctx, b))
	}), qt.IsNil)

	got := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Client, error) {
		return tx.Client(ctx, a.ID)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), a)
	active := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Client, error) {
		cl, found, err := tx.ActiveClient(ctx, b.Name)
		c.Assert(found, qt.IsTrue)
		return cl, err
	})
	c.Assert(active, qt.CmpEquals(cmpDomain), b)
	list := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.Client, error) {
		return tx.Clients(ctx, s.Info().Owner)
	})
	c.Assert(list, qt.CmpEquals(cmpDomain), []application.Client{b, a}, qt.Commentf("listed by name"))

	admin := f.newClient(s, "keys", 4)
	admin.Scopes = domain.ScopeAdmin
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, admin) }), qt.IsNil)
	got = view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Client, error) {
		return tx.Client(ctx, admin.ID)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), admin)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		admin.State, admin.TokenHash, admin.RevokedAt = application.ClientRevoked, domain.ClientTokenHash{}, admin.CreatedAt
		return tx.UpdateClient(ctx, admin)
	}), qt.IsNil)

	// Every changeable field round-trips; the revoked client leaves the
	// list and frees its name.
	a.Scopes = domain.ScopeRead
	a.LastUsedAt = time.Date(2026, 11, 26, 10, 0, 0, 1000, time.UTC)
	a.State, a.TokenHash, a.RevokedAt = application.ClientRevoked, domain.ClientTokenHash{}, time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateClient(ctx, a) }), qt.IsNil)
	got = view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Client, error) {
		return tx.Client(ctx, a.ID)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), a)
	list = view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.Client, error) {
		return tx.Clients(ctx, s.Info().Owner)
	})
	c.Assert(list, qt.CmpEquals(cmpDomain), []application.Client{b})
	found := view(c, s, func(ctx context.Context, tx application.ReadTx) (bool, error) {
		_, found, err := tx.ActiveClient(ctx, a.Name)
		return found, err
	})
	c.Assert(found, qt.IsFalse)

	again := f.newClient(s, "codex-personal", 3)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, again) }), qt.IsNil)
}

func TestClientNotFound(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	missing := f.newClient(s, "missing", 1)

	err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		_, err := tx.Client(ctx, missing.ID)
		return err
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.UpdateClient(ctx, missing) })
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestInsertClientRefusesAnActiveName(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	first := f.newClient(s, "claude-personal", 1)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, first) }), qt.IsNil)

	err := write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.InsertClient(ctx, f.newClient(s, "claude-personal", 2))
	})
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error {
		dup := f.newClient(s, "other", 3)
		dup.ID = first.ID
		return tx.InsertClient(ctx, dup)
	})
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate)
}

func TestInsertClientReportsOtherFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	stranger := f.newClient(s, "stranger", 1)
	u, err := f.ids.NewUUID()
	c.Assert(err, qt.IsNil)
	stranger.Principal, err = domain.PrincipalIDFrom(u)
	c.Assert(err, qt.IsNil)

	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, stranger) })
	c.Assert(err, qt.ErrorMatches, "insert MCP client stranger: .*FOREIGN KEY.*")
	c.Assert(err, qt.Not(qt.ErrorIs), application.ErrDuplicate)
}

// TestReceiptsAreKeptPerClient checks that the client is part of the key:
// a principal acting directly and each of its clients can hold a receipt
// under the same idempotency key, and each reads back its own.
func TestReceiptsAreKeptPerClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	a, b := f.newClient(s, "codex-personal", 1), f.newClient(s, "claude-acme", 2)
	key := f.key()
	receipt := func(client domain.ClientID, hash byte) application.Receipt {
		return application.Receipt{
			Key:         application.ReceiptKey{Lineage: info.AuthorityLineage, Actor: info.Owner, Client: client, Key: key},
			RequestHash: strings.Repeat(string(hash), 64),
			CommandType: "tasks.create",
			WorkspaceID: info.Workspace,
			Outcome:     application.OutcomeApplied,
			Affected:    []application.Affected{{Kind: "task", ID: string(hash), Revision: 1}},
			CreatedAt:   time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC),
		}
	}
	direct, byA, byB := receipt(domain.ClientID{}, '0'), receipt(a.ID, '1'), receipt(b.ID, '2')
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.InsertClient(ctx, a), tx.InsertClient(ctx, b),
			tx.SaveReceipt(ctx, direct), tx.SaveReceipt(ctx, byA), tx.SaveReceipt(ctx, byB))
	}), qt.IsNil)

	for _, want := range []application.Receipt{direct, byA, byB} {
		got := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Receipt, error) {
			r, found, err := tx.Receipt(ctx, want.Key)
			c.Assert(found, qt.IsTrue)
			return r, err
		})
		c.Assert(got, qt.CmpEquals(cmpDomain), want)
	}
	for _, again := range []application.Receipt{direct, byA} {
		err := write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveReceipt(ctx, again) })
		c.Assert(err, qt.ErrorIs, application.ErrDuplicate, qt.Commentf("client %q", again.Key.Client))
	}

	// A receipt cannot name a client that does not exist.
	orphan := byA
	orphan.Key.Client = f.clientID()
	err := write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveReceipt(ctx, orphan) })
	c.Assert(err, qt.ErrorMatches, ".*FOREIGN KEY constraint failed.*")
	missing := view(c, s, func(ctx context.Context, tx application.ReadTx) (bool, error) {
		_, found, err := tx.Receipt(ctx, orphan.Key)
		return found, err
	})
	c.Assert(missing, qt.IsFalse)
}

// TestAFailedReceiptLookupIsAnError checks that a receipt the store could
// not look up is an error, not a missing receipt: a retry that took it for
// a first request would make its change again.
func TestAFailedReceiptLookupIsAnError(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	key := application.ReceiptKey{Lineage: info.AuthorityLineage, Actor: info.Owner, Key: f.key()}

	err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, found, err := tx.Receipt(canceled, key)
		c.Check(found, qt.IsFalse)
		return err
	})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(err, qt.ErrorMatches, "read a receipt: context canceled")
}

// TestAFailedClientUpdateNamesTheClient checks that an update the store
// could not run is an error that names the client, as the owner's log
// shows it, and not a missing client.
func TestAFailedClientUpdateNamesTheClient(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	client := f.newClient(s, "codex-personal", 1)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }), qt.IsNil)

	err := write(c, s, func(ctx context.Context, tx application.Tx) error {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		return tx.UpdateClient(canceled, client)
	})
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(err, qt.Not(qt.ErrorIs), application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, "update MCP client codex-personal: context canceled")
}

// TestClientChecksRefuseInvalidRows writes rows straight to the table, past
// the domain, so only the schema stands between them and the store.
func TestClientChecksRefuseInvalidRows(t *testing.T) {
	t.Parallel()
	const (
		at   = "2026-11-26T08:00:00.000000Z"
		hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	)
	type row struct{ name, scopes, state, hash, revoked any }
	good := row{"claude-personal", "read write", "active", hash, nil}
	tests := map[string]func(r row) row{
		"valid":                  func(r row) row { return r },
		"empty name":             func(r row) row { r.name = ""; return r },
		"long name":              func(r row) row { r.name = strings.Repeat("a", 65); return r },
		"uppercase name":         func(r row) row { r.name = "Claude"; return r },
		"leading hyphen":         func(r row) row { r.name = "-a"; return r },
		"trailing hyphen":        func(r row) row { r.name = "a-"; return r },
		"underscore":             func(r row) row { r.name = "a_b"; return r },
		"admin":                  func(r row) row { r.scopes = "admin"; return r },
		"unknown scope":          func(r row) row { r.scopes = "owner"; return r },
		"admin with read":        func(r row) row { r.scopes = "read admin"; return r },
		"write only":             func(r row) row { r.scopes = "write"; return r },
		"scope order":            func(r row) row { r.scopes = "write read"; return r },
		"unknown state":          func(r row) row { r.state = "pending"; return r },
		"active without a token": func(r row) row { r.hash = nil; return r },
		"revoked with a token":   func(r row) row { r.state, r.revoked = "revoked", at; return r },
		"revoked without a time": func(r row) row { r.state, r.hash = "revoked", nil; return r },
		"uppercase hash":         func(r row) row { r.hash = strings.ToUpper(hash); return r },
		"short hash":             func(r row) row { r.hash = hash[:63]; return r },
		"active with a time":     func(r row) row { r.revoked = at; return r },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			r := change(good)

			_, err := f.raw().ExecContext(bounded(t),
				`INSERT INTO mcp_clients (id, principal_id, name, scopes, state, token_hash, created_at, token_issued_at, revoked_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				f.clientID().String(), s.Info().Owner.String(), r.name, r.scopes, r.state, r.hash, at, at, r.revoked)
			if name == "valid" || name == "admin" {
				c.Assert(err, qt.IsNil)
				return
			}
			c.Assert(err, qt.ErrorMatches, "(?s).*CHECK constraint failed.*")
		})
	}
}

func TestCorruptClientRows(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"revocation time": `UPDATE mcp_clients SET token_hash = NULL, state = 'revoked', revoked_at = 'x'`,
		"creation time":   `UPDATE mcp_clients SET created_at = 'yesterday'`,
		"last use":        `UPDATE mcp_clients SET last_used_at = 'never'`,
		"state":           `PRAGMA ignore_check_constraints = ON; UPDATE mcp_clients SET state = 'paused'`,
	}
	for name, query := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			client := f.newClient(s, "agent", 1)
			c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }), qt.IsNil)
			f.exec(query)

			err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
				_, err := tx.Client(ctx, client.ID)
				return err
			})
			assertCorrupt(c, err)
		})
	}
}

// TestUpgradeKeepsTheOwnersReceipts upgrades a store at schema version 1
// that holds a receipt and a task the owner created, and checks that the
// owner's retry still replays and that the old receipt belongs to the
// owner acting directly, not to any MCP client.
func TestUpgradeKeepsTheOwnersReceipts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)
	v1, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v1.Info()
	c.Assert(v1.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 1)

	// Schema 1 has no client column, which this build writes, so the
	// command runs on an upgraded copy of the store, and its rows go back
	// into the store at schema 1.
	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	// VACUUM INTO fills an empty file and keeps its mode; a file it
	// creates gets the umask's, which the store refuses.
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	owner := application.Actor{Principal: info.Owner}
	cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: "Before the upgrade"}
	created, err := staging.service(copied).CreateTask(bounded(t), owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(copied.Close(), qt.IsNil)

	// ATTACH holds for one connection only.
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	for _, stmt := range []string{
		`ATTACH DATABASE '` + staging.path + `' AS staged`,
		`INSERT INTO tasks (` + schema1TaskColumns + `) SELECT ` + schema1TaskColumns + ` FROM staged.tasks`,
		`UPDATE workspaces SET change_seq = (SELECT change_seq FROM staged.workspaces WHERE id = workspaces.id)`,
		`INSERT INTO command_receipts SELECT authority_lineage, actor_id, idempotency_key, request_hash, command_type,
		     workspace_id, outcome, commit_seq, affected, result, created_at FROM staged.command_receipts`,
		`DETACH DATABASE staged`,
	} {
		_, err = conn.ExecContext(bounded(t), stmt)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", stmt))
	}
	c.Assert(conn.Close(), qt.IsNil)

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, len(builtIn(c)))

	again, err := f.service(upgraded).CreateTask(bounded(t), owner, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.CmpEquals(cmpDomain), created.Task())

	client := f.newClient(upgraded, "codex-personal", 1)
	c.Assert(write(c, upgraded, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }),
		qt.IsNil)
	key := application.ReceiptKey{Lineage: info.AuthorityLineage, Actor: info.Owner, Key: cmd.Key}
	asClient := key
	asClient.Client = client.ID
	found := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) ([]bool, error) {
		_, direct, err := tx.Receipt(ctx, key)
		if err != nil {
			return nil, err
		}
		_, through, err := tx.Receipt(ctx, asClient)
		return []bool{direct, through}, err
	})
	c.Assert(found, qt.DeepEquals, []bool{true, false}, qt.Commentf("the old receipt is the owner's, made directly"))
}
