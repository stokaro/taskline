package core

import (
	"context"
	"errors"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/secrets"
)

// KeychainService is the service of every item the core keeps in the
// macOS keychain (docs/adr/0003-secret-storage.md). The account of an item
// is its reference, which names its owner: credential/<id>/<n> for an
// inference key, connector/<connection>[/<part>] for a source credential.
const KeychainService = "com.stokaro.taskline.core"

// The reference prefixes of the secret store's owners. Each adapter below
// reaches only its own, so a connector cannot read an inference key
// through the store it is given, nor the command layer a connector's
// token.
const (
	credentialRefPrefix = "credential/"
	connectorRefPrefix  = "connector/"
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

// connectorSecrets adapts the secret store to the connector contract's
// port ([contract.SecretStore]), limited to connector references, with
// the store's errors classified as the contract names them.
type connectorSecrets struct{ store secrets.Store }

var _ contract.SecretStore = connectorSecrets{}

func (c connectorSecrets) Put(ctx context.Context, ref string, value []byte) error {
	if !strings.HasPrefix(ref, connectorRefPrefix) {
		return errForeignRef
	}
	return connectorError(c.store.Put(ctx, secrets.Ref(ref), secrets.NewValue(value)))
}

func (c connectorSecrets) Get(ctx context.Context, ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, connectorRefPrefix) {
		return nil, errForeignRef
	}
	v, err := c.store.Get(ctx, secrets.Ref(ref))
	if err != nil {
		return nil, connectorError(err)
	}
	return v.Reveal(), nil
}

func (c connectorSecrets) Delete(ctx context.Context, ref string) error {
	if !strings.HasPrefix(ref, connectorRefPrefix) {
		return errForeignRef
	}
	return connectorError(c.store.Delete(ctx, secrets.Ref(ref)))
}

// connectorError classifies an error of the secret store for a connector.
func connectorError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, secrets.ErrNotFound):
		return errx.Wrap("read the connector secret", err, contract.ErrSecretNotFound)
	case errors.Is(err, secrets.ErrUnavailable):
		return errx.Wrap("reach the secret store", err, contract.ErrSecretUnavailable)
	default:
		return err
	}
}
