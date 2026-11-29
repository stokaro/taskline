package core

// The adapters are unexported: only the core's wiring builds them, so
// this test is white-box.

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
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
	creds, conns, chans := credentialSecrets{store: store}, connectorSecrets(store), channelSecrets(store)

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
	c.Assert(conns.classify(secrets.ErrUnavailable), qt.ErrorIs, contract.ErrSecretUnavailable)

	_, err = chans.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, errForeignRef, qt.Commentf("a channel never reads a connector's token"))
	token := "channel/telegram/1a000000-0000-4000-8000-000000000002/token"
	_, err = chans.Get(ctx, token)
	c.Assert(err, qt.ErrorIs, channels.ErrSecretNotFound)
	c.Assert(chans.Put(ctx, token, []byte("bot")), qt.IsNil)
	got, err = chans.Get(ctx, token)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got), qt.Equals, "bot")
	c.Assert(chans.classify(secrets.ErrUnavailable), qt.ErrorIs, channels.ErrSecretUnavailable)
	_, err = conns.Get(ctx, token)
	c.Assert(err, qt.ErrorIs, errForeignRef)
}
