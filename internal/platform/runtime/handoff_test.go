package runtime_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
)

// holdShared takes the lock at path shared on a new open file description,
// as a probe does, until the returned function runs or the test ends.
func holdShared(c *qt.C, path string) (release func()) {
	c.Helper()
	fd := open(c, path)
	c.Assert(syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB), qt.IsNil)
	// Unlock before closing, as a client ends its probe: a child that a
	// parallel test forks holds a copy of the descriptor until it execs.
	release = sync.OnceFunc(func() { c.Check(errors.Join(syscall.Flock(fd, syscall.LOCK_UN), syscall.Close(fd)), qt.IsNil) })
	c.Cleanup(release)
	return release
}

// lockFile creates the lock file of l, as the first core does.
func lockFile(c *qt.C, l runtime.Layout) {
	c.Helper()
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(lock.Release(), qt.IsNil)
}

func TestTryLockTellsAProbeFromACore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	lockFile(c, l)
	release := holdShared(c, l.Lock)
	_, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrProbed)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("a probe is a holder like any other to a caller of TryLock"))
	release()
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("the failed attempt let go of its shared lock"))

	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
	c.Assert(errors.Is(err, runtime.ErrProbed), qt.IsFalse, qt.Commentf("an exclusive holder is a core"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestAcquireWaitsForProbes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := locate(c)
		lockFile(c, l)
		release := holdShared(c, l.Lock)
		go func() {
			c.Check(clock.Sleep(t.Context(), clock.Real{}, time.Second), qt.IsNil)
			release()
		}()

		start := clock.Real{}.Now()
		lock, err := runtime.Acquire(t.Context(), l.Lock, clock.Real{})
		c.Assert(err, qt.IsNil)
		elapsed := clock.Real{}.Now().Sub(start)
		c.Assert(elapsed >= time.Second && elapsed < time.Second+10*time.Millisecond, qt.IsTrue, qt.Commentf("waited %v", elapsed))
		c.Assert(lock.Release(), qt.IsNil)
	})
}

func TestAcquireGivesUpOnAProbeAfterTwoSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := locate(c)
		lockFile(c, l)
		holdShared(c, l.Lock)

		start := clock.Real{}.Now()
		_, err := runtime.Acquire(t.Context(), l.Lock, clock.Real{})
		c.Assert(err, qt.ErrorIs, runtime.ErrProbed)
		c.Assert(err, qt.ErrorMatches, "the lock .*/core.lock stayed held by probes for 2s")
		elapsed := clock.Real{}.Now().Sub(start)
		c.Assert(elapsed >= 2*time.Second && elapsed < 2*time.Second+10*time.Millisecond, qt.IsTrue, qt.Commentf("waited %v", elapsed))
	})
}

func TestAcquireFailsAtOnceOnACore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := locate(c)
		held, err := runtime.TryLock(l.Lock)
		c.Assert(err, qt.IsNil)
		c.Cleanup(func() { c.Check(held.Release(), qt.IsNil) })

		start := clock.Real{}.Now()
		_, err = runtime.Acquire(t.Context(), l.Lock, clock.Real{})
		c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
		c.Assert(errors.Is(err, runtime.ErrProbed), qt.IsFalse)
		c.Assert(clock.Real{}.Now().Sub(start), qt.Equals, time.Duration(0))

		_, err = runtime.Acquire(t.Context(), filepath.Join(l.Dir, "missing", "core.lock"), clock.Real{})
		c.Assert(err, qt.ErrorMatches, "open the lock file: .*", qt.Commentf("other failures are not retried"))
	})
}

func TestAcquireStopsWithTheContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := locate(c)
		lockFile(c, l)
		holdShared(c, l.Lock)

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			c.Check(clock.Sleep(ctx, clock.Real{}, 100*time.Millisecond), qt.IsNil)
			cancel()
		}()
		_, err := runtime.Acquire(ctx, l.Lock, clock.Real{})
		c.Assert(err, qt.ErrorIs, context.Canceled)
		c.Assert(err, qt.ErrorMatches, "take the lock .*: context canceled")
	})
}

// TestLockProbesNeverFailAStartingCore takes and releases the lock many
// times while other goroutines probe it without pause. Each probe holds the
// lock shared for an instant, so a core that met a probe with a plain
// exclusive attempt would fail now and then.
func TestLockProbesNeverFailAStartingCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	lockFile(c, l)
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				_, err := runtime.LockHeld(l.Lock)
				c.Check(err, qt.IsNil)
			}
		})
	}
	defer func() {
		cancel()
		wg.Wait()
	}()
	for i := range 300 {
		lock, err := runtime.Acquire(t.Context(), l.Lock, clock.Real{})
		c.Assert(err, qt.IsNil, qt.Commentf("attempt %d", i))
		held, err := runtime.LockHeld(l.Lock)
		c.Assert(err, qt.IsNil)
		c.Assert(held, qt.IsTrue)
		c.Assert(lock.Release(), qt.IsNil)
	}
}

func TestLockHeld(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	held, err := runtime.LockHeld(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.IsFalse, qt.Commentf("no lock file means no core has run"))
	_, err = os.Lstat(l.Lock)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist, qt.Commentf("a probe does not create the lock file"))

	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	held, err = runtime.LockHeld(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.IsTrue)
	c.Assert(lock.Release(), qt.IsNil)

	held, err = runtime.LockHeld(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(held, qt.IsFalse)
	lock, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("the probe let go of the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestLockHeldRefusesUnexpectedFiles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	target := filepath.Join(filepath.Dir(l.Lock), "target")
	c.Assert(os.WriteFile(target, nil, 0o600), qt.IsNil)
	c.Assert(os.Symlink(target, l.Lock), qt.IsNil)
	_, err := runtime.LockHeld(l.Lock)
	c.Assert(err, qt.ErrorMatches, "open the lock file: .*")

	c.Assert(os.Remove(l.Lock), qt.IsNil)
	c.Assert(os.Mkdir(l.Lock, 0o700), qt.IsNil)
	_, err = runtime.LockHeld(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	c.Assert(err, qt.ErrorMatches, ".* is not a regular file")
}

func TestMarker(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	_, err := runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	c.Assert(runtime.RemoveMarker(l), qt.IsNil, qt.Commentf("removing a missing marker is not an error"))

	m := runtime.Marker{Target: "sha256:" + strings.Repeat("ab", 32), PID: 4242, Time: time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)}
	c.Assert(runtime.WriteMarker(l, m), qt.IsNil)
	fi, err := os.Lstat(l.Marker)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, os.FileMode(0o600))
	c.Assert(filepath.Dir(l.Marker), qt.Equals, filepath.Dir(l.Socket), qt.Commentf("the marker lies next to the socket"))
	raw, err := os.ReadFile(l.Marker)
	c.Assert(err, qt.IsNil)
	c.Assert(string(raw), qt.Equals,
		`{"target_build_id":"sha256:`+strings.Repeat("ab", 32)+`","pid":4242,"time":"2026-11-26T09:30:00Z"}`+"\n")
	got, err := runtime.ReadMarker(l)
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, m)

	m.PID = 7
	c.Assert(runtime.WriteMarker(l, m), qt.IsNil, qt.Commentf("a marker replaces an earlier one"))
	got, err = runtime.ReadMarker(l)
	c.Assert(err, qt.IsNil)
	c.Assert(got.PID, qt.Equals, 7)

	c.Assert(runtime.RemoveMarker(l), qt.IsNil)
	_, err = os.Lstat(l.Marker)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
}

func TestReadMarkerRefusesBadFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(c *qt.C, path string)
		is    error
	}{{
		name:  "not JSON",
		write: func(c *qt.C, path string) { c.Assert(os.WriteFile(path, []byte("handoff"), 0o600), qt.IsNil) },
		is:    runtime.ErrBadMarker,
	}, {
		name: "too long",
		write: func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, []byte(`{"pid":1,"target_build_id":"`+strings.Repeat("x", 5000)+`"}`), 0o600), qt.IsNil)
		},
		is: privfile.ErrTooLarge,
	}, {
		name: "readable by others",
		write: func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, []byte("{}"), 0o600), qt.IsNil)
			setMode(c, path, 0o644)
		},
		is: privfile.ErrInsecure,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			l := locate(c)
			c.Assert(runtime.Prepare(l), qt.IsNil)
			tc.write(c, l.Marker)
			_, err := runtime.ReadMarker(l)
			c.Assert(err, qt.ErrorIs, tc.is)
		})
	}
}

func TestHandoffPending(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		marker bool
		lock   string // "", "free" or "held"
		want   bool
	}{
		{name: "nothing", want: false},
		{name: "a core without a marker", lock: "held", want: false},
		{name: "a marker and a held lock", marker: true, lock: "held", want: true},
		{name: "a marker and a free lock is stale", marker: true, lock: "free", want: false},
		{name: "a marker and no lock file is stale", marker: true, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			l := locate(c)
			c.Assert(runtime.Prepare(l), qt.IsNil)
			if tc.marker {
				c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:t", PID: 1}), qt.IsNil)
			}
			switch tc.lock {
			case "free":
				lockFile(c, l)
			case "held":
				lock, err := runtime.TryLock(l.Lock)
				c.Assert(err, qt.IsNil)
				c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })
			}
			got, err := runtime.HandoffPending(l)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

func TestHandoffPendingReportsAnUnreadableDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	setMode(c, l.Dir, 0o000)
	c.Cleanup(func() { setMode(c, l.Dir, 0o700) })
	_, err := runtime.HandoffPending(l)
	c.Assert(err, qt.ErrorMatches, "inspect .*/core.handoff: .*")

	setMode(c, l.Dir, 0o700)
	c.Assert(runtime.WriteMarker(l, runtime.Marker{PID: 1}), qt.IsNil)
	c.Assert(os.Mkdir(l.Lock, 0o700), qt.IsNil)
	_, err = runtime.HandoffPending(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure, qt.Commentf("an unusable lock file is reported, not taken for a free lock"))
}

// closeOnExec reports whether close-on-exec is set on fd.
func closeOnExec(c *qt.C, fd int) bool {
	c.Helper()
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	c.Assert(err, qt.IsNil)
	return flags&unix.FD_CLOEXEC != 0
}

func TestInheritableKeepsTheLockOpenAcrossExec(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	fd, err := lock.Inheritable()
	c.Assert(err, qt.IsNil)
	c.Assert(closeOnExec(c, fd), qt.IsFalse)
	var st, want syscall.Stat_t
	c.Assert(syscall.Fstat(fd, &st), qt.IsNil)
	c.Assert(syscall.Stat(l.Lock, &want), qt.IsNil)
	c.Assert(st.Dev == want.Dev && st.Ino == want.Ino, qt.IsTrue, qt.Commentf("the descriptor is the lock file"))
	c.Assert(lock.CloseOnExec(), qt.IsNil)
	c.Assert(closeOnExec(c, fd), qt.IsTrue, qt.Commentf("a lock kept after a failed exec does not leak into a child"))
	c.Assert(lock.Release(), qt.IsNil)

	_, err = lock.Inheritable()
	c.Assert(err, qt.ErrorMatches, "keep the lock open across exec: .*")
	c.Assert(lock.CloseOnExec(), qt.ErrorMatches, "close the lock on exec: .*")
}

// inherited returns a descriptor that holds the lock of l alone, as the
// previous image of a core leaves it. The caller owns the descriptor. It
// is close-on-exec from the start, so a child that a parallel test starts
// cannot inherit it and keep the lock.
func inherited(c *qt.C, l runtime.Layout) int {
	c.Helper()
	fd, err := syscall.Open(l.Lock, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	c.Assert(err, qt.IsNil)
	c.Assert(syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB), qt.IsNil)
	return fd
}

func TestAdoptTakesOverAnInheritedLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	fd := inherited(c, l)
	_, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("the inherited descriptor holds the lock"))

	lock, err := runtime.Adopt(fd, l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(closeOnExec(c, fd), qt.IsTrue, qt.Commentf("an adopted lock does not leak into a child"))
	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
	c.Assert(lock.Release(), qt.IsNil)
	lock, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("releasing the adopted lock frees it"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestAdoptRefusesAnotherDescriptor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// fd returns the descriptor to adopt and the lock path.
		fd  func(c *qt.C, l runtime.Layout) (int, string)
		is  error
		msg string
	}{{
		name: "no descriptor",
		fd:   func(_ *qt.C, l runtime.Layout) (int, string) { return -1, l.Lock },
		is:   runtime.ErrInsecure,
		msg:  `.*/core.lock is not open on descriptor -1`,
	}, {
		name: "a descriptor that is not open",
		fd:   func(_ *qt.C, l runtime.Layout) (int, string) { return 1 << 20, l.Lock },
		is:   runtime.ErrInsecure,
		msg:  `(?s)inspect the inherited descriptor 1048576: .*`,
	}, {
		name: "another file",
		fd: func(c *qt.C, l runtime.Layout) (int, string) {
			lockFile(c, l)
			other := filepath.Join(filepath.Dir(l.Lock), "other")
			c.Assert(os.WriteFile(other, nil, 0o600), qt.IsNil)
			return open(c, other), l.Lock
		},
		is:  runtime.ErrInsecure,
		msg: `.*/core.lock is not the file on the inherited descriptor \d+`,
	}, {
		name: "no lock file",
		fd: func(c *qt.C, l runtime.Layout) (int, string) {
			other := filepath.Join(filepath.Dir(l.Lock), "other")
			c.Assert(os.WriteFile(other, nil, 0o600), qt.IsNil)
			return open(c, other), l.Lock
		},
		is:  os.ErrNotExist,
		msg: `inspect the lock file: .*`,
	}, {
		name: "a directory",
		fd: func(c *qt.C, l runtime.Layout) (int, string) {
			dir := filepath.Dir(l.Lock)
			return open(c, dir), dir
		},
		is:  runtime.ErrInsecure,
		msg: `.* is not a regular file`,
	}, {
		name: "the lock file held by another core",
		fd: func(c *qt.C, l runtime.Layout) (int, string) {
			lock, err := runtime.TryLock(l.Lock)
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })
			return open(c, l.Lock), l.Lock
		},
		is:  runtime.ErrLocked,
		msg: `adopt the lock .*`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			l := locate(c)
			fd, path := tc.fd(c, l)
			_, err := runtime.Adopt(fd, path)
			c.Assert(err, qt.ErrorIs, tc.is)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// open opens path read-only and returns the descriptor, which the caller
// owns.
func open(c *qt.C, path string) int {
	c.Helper()
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	c.Assert(err, qt.IsNil)
	return fd
}

func TestClaimHeldServesWithTheGivenLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	staleSocket(c, l.Socket)
	ep, err := runtime.ClaimHeld(t.Context(), l, failingProbe, lock)
	c.Assert(err, qt.IsNil)
	c.Assert(ep.Lock(), qt.Equals, lock)
	c.Assert(ep.Layout, qt.DeepEquals, l)
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", l.Socket)
	c.Assert(err, qt.IsNil)
	c.Assert(conn.Close(), qt.IsNil)
	c.Assert(ep.Close(), qt.IsNil)
	lock, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("closing the endpoint releases the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestClaimHeldReleasesTheLockWhenItFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(c *qt.C, l runtime.Layout)
		is    error
	}{{
		name: "unsafe runtime base",
		setup: func(c *qt.C, l runtime.Layout) {
			c.Assert(os.MkdirAll(l.Base, 0o700), qt.IsNil)
			setMode(c, l.Base, 0o777)
		},
		is: runtime.ErrInsecure,
	}, {
		name: "a server answers on the socket",
		setup: func(c *qt.C, l runtime.Layout) {
			listen(c, l)
		},
		is: runtime.ErrEndpointInUse,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			l := locate(c)
			tc.setup(c, l)
			lock, err := runtime.TryLock(l.Lock)
			c.Assert(err, qt.IsNil)
			_, err = runtime.ClaimHeld(t.Context(), l, func(context.Context, string) error { return nil }, lock)
			c.Assert(err, qt.ErrorIs, tc.is)
			lock, err = runtime.TryLock(l.Lock)
			c.Assert(err, qt.IsNil, qt.Commentf("the lock was released"))
			c.Assert(lock.Release(), qt.IsNil)
		})
	}
}

func TestVerifyClassifiesAnUnrestrictedSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := locate(c)
	listen(c, l)
	setMode(c, l.Socket, 0o644)
	err := runtime.Verify(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrSocketMode)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)

	setMode(c, l.Dir, 0o755)
	err = runtime.Verify(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	c.Assert(errors.Is(err, runtime.ErrSocketMode), qt.IsFalse, qt.Commentf("only the socket's own mode is transient"))
}
