package secrets_test

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/secrets"
)

func providerKey(t *testing.T, dir string, n int) string {
	t.Helper()
	c := qt.New(t)
	key := make([]byte, n)
	_, err := rand.Read(key)
	c.Assert(err, qt.IsNil)
	path := filepath.Join(dir, "provider.key")
	c.Assert(os.WriteFile(path, key, 0o600), qt.IsNil)
	return path
}

func TestServerVault(t *testing.T) {
	c := qt.New(t)
	dir := t.TempDir()
	c.Assert(os.Chmod(dir, 0o700), qt.IsNil) // #nosec G302 -- This private test directory needs owner traversal.
	cfg, err := secrets.OpenServer(dir, "installation", "")
	c.Assert(err, qt.IsNil)
	c.Assert(cfg, qt.IsNil)
	path := providerKey(t, t.TempDir(), 32)
	store, err := secrets.OpenServer(dir, "installation", path)
	c.Assert(err, qt.IsNil)
	checkStore(c, store)
	ctx := t.Context()
	const ref = "channels/test"
	c.Assert(store.Put(ctx, ref, secrets.NewValue([]byte(plain))), qt.IsNil)
	file := filepath.Join(dir, "provider-secrets.v1")
	data, err := os.ReadFile(file) // #nosec G304 -- Ciphertext in t.TempDir.
	c.Assert(err, qt.IsNil)
	c.Assert(bytes.Contains(data, []byte(plain)), qt.IsFalse)
	c.Assert(bytes.Contains(data, []byte(ref)), qt.IsFalse)
	reopened, err := secrets.OpenServer(dir, "installation", path)
	c.Assert(err, qt.IsNil)
	got, err := reopened.Get(ctx, ref)
	c.Assert(err, qt.IsNil)
	c.Assert(string(got.Reveal()), qt.Equals, plain)
	for _, key := range []string{"", providerKey(t, t.TempDir(), 32)} {
		_, err = secrets.OpenServer(dir, "installation", key)
		c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	}
	_, err = secrets.OpenServer(dir, "another", path)
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	c.Assert(os.WriteFile(file, []byte("truncated"), 0o600), qt.IsNil)
	_, err = reopened.Get(ctx, ref)
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	_, err = reopened.List(ctx, "")
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	c.Assert(reopened.Put(ctx, ref, secrets.NewValue([]byte("next"))), qt.ErrorIs, secrets.ErrUnavailable)
	c.Assert(reopened.Delete(ctx, ref), qt.ErrorIs, secrets.ErrUnavailable)
	c.Assert(os.Remove(file), qt.IsNil)
	c.Assert(reopened.Delete(ctx, ref), qt.ErrorIs, secrets.ErrUnavailable)
}

func TestServerVaultRequiresSeparateKey(t *testing.T) {
	c := qt.New(t)
	dir := t.TempDir()
	key := providerKey(t, t.TempDir(), 32)
	public := providerKey(t, t.TempDir(), 32)
	c.Assert(os.Chmod(public, 0o644), qt.IsNil) // #nosec G302 -- Exercise rejection of a world-readable synthetic key.
	link := filepath.Join(t.TempDir(), "link")
	c.Assert(os.Symlink(key, link), qt.IsNil)
	for _, p := range []string{
		link, public, providerKey(t, dir, 32), providerKey(t, t.TempDir(), 31),
		providerKey(t, t.TempDir(), 33), "relative", filepath.Join(dir, "missing"),
	} {
		_, err := secrets.OpenServer(dir, "installation", p)
		c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	}
	for _, cfg := range [][2]string{{"relative", "installation"}, {dir, ""}} {
		_, err := secrets.OpenServer(cfg[0], cfg[1], key)
		c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	}
}
