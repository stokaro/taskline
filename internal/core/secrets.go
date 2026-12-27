package core

import (
	"context"
	"errors"
	"strings"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/ai/inference"
	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/secrets"
)

// KeychainService is the service of every item the core keeps in the
// macOS keychain (docs/adr/0003-secret-storage.md). The account of an item
// is its reference, which names its owner: credential/<store>/<id>/<n>
// for an inference key (see credentialSecrets), connector/<connection>[/<part>] for a source credential,
// channel/<kind>/<id>/<part> for a notification channel's secrets.
const KeychainService = "com.stokaro.taskline.core"

// The reference prefixes of the secret store's owners. Each adapter below
// reaches only its own, so a connector cannot read an inference key
// through the store it is given, nor the command layer a connector's
// token.
const (
	inferenceRefPrefix = "credential/"
	connectorRefPrefix = "connector/"
	channelRefPrefix   = "channel/"
)

// errNoSecretStore says that the platform has no persistent secret store.
var errNoSecretStore = errors.New("this platform has no persistent secret store")

// errForeignRef refuses a reference outside an adapter's prefix.
var errForeignRef = errors.New("the reference belongs to another owner of the secret store")

// credentialSecrets adapts the secret store to the command layer's port
// for inference keys ([application.CredentialSecrets]). It writes, lists
// and deletes; nothing in the command layer reads a key back.
//
// The keychain is one per user, and two stores on one Mac (a second data
// directory, say) share its service; each store's sweep deletes the keys
// its own credentials do not name. So the adapter keeps a store's keys
// under the store's ID: the reference credential/<id>/<n> that a control
// holds is the item credential/<store>/<id>/<n>, and List sees only the
// items of its own store.
type credentialSecrets struct {
	store secrets.Store
	// scope is the store's ID, and never contains a slash.
	scope string
}

// item returns the store's reference for the control's reference ref.
func (c credentialSecrets) item(ref string) (secrets.Ref, error) {
	rest, ok := strings.CutPrefix(ref, inferenceRefPrefix)
	if !ok {
		return "", errForeignRef
	}
	return secrets.Ref(c.prefix() + rest), nil
}

func (c credentialSecrets) prefix() string { return inferenceRefPrefix + c.scope + "/" }

func (c credentialSecrets) Put(ctx context.Context, ref string, key []byte) error {
	item, err := c.item(ref)
	if err != nil {
		return err
	}
	return c.store.Put(ctx, item, secrets.NewValue(key))
}

func (c credentialSecrets) Delete(ctx context.Context, ref string) error {
	item, err := c.item(ref)
	if err != nil {
		return err
	}
	return c.store.Delete(ctx, item)
}

// key reads the key under the control's reference ref for one attempt
// of the core's dispatch. Nothing else reads an inference key back.
func (c credentialSecrets) key(ctx context.Context, ref string) (inference.Key, error) {
	item, err := c.item(ref)
	if err != nil {
		return inference.Key{}, err
	}
	v, err := c.store.Get(ctx, item)
	if err != nil {
		return inference.Key{}, err
	}
	return inference.NewKey(v.Reveal()), nil
}

// List returns the control references of the keys the store's scope
// holds.
func (c credentialSecrets) List(ctx context.Context) ([]string, error) {
	items, err := c.store.List(ctx, c.prefix())
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, inferenceRefPrefix+strings.TrimPrefix(string(it), c.prefix()))
	}
	return out, nil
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
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return errx.Wrap("read the secret", err, o.notFound)
	case errors.Is(err, secrets.ErrUnavailable):
		return errx.Wrap("reach the secret store", err, o.unavailable)
	default:
		return err
	}
}
