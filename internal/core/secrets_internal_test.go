package core

// The adapters are unexported: only the core's wiring builds them, so
// this test is white-box.

import (
	"math"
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
	creds, conns, chans := credentialSecrets{store: store, scope: "s1"}, connectorSecrets(store), channelSecrets(store)

	c.Assert(creds.Put(ctx, "credential/k/1", []byte("sk-1")), qt.IsNil)
	held, err := store.Get(ctx, "credential/s1/k/1")
	c.Assert(err, qt.IsNil, qt.Commentf("a key is kept under its store's ID"))
	c.Assert(string(held.Reveal()), qt.Equals, "sk-1")
	c.Assert(creds.Put(ctx, "connector/x", []byte("token")), qt.ErrorIs, errForeignRef)
	c.Assert(creds.Delete(ctx, "connector/x"), qt.ErrorIs, errForeignRef)

	_, err = conns.Get(ctx, "credential/s1/k/1")
	c.Assert(err, qt.ErrorIs, errForeignRef, qt.Commentf("a connector never reads an inference key"))
	c.Assert(conns.Put(ctx, "credential/k/2", []byte("x")), qt.ErrorIs, errForeignRef)
	c.Assert(conns.Delete(ctx, "credential/s1/k/1"), qt.ErrorIs, errForeignRef)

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

// TestCredentialKeysKeepToTheirStore checks that two stores that share a
// keychain see only their own keys: the sweep of one never deletes the
// keys of the other.
func TestCredentialKeysKeepToTheirStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := t.Context()
	store := &secrets.Memory{}
	one := credentialSecrets{store: store, scope: "1a000000-0000-4000-8000-000000000001"}
	two := credentialSecrets{store: store, scope: "1a000000-0000-4000-8000-000000000002"}
	c.Assert(one.Put(ctx, "credential/k/1", []byte("sk-1")), qt.IsNil)
	c.Assert(two.Put(ctx, "credential/k/1", []byte("sk-2")), qt.IsNil)
	c.Assert(two.Put(ctx, "credential/k/2", []byte("sk-3")), qt.IsNil)
	c.Assert(store.Put(ctx, "connector/x", secrets.NewValue([]byte("token"))), qt.IsNil)

	got, err := one.List(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []string{"credential/k/1"})
	got, err = two.List(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, []string{"credential/k/1", "credential/k/2"})

	c.Assert(one.Delete(ctx, "credential/k/1"), qt.IsNil)
	got, err = two.List(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.HasLen, 2, qt.Commentf("deleting one store's key leaves the other's"))
}

func TestAuthorityRequiresSecretRebinding(t *testing.T) {
	c := qt.New(t)
	ctx := t.Context()
	base := &secrets.Memory{}
	c.Assert(boundSecrets(nil, 2), qt.IsNil)
	c.Assert(boundSecrets(base, 1), qt.Equals, base)
	after := boundSecrets(base, 2)
	back := boundSecrets(base, 3)
	for _, ref := range []secrets.Ref{"connector/source", "channel/telegram/test/token", "credential/store/key/1"} {
		c.Assert(base.Put(ctx, ref, secrets.NewValue([]byte("previous"))), qt.IsNil)
		_, err := after.Get(ctx, ref)
		c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
		c.Assert(after.Put(ctx, ref, secrets.NewValue([]byte("new"))), qt.IsNil)
		held, err := after.Get(ctx, ref)
		c.Assert(err, qt.IsNil)
		c.Assert(string(held.Reveal()), qt.Equals, "new")
		_, err = back.Get(ctx, ref)
		c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
		names, err := after.List(ctx, string(ref))
		c.Assert(err, qt.IsNil)
		c.Assert(names, qt.DeepEquals, []secrets.Ref{ref})
		c.Assert(after.Delete(ctx, ref), qt.IsNil)
		_, err = after.Get(ctx, ref)
		c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
		original, err := base.Get(ctx, ref)
		c.Assert(err, qt.IsNil)
		c.Assert(string(original.Reveal()), qt.Equals, "previous")
	}
}

func TestCredentialRefAfterAuthorityMove(t *testing.T) {
	c := qt.New(t)
	ctx := t.Context()
	base := &secrets.Memory{}
	const storeID = "64ecf00a-bef2-4c64-861e-353c1bde7f20"
	const ref = "credential/4453ea01-fe46-41d9-b022-91a517835094/6e18197a-a485-4949-b2d0-216bc1e90d96"
	for _, epoch := range []int64{1, 2, 3, math.MaxInt64} {
		a := credentialSecrets{store: boundSecrets(base, epoch), scope: storeID}
		c.Assert(a.Put(ctx, ref, []byte("synthetic")), qt.IsNil)
		got, err := a.List(ctx)
		c.Assert(err, qt.IsNil)
		c.Assert(got, qt.DeepEquals, []string{ref})
		_, err = a.key(ctx, ref)
		c.Assert(err, qt.IsNil)
		c.Assert(a.Delete(ctx, ref), qt.IsNil)
		_, err = a.key(ctx, ref)
		c.Assert(err, qt.ErrorIs, secrets.ErrNotFound)
	}
}
