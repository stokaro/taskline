package sqlite_test

import (
	"bytes"
	"context"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestUpgradeFromSchema11 upgrades a store whose clients predate the admin
// scope: each keeps its scopes, its receipts still reference it, and the
// upgraded store takes an admin client.
func TestUpgradeFromSchema11(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:11]
	v11, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(v11.Info().SchemaVersion, qt.Equals, 11)
	reader, writer := f.newClient(v11, "reader", 1), f.newClient(v11, "writer", 2)
	reader.Scopes = domain.ScopeRead
	c.Assert(write(c, v11, func(ctx context.Context, tx application.Tx) error {
		return tx.InsertClient(ctx, reader)
	}), qt.IsNil)
	c.Assert(write(c, v11, func(ctx context.Context, tx application.Tx) error {
		return tx.InsertClient(ctx, writer)
	}), qt.IsNil)
	owner := v11.Info().Owner
	tok, err := domain.NewClientToken(bytes.NewReader(bytes.Repeat([]byte{2}, 32)))
	c.Assert(err, qt.IsNil)
	actor, _, err := f.service(v11).AuthenticateClient(bounded(t), writer.Name.String(), tok.Reveal())
	c.Assert(err, qt.IsNil)
	_, err = f.service(v11).CreateTask(bounded(t), actor, application.CreateTask{
		Workspace: v11.Info().Workspace, Key: f.key(), ID: f.taskID(), Title: "Through a client",
	})
	c.Assert(err, qt.IsNil)
	before := view(c, v11, func(ctx context.Context, tx application.ReadTx) ([]application.Client, error) {
		return tx.Clients(ctx, owner)
	})
	c.Assert(before, qt.HasLen, 2)
	c.Assert(v11.Close(), qt.IsNil)

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	clients := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) ([]application.Client, error) {
		return tx.Clients(ctx, owner)
	})
	c.Assert(clients, qt.CmpEquals(cmpDomain), before)
	c.Assert(column[string](c, f.raw(), `SELECT client_id FROM command_receipts WHERE client_id IS NOT NULL`),
		qt.DeepEquals, []string{writer.ID.String()})

	admin := f.newClient(upgraded, "keys", 3)
	admin.Scopes = domain.ScopeAdmin
	c.Assert(write(c, upgraded, func(ctx context.Context, tx application.Tx) error {
		return tx.InsertClient(ctx, admin)
	}), qt.IsNil)
	got := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) (application.Client, error) {
		return tx.Client(ctx, admin.ID)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), admin)
}
