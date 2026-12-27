//go:build darwin && cgo && !crosscheck

package secrets_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/procexec"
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

// TestKeychain checks the store in a keychain file of its own, and that
// neither the file's creation, its use nor its deletion changes the
// user's keychain search list.
func TestKeychain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	before := userSearchList(c.Context(), c)
	c.Cleanup(func() {
		// The test's context is canceled before its cleanups run.
		c.Check(userSearchList(context.Background(), c), qt.Equals, before, qt.Commentf("the search list after the keychain file was deleted"))
	})
	k := newKeychain(c, "taskline-test")
	c.Check(userSearchList(c.Context(), c), qt.Equals, before, qt.Commentf("the search list with the keychain file open"))
	checkStore(c, k)
	c.Check(userSearchList(c.Context(), c), qt.Equals, before, qt.Commentf("the search list after the store was used"))
}

// userSearchList returns the user's keychain search list as the security
// tool prints it.
func userSearchList(ctx context.Context, c *qt.C) string {
	c.Helper()
	out := procexec.NewBuffer(64 << 10)
	proc, err := procexec.Start(ctx, procexec.Spec{
		Path: "/usr/bin/security", Args: []string{"list-keychains", "-d", "user"},
		Env: []string{"HOME=" + os.Getenv("HOME"), "USER=" + os.Getenv("USER")}, Stdout: out,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(proc.Wait(), qt.IsNil)
	return out.String()
}
