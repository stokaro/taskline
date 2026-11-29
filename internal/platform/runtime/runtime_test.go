package runtime_test

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
)

// shortDir returns a new private directory directly under /tmp. Socket paths
// below t.TempDir() can exceed the 103-byte limit on darwin.
func shortDir(c *qt.C) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tl")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	resolved, err := filepath.EvalSymlinks(dir)
	c.Assert(err, qt.IsNil)
	return resolved
}

// setMode changes the mode of path. The tests use it to create the unsafe
// directories that the package must refuse.
func setMode(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

func locate(c *qt.C) runtime.Layout {
	c.Helper()
	root := shortDir(c)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	l, err := runtime.Locate(filepath.Join(root, "rt"), data)
	c.Assert(err, qt.IsNil)
	return l
}

func TestLocateDerivesThePathFromTheDataDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	link := filepath.Join(root, "alias")
	c.Assert(os.Symlink(data, link), qt.IsNil)
	other := filepath.Join(root, "other")
	c.Assert(os.Mkdir(other, 0o700), qt.IsNil)

	l, err := runtime.Locate(root, data)
	c.Assert(err, qt.IsNil)
	c.Assert(l.Base, qt.Equals, root)
	c.Assert(filepath.Dir(filepath.Dir(l.Dir)), qt.Equals, root)
	c.Assert(filepath.Base(filepath.Dir(l.Dir)), qt.Equals, "taskline-"+strconv.Itoa(os.Geteuid()))
	c.Assert(filepath.Base(l.Dir), qt.Matches, "[0-9a-f]{16}")
	c.Assert(l.Socket, qt.Equals, filepath.Join(l.Dir, runtime.SocketName))
	c.Assert(l.Lock, qt.Equals, filepath.Join(data, runtime.LockName), qt.Commentf("the lock lives next to the store"))

	aliased, err := runtime.Locate(root, link)
	c.Assert(err, qt.IsNil)
	c.Assert(aliased, qt.Equals, l, qt.Commentf("another path to the same directory must find the same socket"))

	separate, err := runtime.Locate(root, other)
	c.Assert(err, qt.IsNil)
	c.Assert(separate.Dir, qt.Not(qt.Equals), l.Dir, qt.Commentf("two stores must not share a runtime directory"))

	_, err = os.Stat(l.Dir)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("Locate must not create anything"))
}

func TestTheLockDoesNotDependOnTheBase(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	one, err := runtime.Locate(filepath.Join(root, "one"), data)
	c.Assert(err, qt.IsNil)
	two, err := runtime.Locate(filepath.Join(root, "two"), data)
	c.Assert(err, qt.IsNil)
	c.Assert(two.Socket, qt.Not(qt.Equals), one.Socket)
	c.Assert(two.Lock, qt.Equals, one.Lock)

	held, err := claim(t.Context(), one, failingProbe)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(held.Close(), qt.IsNil) })
	_, err = claim(t.Context(), two, failingProbe)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("a second base must not give the store a second core"))
}

func TestLocateResolvesTheBase(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	c.Assert(os.Symlink(root, filepath.Join(root, "b")), qt.IsNil)

	l, err := runtime.Locate(filepath.Join(root, "b"), data)
	c.Assert(err, qt.IsNil)
	c.Assert(l.Base, qt.Equals, root)

	missing, err := runtime.Locate(filepath.Join(root, "missing", "..", "nb"), data)
	c.Assert(err, qt.IsNil)
	c.Assert(missing.Base, qt.Equals, filepath.Join(root, "nb"), qt.Commentf("a base that does not exist yet is used as cleaned"))
}

func TestLocateErrors(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	_, err := runtime.Locate(root, filepath.Join(root, "missing"))
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)

	file := filepath.Join(root, "file")
	c.Assert(os.WriteFile(file, nil, 0o600), qt.IsNil)
	_, err = runtime.Locate(root, file)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)

	long := filepath.Join(root, strings.Repeat("d", runtime.MaxSocketPath()))
	_, err = runtime.Locate(long, root)
	c.Assert(err, qt.ErrorIs, runtime.ErrPathTooLong)
	c.Assert(err, qt.ErrorMatches, `the socket path .* bytes, over the limit of \d+; choose a shorter runtime base`)
}

// longestBase returns the base under root whose socket path is as long as
// the platform accepts.
func longestBase(root string) string {
	// The suffix below the base is /taskline-<uid>/<16 hex>/core.sock.
	suffix := len("/taskline-"+strconv.Itoa(os.Geteuid())+"/") + 16 + len("/"+runtime.SocketName)
	return filepath.Join(root, strings.Repeat("b", runtime.MaxSocketPath()-suffix-len(root)-1))
}

func TestLocateAcceptsTheLongestPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	base := longestBase(root)
	l, err := runtime.Locate(base, root)
	c.Assert(err, qt.IsNil)
	c.Assert(len(l.Socket), qt.Equals, runtime.MaxSocketPath())

	_, err = runtime.Locate(base+"b", root)
	c.Assert(err, qt.ErrorIs, runtime.ErrPathTooLong)
}

func TestMaxSocketPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	// sockaddr_un.sun_path is 104 bytes on darwin and 108 on Linux.
	c.Assert(runtime.MaxSocketPath(), qt.Satisfies, func(n int) bool { return n == 103 || n == 107 })
}

func TestPrepareCreatesPrivateDirectories(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	for _, dir := range []string{l.Base, filepath.Dir(l.Dir), l.Dir} {
		fi, err := os.Lstat(dir)
		c.Assert(err, qt.IsNil)
		c.Assert(fi.IsDir(), qt.IsTrue)
		c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o700), qt.Commentf("%s", dir))
	}
	c.Assert(runtime.Prepare(l), qt.IsNil, qt.Commentf("preparing again accepts the existing directories"))
}

func TestPrepareRefusesUnsafeDirectories(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(c *qt.C, l runtime.Layout)
		msg   string
	}{{
		name: "runtime directory open to others",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(l.Dir, 0o700), qt.IsNil)
			setMode(c, l.Dir, 0o755)
		},
		msg: `.* is accessible to other users \(mode -rwxr-xr-x\)`,
	}, {
		name: "user directory readable by the group",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(filepath.Dir(l.Dir), 0o700), qt.IsNil)
			setMode(c, filepath.Dir(l.Dir), 0o740)
		},
		msg: `.* is accessible to other users \(mode -rwxr-----\)`,
	}, {
		name: "runtime directory is a symbolic link",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(filepath.Dir(l.Dir), 0o700), qt.IsNil)
			target := filepath.Join(l.Base, "elsewhere")
			c.Assert(os.Mkdir(target, 0o700), qt.IsNil)
			c.Assert(os.Symlink(target, l.Dir), qt.IsNil)
		},
		msg: `.* is a symbolic link`,
	}, {
		name: "runtime directory is a file",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(filepath.Dir(l.Dir), 0o700), qt.IsNil)
			c.Assert(os.WriteFile(l.Dir, nil, 0o600), qt.IsNil)
		},
		msg: `.* is not a directory`,
	}, {
		name: "base writable by others without the sticky bit",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(l.Base, 0o700), qt.IsNil)
			setMode(c, l.Base, 0o777)
		},
		msg: `.* is writable by other users and not sticky`,
	}, {
		name: "base is a file",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.WriteFile(l.Base, nil, 0o600), qt.IsNil)
		},
		msg: `create the runtime base: .*`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			l := locate(c)
			tc.setup(c, l)
			err := runtime.Prepare(l)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

func TestPrepareAcceptsAStickySharedBase(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(os.MkdirAll(l.Base, 0o700), qt.IsNil)
	setMode(c, l.Base, 0o777|fs.ModeSticky)
	c.Assert(runtime.Prepare(l), qt.IsNil)
}

func TestTryLockIsExclusive(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	first, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)

	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)

	c.Assert(first.Release(), qt.IsNil)
	second, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a released lock can be taken again"))
	c.Assert(second.Release(), qt.IsNil)

	fi, err := os.Lstat(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("the lock file stays after release"))
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))
}

// TestReleaseFreesALockThatACopyOfItsDescriptorShares: the copy stands in
// for the one that a child forked by another goroutine holds until it
// executes its program. Release must free the lock all the same.
func TestReleaseFreesALockThatACopyOfItsDescriptorShares(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	// Inheritable names the descriptor; forks wait while it is
	// inheritable, as they do in a core that hands off.
	syscall.ForkLock.Lock()
	fd, err := lock.Inheritable()
	cerr := lock.CloseOnExec()
	syscall.ForkLock.Unlock()
	c.Assert(err, qt.IsNil)
	c.Assert(cerr, qt.IsNil)
	dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(unix.Close(dup), qt.IsNil) })

	c.Assert(lock.Release(), qt.IsNil)
	next, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a copy of the descriptor kept the lock"))
	c.Assert(next.Release(), qt.IsNil)
	c.Assert(lock.Release(), qt.ErrorMatches, `(?s)release the lock: .*`)
}

func TestTryLockRefusesUnexpectedFiles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	target := filepath.Join(l.Dir, "target")
	c.Assert(os.WriteFile(target, nil, 0o600), qt.IsNil)
	c.Assert(os.Symlink(target, l.Lock), qt.IsNil)
	_, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorMatches, "open the lock file: .*", qt.Commentf("the lock is never taken through a symbolic link"))

	c.Assert(os.Remove(l.Lock), qt.IsNil)
	c.Assert(os.Mkdir(l.Lock, 0o700), qt.IsNil)
	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.Not(qt.IsNil))
}

func TestListenRestrictsTheSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	fi, err := os.Lstat(l.Socket)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode()&fs.ModeSocket, qt.Not(qt.Equals), fs.FileMode(0))
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))

	c.Assert(ln.Addr().String(), qt.Equals, l.Socket)
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.SocketName}, qt.Commentf("the bind path is gone"))

	c.Assert(ln.Close(), qt.IsNil)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("closing the listener removes the socket"))

	_, err = runtime.Listen(t.Context(), filepath.Join(l.Dir, "missing", "core.sock"))
	c.Assert(err, qt.ErrorMatches, "listen on .*")
}

// entries returns the names in dir.
func entries(c *qt.C, dir string) []string {
	c.Helper()
	des, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	names := make([]string, 0, len(des))
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

func TestListenAtTheLongestPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	root := shortDir(c)
	l, err := runtime.Locate(longestBase(root), root)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil, qt.Commentf("the bind path fits where the socket path fits"))
	c.Assert(ln.Close(), qt.IsNil)
}

func TestListenRefusesAnExistingEntry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	c.Assert(os.WriteFile(l.Socket, []byte("not a socket"), 0o600), qt.IsNil)

	_, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.ErrorMatches, "publish the socket at .*")
	c.Assert(err, qt.ErrorIs, fs.ErrExist)
	content, err := os.ReadFile(l.Socket)
	c.Assert(err, qt.IsNil)
	c.Assert(string(content), qt.Equals, "not a socket", qt.Commentf("Listen never replaces an entry"))
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.SocketName}, qt.Commentf("a failed Listen removes its bind path"))
}

func TestListenerKeepsTheSocketWhenAsked(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	ln.SetUnlinkOnClose(false)
	c.Assert(ln.Close(), qt.IsNil)
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.SocketName}, qt.Commentf("the socket stays, as a killed core leaves it"))
}

// TestListenerClosesOnlyItsSocket plants files where the listener had its
// bind path and, after the first Close, its socket: Close removes the
// socket once and touches neither file.
func TestListenerClosesOnlyItsSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	bound := filepath.Join(l.Dir, runtime.BindName)
	c.Assert(os.WriteFile(bound, []byte("planted"), 0o600), qt.IsNil)
	c.Assert(ln.Close(), qt.IsNil)
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.BindName},
		qt.Commentf("Close removes the socket, not what is at its bind path"))

	c.Assert(os.WriteFile(l.Socket, []byte("planted"), 0o600), qt.IsNil)
	c.Assert(ln.Close(), qt.ErrorIs, net.ErrClosed)
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.BindName, runtime.SocketName},
		qt.Commentf("a second Close removes nothing"))
}

func TestListenerCloseToleratesARemovedSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Assert(os.Remove(l.Socket), qt.IsNil)
	c.Assert(ln.Close(), qt.IsNil, qt.Commentf("a socket that is gone already is no error"))
	c.Assert(ln.Close(), qt.ErrorIs, net.ErrClosed, qt.Commentf("a second Close reports the closed listener"))
}

func TestVerifyChecksTheWholeChain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(c *qt.C, l runtime.Layout)
		is    error
		msg   string
	}{{
		name:  "nothing created yet",
		setup: func(*qt.C, runtime.Layout) {},
		is:    runtime.ErrNotFound,
		msg:   "inspect .*/rt: .*",
	}, {
		name:  "no socket",
		setup: func(c *qt.C, l runtime.Layout) { c.Assert(runtime.Prepare(l), qt.IsNil) },
		is:    runtime.ErrNotFound,
		msg:   "inspect .*/core.sock: .*",
	}, {
		name: "base writable by others without the sticky bit",
		setup: func(c *qt.C, l runtime.Layout) {
			listen(c, l)
			setMode(c, l.Base, 0o777)
		},
		is:  runtime.ErrInsecure,
		msg: `.*/rt is writable by other users and not sticky`,
	}, {
		name: "user directory readable by the group",
		setup: func(c *qt.C, l runtime.Layout) {
			listen(c, l)
			setMode(c, filepath.Dir(l.Dir), 0o740)
		},
		is:  runtime.ErrInsecure,
		msg: `.* is accessible to other users \(mode -rwxr-----\)`,
	}, {
		name: "runtime directory open to others",
		setup: func(c *qt.C, l runtime.Layout) {
			listen(c, l)
			setMode(c, l.Dir, 0o755)
		},
		is:  runtime.ErrInsecure,
		msg: `.* is accessible to other users \(mode -rwxr-xr-x\)`,
	}, {
		name: "socket open to others",
		setup: func(c *qt.C, l runtime.Layout) {
			listen(c, l)
			setMode(c, l.Socket, 0o666)
		},
		is:  runtime.ErrInsecure,
		msg: `.*/core.sock has mode -rw-rw-rw-, not -rw-------`,
	}, {
		name: "socket is a file",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(runtime.Prepare(l), qt.IsNil)
			c.Assert(os.WriteFile(l.Socket, nil, 0o600), qt.IsNil)
		},
		is:  runtime.ErrInsecure,
		msg: `.*/core.sock is not a socket; remove it while no core runs`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			l := locate(c)
			tc.setup(c, l)
			err := runtime.Verify(l)
			c.Assert(err, qt.ErrorIs, tc.is)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}

	c := qt.New(t)
	l := locate(c)
	listen(c, l)
	c.Assert(runtime.Verify(l), qt.IsNil)
}

// listen prepares the runtime directory of l and listens on its socket
// until the test ends.
func listen(c *qt.C, l runtime.Layout) {
	c.Helper()
	c.Assert(runtime.Prepare(l), qt.IsNil)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
}

// staleSocket leaves a socket file behind with nothing listening, as a core
// that was killed would.
func staleSocket(c *qt.C, path string) {
	c.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(c.Context(), "unix", path)
	c.Assert(err, qt.IsNil)
	ul, ok := ln.(*net.UnixListener)
	c.Assert(ok, qt.IsTrue)
	ul.SetUnlinkOnClose(false)
	c.Assert(ul.Close(), qt.IsNil)
}

func failingProbe(context.Context, string) error { return errors.New("no answer") }

// claim is runtime.Claim on the real clock.
func claim(ctx context.Context, l runtime.Layout, probe runtime.Probe) (*runtime.Endpoint, error) {
	return runtime.Claim(ctx, l, probe, clock.Real{})
}

func TestClaimOnAFreshDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	probed := false
	ep, err := claim(t.Context(), l, func(context.Context, string) error {
		probed = true
		return nil
	})
	c.Assert(err, qt.IsNil)
	c.Assert(probed, qt.IsFalse, qt.Commentf("nothing to probe without a socket file"))
	c.Assert(ep.Layout, qt.Equals, l)
	c.Assert(ep.Listener().Addr().String(), qt.Equals, l.Socket)

	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("the claim holds the lock"))

	c.Assert(ep.Close(), qt.IsNil)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("closing the endpoint releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestCloseAfterTheServerClosedTheListener(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	ep, err := claim(t.Context(), l, func(context.Context, string) error { return nil })
	c.Assert(err, qt.IsNil)
	c.Assert(ep.Listener().Close(), qt.IsNil)
	c.Assert(ep.Close(), qt.IsNil, qt.Commentf("a listener the server closed is not an error"))
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("the lock is released all the same"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestClaimWhileLockedTouchesNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	held, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(held.Release(), qt.IsNil) })
	staleSocket(c, l.Socket)

	_, err = claim(t.Context(), l, func(context.Context, string) error {
		c.Error("a held lock must stop the claim before any probe")
		return nil
	})
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.IsNil, qt.Commentf("the socket of a locked endpoint is never removed"))
}

func TestClaimRemovesAStaleSocketOnlyAfterTheProbeFails(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	staleSocket(c, l.Socket)

	var probedPath string
	ep, err := claim(t.Context(), l, func(_ context.Context, socket string) error {
		probedPath = socket
		return errors.New("no answer")
	})
	c.Assert(err, qt.IsNil)
	c.Assert(probedPath, qt.Equals, l.Socket)
	c.Assert(ep.Close(), qt.IsNil)
}

func TestClaimLeavesAnAnsweringSocketAlone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	live, err := runtime.Listen(t.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(live.Close(), qt.IsNil) })

	_, err = claim(t.Context(), l, func(context.Context, string) error { return nil })
	c.Assert(err, qt.ErrorIs, runtime.ErrEndpointInUse)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.IsNil, qt.Commentf("an answering socket is never removed"))
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a refused claim releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestClaimRefusesAnEntryThatIsNotASocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	c.Assert(os.WriteFile(l.Socket, []byte("not a socket"), 0o600), qt.IsNil)

	_, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	content, err := os.ReadFile(l.Socket)
	c.Assert(err, qt.IsNil, qt.Commentf("a file that is not a socket is never removed"))
	c.Assert(string(content), qt.Equals, "not a socket")
}

func TestClaimRemovesAnUnpublishedSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	// A core killed between bind and publish leaves its bind path behind.
	staleSocket(c, filepath.Join(l.Dir, runtime.BindName))

	ep, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ep.Close(), qt.IsNil) })
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.SocketName})
}

// TestClaimLeavesAListeningUnpublishedSocketAlone: a socket at the bind
// path that accepts a connection while the lock is free is a server's,
// and Claim refuses it as it refuses an answering socket at the socket
// path.
func TestClaimLeavesAListeningUnpublishedSocketAlone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	bound := filepath.Join(l.Dir, runtime.BindName)
	var lc net.ListenConfig
	live, err := lc.Listen(t.Context(), "unix", bound)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(live.Close(), qt.IsNil) })

	_, err = claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorIs, runtime.ErrEndpointInUse)
	c.Assert(err, qt.ErrorMatches, "the lock is free but a server listens on "+regexp.QuoteMeta(bound))
	c.Assert(entries(c, l.Dir), qt.DeepEquals, []string{runtime.BindName}, qt.Commentf("a listening socket is never removed"))
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a refused claim releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestClaimRefusesAnUnpublishedEntryThatIsNotASocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	bound := filepath.Join(l.Dir, runtime.BindName)
	c.Assert(os.WriteFile(bound, []byte("not a socket"), 0o600), qt.IsNil)

	_, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	content, err := os.ReadFile(filepath.Clean(bound))
	c.Assert(err, qt.IsNil, qt.Commentf("a file that is not a socket is never removed"))
	c.Assert(string(content), qt.Equals, "not a socket")
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a refused claim releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestClaimReportsAnUnusableDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(os.MkdirAll(l.Dir, 0o700), qt.IsNil)
	setMode(c, l.Dir, 0o755)
	_, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
}

func TestClaimReportsAListenFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	// A read-only runtime directory refuses the socket; the lock is in
	// the data directory.
	setMode(c, l.Dir, 0o500)
	c.Cleanup(func() { setMode(c, l.Dir, 0o700) })

	_, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorMatches, "listen on .*")
	c.Assert(errors.Is(err, syscall.EACCES), qt.IsTrue)
}

func TestClaimReportsAStaleSocketItCannotRemove(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	staleSocket(c, l.Socket)
	// A read-only runtime directory refuses the removal of the stale
	// socket.
	setMode(c, l.Dir, 0o500)
	c.Cleanup(func() { setMode(c, l.Dir, 0o700) })

	_, err := claim(t.Context(), l, failingProbe)
	c.Assert(err, qt.ErrorMatches, "remove the stale socket: .*")
	c.Assert(errors.Is(err, syscall.EACCES), qt.IsTrue)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.IsNil, qt.Commentf("the socket is still there"))
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("a failed claim releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}
