package core

// The adapters are unexported: only the core's wiring builds them, so
// this test is white-box.

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/secrets"
)

// TestSecretAdaptersKeepToTheirOwners checks that each adapter reaches
// only the references of its owner, and that the connector adapter
// classifies the store's errors as the contract names them.
func TestSecretAdaptersKeepToTheirOwners(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	store := &secrets.Memory{}
	creds, conns := credentialSecrets{store: store}, connectorSecrets{store: store}

	c.Assert(creds.Put(ctx, "credential/k/1", []byte("sk-1")), qt.IsNil)
	c.Assert(creds.Put(ctx, "connector/x", []byte("token")), qt.ErrorIs, errForeignRef)
	c.Assert(creds.Delete(ctx, "connector/x"), qt.ErrorIs, errForeignRef)

	_, err := conns.Get(ctx, "credential/k/1")
	c.Assert(err, qt.ErrorIs, errForeignRef, qt.Commentf("a connector never reads an inference key"))
	c.Assert(conns.Put(ctx, "credential/k/2", []byte("x")), qt.ErrorIs, errForeignRef)
	c.Assert(conns.Delete(ctx, "credential/k/1"), qt.ErrorIs, errForeignRef)

	const ref = "connector/1a000000-0000-4000-8000-000000000001/refresh"
	_, err = conns.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, contract.ErrSecretNotFound)
	c.Assert(conns.Put(ctx, ref, []byte("token")), qt.IsNil)
	got, err := conns.Get(ctx, ref)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "token")
	c.Assert(conns.Delete(ctx, ref), qt.IsNil)
	_, err = conns.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, contract.ErrSecretNotFound)
	c.Assert(connectorError(secrets.ErrUnavailable), qt.ErrorIs, contract.ErrSecretUnavailable)
}
