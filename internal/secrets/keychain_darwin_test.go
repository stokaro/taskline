//go:build darwin && cgo && !crosscheck

package secrets_test

import (
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/secrets"
)

// newKeychain returns a store in a keychain file of the test's own, which
// the test deletes; the user's keychains stay untouched.
func newKeychain(c *qt.C, service string) *secrets.Keychain {
	c.Helper()
	k, remove, err := secrets.CreateKeychainFile(filepath.Join(c.TempDir(), "test.keychain-db"), service)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(remove(), qt.IsNil) })
	return k
}

func TestKeychain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	checkStore(c, newKeychain(c, "taskline-test"))
}

// TestKeychainFilesAreSeparate checks that a store in one keychain file
// does not see the values of the same service in another.
func TestKeychainFilesAreSeparate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	k, remove, err := secrets.CreateKeychainFile(filepath.Join(c.TempDir(), "shared.keychain-db"), "taskline-a")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(remove(), qt.IsNil) })
	c.Assert(k.Put(c.Context(), "credential/one", secrets.NewValue([]byte(plain))), qt.IsNil)

	other := newKeychain(c, "taskline-a")
	_, err = other.Get(c.Context(), "credential/one")
	c.Assert(err, qt.ErrorIs, secrets.ErrNotFound, qt.Commentf("another keychain file holds no value of this one"))
}

func TestOpenKeychainNeedsAService(t *testing.T) {
	t.Parallel()
	_, err := secrets.OpenKeychain("")
	qt.Assert(t, err, qt.IsNotNil)
}
