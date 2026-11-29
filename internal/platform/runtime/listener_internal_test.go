package runtime

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	qt "github.com/frankban/quicktest"
)

// shortRoot returns a new directory directly under /tmp, because socket
// paths are short.
func shortRoot(c *qt.C) string {
	c.Helper()
	root, err := os.MkdirTemp("/tmp", "tl")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(root), qt.IsNil) })
	return root
}

// prepared returns a prepared layout under a new short directory.
func prepared(c *qt.C) Layout {
	c.Helper()
	root := shortRoot(c)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	l, err := Locate(filepath.Join(root, "rt"), data)
	c.Assert(err, qt.IsNil)
	c.Assert(Prepare(l), qt.IsNil)
	return l
}

func chmod(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

// TestListenPublishesOnlyARestrictedSocket is a white-box test: the socket
// lies at its bind path only for the moment between bind and publish, so
// only a hook inside Listen can look at the socket path in that moment
// without racing a goroutine against it.
func TestListenPublishesOnlyARestrictedSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := prepared(c)
	hooked := false
	ln, err := bindAndPublish(c.Context(), l.Socket, func(bound string) {
		hooked = true
		c.Check(bound, qt.Equals, filepath.Join(l.Dir, BindName))
		perm, serr := checkSocket(bound)
		c.Check(serr, qt.IsNil)
		c.Check(perm, qt.Equals, socketMode, qt.Commentf("the socket is restricted before it is published"))
		_, serr = os.Lstat(l.Socket)
		c.Check(serr, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("nothing is at the socket path before the publish"))
		c.Check(Verify(l), qt.ErrorIs, ErrNotFound, qt.Commentf("a client in this moment finds no socket, not one with another mode"))
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	c.Assert(hooked, qt.IsTrue)

	c.Assert(Verify(l), qt.IsNil, qt.Commentf("the published socket is the restricted one"))
	_, err = os.Lstat(filepath.Join(l.Dir, BindName))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("the bind path is gone once the socket is published"))
}

// TestListenNeverPublishesAnUnrestrictedSocket is a white-box test for the
// same reason: only a hook between the chmod and the publish can undo the
// chmod, as a file system that ignores it does. Listen refuses the socket
// at its bind path, and nothing appears at the socket path.
func TestListenNeverPublishesAnUnrestrictedSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := prepared(c)
	bound := filepath.Join(l.Dir, BindName)
	_, err := bindAndPublish(c.Context(), l.Socket, func(bound string) { chmod(c, bound, 0o644) })
	c.Assert(err, qt.ErrorIs, ErrSocketMode)
	c.Assert(err, qt.ErrorMatches, regexp.QuoteMeta(bound)+" has mode -rw-r--r--, not -rw-------")
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("a socket with another mode is never published"))
	_, err = os.Lstat(bound)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("the refused socket is removed"))
}
