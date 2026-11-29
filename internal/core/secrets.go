package core

import (
	"context"
	"errors"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/secrets"
)

// KeychainService is the service of every item the core keeps in the
// macOS keychain (docs/adr/0003-secret-storage.md). The account of an item
// is its reference, which names its owner: credential/<id>/<n> for an
// inference key, connector/<connection>[/<part>] for a source credential,
// channel/<kind>/<id>/<part> for a notification channel's secrets.
const KeychainService = "com.stokaro.taskline.core"

// The reference prefixes of the secret store's owners. Each adapter below
// reaches only its own, so a connector cannot read an inference key
// through the store it is given, nor the command layer a connector's
// token.
const (
	credentialRefPrefix = "credential/"
	connectorRefPrefix  = "connector/"
	channelRefPrefix    = "channel/"
)

// errForeignRef refuses a reference outside an adapter's prefix.
var errForeignRef = errors.New("the reference belongs to another owner of the secret store")

// credentialSecrets adapts the secret store to the command layer's port
// for inference keys ([application.CredentialSecrets]). It writes and
// deletes; nothing in the command layer reads a key back.
type credentialSecrets struct{ store secrets.Store }

func (c credentialSecrets) Put(ctx context.Context, ref string, key []byte) error {
	if !strings.HasPrefix(ref, credentialRefPrefix) {
		return errForeignRef
	}
	return c.store.Put(ctx, secrets.Ref(ref), secrets.NewValue(key))
}

func (c credentialSecrets) Delete(ctx context.Context, ref string) error {
	if !strings.HasPrefix(ref, credentialRefPrefix) {
		return errForeignRef
	}
	return c.store.Delete(ctx, secrets.Ref(ref))
}

// ownedSecrets adapts the secret store to the port of one owner that
// reads its own secrets back, such as the connector contract's
// ([contract.SecretStore]) or the channels' ([channels.SecretStore]): it
// reaches only references under prefix, and classifies the store's
// errors with that port's sentinels.
type ownedSecrets struct {
	store                 secrets.Store
	prefix                string
	notFound, unavailable errx.Classified
}

var (
	_ contract.SecretStore = ownedSecrets{}
	_ channels.SecretStore = ownedSecrets{}
)

// connectorSecrets returns the store a connector gets.
func connectorSecrets(store secrets.Store) ownedSecrets {
	return ownedSecrets{
		store: store, prefix: connectorRefPrefix, notFound: contract.ErrSecretNotFound, unavailable: contract.ErrSecretUnavailable,
	}
}

// channelSecrets returns the store a notification channel gets.
func channelSecrets(store secrets.Store) ownedSecrets {
	return ownedSecrets{
		store: store, prefix: channelRefPrefix, notFound: channels.ErrSecretNotFound, unavailable: channels.ErrSecretUnavailable,
	}
}

func (o ownedSecrets) Put(ctx context.Context, ref string, value []byte) error {
	if !strings.HasPrefix(ref, o.prefix) {
		return errForeignRef
	}
	return o.classify(o.store.Put(ctx, secrets.Ref(ref), secrets.NewValue(value)))
}

func (o ownedSecrets) Get(ctx context.Context, ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, o.prefix) {
		return nil, errForeignRef
	}
	v, err := o.store.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return nil, o.classify(err)
	}
	return v.Reveal(), nil
}

func (o ownedSecrets) Delete(ctx context.Context, ref string) error {
	if !strings.HasPrefix(ref, o.prefix) {
		return errForeignRef
	}
	return o.classify(o.store.Delete(ctx, secrets.Ref(ref)))
}

// classify classifies an error of the secret store with the owner's
// sentinels.
func (o ownedSecrets) classify(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secrets.ErrNotFound):
		return errx.Wrap("read the secret", err, o.notFound)
	case errors.Is(err, secrets.ErrUnavailable):
		return errx.Wrap("reach the secret store", err, o.unavailable)
	default:
		return err
	}
}
