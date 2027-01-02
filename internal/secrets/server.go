package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/stokaro/taskline/internal/platform/privfile"
)

const (
	vaultName  = "provider-secrets.v1"
	vaultLimit = 16 << 20
	keySize    = 32
)

// vault is scoped to the server installation, outside the workspace.
// The serving core owns the process lock. Nothing is cached across
// operations, including after an ambiguous publication failure.
type vault struct {
	mu     sync.Mutex
	dir    string
	aead   cipher.AEAD
	label  []byte
	exists bool
}

// OpenServer opens a vault with a separately provisioned 32-byte key.
// A server with no vault or key can serve tasks without provider access.
// A configured vault never silently falls back to empty credentials.
func OpenServer(dir, server, keyPath string) (Store, error) {
	if !filepath.IsAbs(dir) || server == "" {
		return nil, ErrUnavailable
	}
	if keyPath == "" {
		if _, err := os.Lstat(filepath.Join(dir, vaultName)); errors.Is(err, fs.ErrNotExist) {
			return nil, nil //nolint:nilnil // No provider store is the explicit tasks-only mode.
		}
		return nil, ErrUnavailable
	}
	if !outside(dir, keyPath) {
		return nil, ErrUnavailable
	}
	raw, err := privfile.Read(keyPath, keySize)
	if err != nil || len(raw) != keySize {
		return nil, ErrUnavailable
	}
	defer clear(raw)
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	v := &vault{dir: dir, aead: aead, label: []byte(vaultName + "/" + server)}
	if _, err = v.read(); err != nil {
		return nil, err
	}
	return v, nil
}

func outside(dir, path string) bool {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return false
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	file, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, file)
	return err == nil && !filepath.IsLocal(rel)
}

func (v *vault) read() (*Memory, error) {
	data, err := privfile.Read(filepath.Join(v.dir, vaultName), vaultLimit)
	if !v.exists && errors.Is(err, fs.ErrNotExist) {
		return &Memory{}, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	plain, err := v.aead.Open(nil, nil, data, v.label)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer clear(plain)
	store := new(Memory)
	if json.Unmarshal(plain, &store.values) != nil || store.values == nil {
		return nil, ErrUnavailable
	}
	v.exists = true
	return store, nil
}

func (v *vault) write(store *Memory) error {
	plain, err := json.Marshal(store.values)
	if err != nil {
		return ErrUnavailable
	}
	defer clear(plain)
	data := v.aead.Seal(nil, nil, plain, v.label) // #nosec G407 -- NewGCMWithRandomNonce generates the nonce and requires nil here.
	return v.publish(data)
}

func (v *vault) publish(data []byte) (err error) {
	if len(data) > vaultLimit {
		return ErrUnavailable
	}
	stage, err := privfile.Stage(v.dir, vaultName, data)
	if err != nil {
		return ErrUnavailable
	}
	defer func() { err = errors.Join(err, stage.Discard()) }()
	if publishErr := stage.Publish(); publishErr != nil {
		return ErrUnavailable
	}
	v.exists = true
	return nil
}

func (v *vault) Put(ctx context.Context, ref Ref, value Value) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	store, err := v.read()
	if err != nil {
		return err
	}
	if err := store.Put(ctx, ref, value); err != nil {
		return err
	}
	return v.write(store)
}

func (v *vault) Get(ctx context.Context, ref Ref) (Value, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	store, err := v.read()
	if err != nil {
		return Value{}, err
	}
	return store.Get(ctx, ref)
}

func (v *vault) Delete(ctx context.Context, ref Ref) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	store, err := v.read()
	if err != nil {
		return err
	}
	if err = store.Delete(ctx, ref); err != nil || store.values == nil {
		return err
	}
	return v.write(store)
}

func (v *vault) List(ctx context.Context, prefix string) ([]Ref, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	store, err := v.read()
	if err != nil {
		return nil, err
	}
	return store.List(ctx, prefix)
}
