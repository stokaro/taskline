package runtime

import (
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"
)

// TestProbeFreesTheLockThatACopyOfItsDescriptorShares is a white-box test:
// LockHeld opens its descriptor and closes it before it returns, so only
// a call of probe with a file the test opened can keep a copy of that
// descriptor open, as a child forked during the probe does.
func TestProbeFreesTheLockThatACopyOfItsDescriptorShares(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := filepath.Join(c.TempDir(), "core.lock")
	c.Assert(os.WriteFile(path, nil, 0o600), qt.IsNil)
	f, err := os.Open(filepath.Clean(path))
	c.Assert(err, qt.IsNil)
	dup, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(unix.Close(dup), qt.IsNil) })

	held, err := probe(f, path)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.IsFalse)
	lock, err := TryLock(path)
	c.Assert(err, qt.IsNil, qt.Commentf("a copy of the descriptor kept the shared lock"))
	c.Assert(lock.Release(), qt.IsNil)
	_, err = probe(f, path)
	c.Assert(err, qt.ErrorMatches, `(?s).*file already closed.*`)
}
