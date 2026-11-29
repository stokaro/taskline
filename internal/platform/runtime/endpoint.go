package runtime

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
)

// Classifications of endpoint failures.
var (
	// ErrLocked reports that another process holds the single-instance lock.
	ErrLocked = errx.NewSentinel("the single-instance lock is held by another process")
	// ErrProbed reports that only probes hold the lock ([LockHeld]), each
	// of them shared and for an instant. It is an [ErrLocked].
	ErrProbed = errx.NewSentinel("the single-instance lock is held by a probe", ErrLocked)
	// ErrEndpointInUse reports that a server answered the handshake on the
	// socket although the lock was free, so the socket is not stale.
	ErrEndpointInUse = errx.NewSentinel("a server answers on the socket")
)

// acquireTimeout bounds how long [Acquire] waits for probes to let go of
// the lock, and acquireDelay is the pause between its attempts.
const (
	acquireTimeout = 2 * time.Second
	acquireDelay   = 5 * time.Millisecond
)

// Lock is a held single-instance lock: an exclusive flock(2) on the lock
// file in the data directory. The kernel releases it when the process
// exits, however it exits, so a lock is never stale and its file is never
// removed; removing it would let two processes lock two different files of
// the same name.
//
// The package relies on the flock semantics that macOS and Linux share. A
// lock belongs to an open file description: a second open of the file,
// even in the same process, does not hold it, and the lock ends when the
// last descriptor of its description closes. Shared locks coexist, and an
// exclusive lock excludes every other lock. A descriptor that survives an
// exec keeps its description, and with it the lock ([Lock.Inheritable],
// [Adopt]). The package never uses fcntl(2) record locks: they belong to a
// process, end when any descriptor of the file closes, and interact with
// flock locks on macOS but not on Linux. A data directory on a network file
// system is not supported; Linux emulates flock there with record locks,
// and SQLite's WAL mode needs a local file system anyway.
type Lock struct {
	f *os.File
}

// TryLock takes the lock at path without waiting. It returns an error
// classified [ErrLocked] when another open file description holds it, which
// includes a second open in this process. When only probes hold it, the
// error is an [ErrProbed]: a probe holds the lock shared, and a shared
// request on the file is granted while probes hold it and refused while
// a core holds it exclusively.
func TryLock(path string) (*Lock, error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, socketMode)
	if err != nil {
		return nil, errx.Wrap("open the lock file", err)
	}
	if err = checkLockFile(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err = lockNow(f, path); err != nil {
		// lockNow may hold the lock shared, to tell a probe from a core.
		// It is unlocked before the file closes, as Release does: a child
		// forked at that moment would keep it with its copy of the
		// descriptor.
		return nil, errors.Join(err, errx.Wrap("release the lock", flock(f, syscall.LOCK_UN)), f.Close())
	}
	return &Lock{f: f}, nil
}

// lockNow takes the lock on f exclusively without waiting. When another
// description holds it, a shared request tells who does.
func lockNow(f *os.File, path string) error {
	err := flock(f, syscall.LOCK_EX|syscall.LOCK_NB)
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		return wrapLock(path, err)
	}
	err = flock(f, syscall.LOCK_SH|syscall.LOCK_NB)
	switch {
	case err == nil:
		return errx.Wrap("take the lock "+path, syscall.EWOULDBLOCK, ErrProbed)
	case errors.Is(err, syscall.EWOULDBLOCK):
		return errx.Wrap("take the lock "+path, err, ErrLocked)
	}
	return wrapLock(path, err)
}

// wrapLock describes a failure to take the lock at path; nil stays nil.
func wrapLock(path string, err error) error {
	return errx.Wrap("take the lock "+path, err)
}

// Acquire takes the lock at path like [TryLock], and waits for probes: it
// tries again every 5 ms for up to 2 s while only probes hold the lock, so
// a probe that meets a starting core cannot make it fail. When another
// core holds the lock exclusively, it fails at once with [ErrLocked]; when
// probes still hold it after 2 s, it fails with [ErrProbed].
func Acquire(ctx context.Context, path string, clk clock.Clock) (*Lock, error) {
	deadline := clk.Now().Add(acquireTimeout)
	for {
		lock, err := TryLock(path)
		if !errors.Is(err, ErrProbed) {
			return lock, err
		}
		if !clk.Now().Before(deadline) {
			return nil, errx.Classify(errors.New("the lock "+path+" stayed held by probes for "+acquireTimeout.String()), ErrProbed)
		}
		if err := clock.Sleep(ctx, clk, acquireDelay); err != nil {
			return nil, errx.Wrap("take the lock "+path, err)
		}
	}
}

func checkLockFile(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return errx.Wrap("inspect the lock file", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	switch {
	case !fi.Mode().IsRegular():
		return insecure(f.Name(), "is not a regular file")
	case !ok || int(st.Uid) != os.Geteuid():
		return insecure(f.Name(), "is owned by another user")
	}
	return nil
}

// flock applies flock(2) with how to the descriptor of f.
func flock(f *os.File, how int) error {
	return control(f, func(fd int) error { return syscall.Flock(fd, how) })
}

// control runs fn on the descriptor of f.
func control(f *os.File, fn func(fd int) error) error {
	raw, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var fnErr error
	if err := raw.Control(func(fd uintptr) { fnErr = fn(int(fd)) }); err != nil {
		return err
	}
	return fnErr
}

// Release releases the lock. The lock file stays in place. It unlocks the
// file before it closes the descriptor: a child that another goroutine
// forks holds a copy of every descriptor until it executes its program,
// close-on-exec ones too, and such a copy would keep a lock that is only
// closed.
func (l *Lock) Release() error {
	return errors.Join(errx.Wrap("release the lock", flock(l.f, syscall.LOCK_UN)), l.f.Close())
}

// Inheritable makes the lock survive an exec of this process: it clears
// close-on-exec, which Go sets on every file it opens, on the lock's
// descriptor and returns the descriptor's number for the new image to
// [Adopt]. The Lock must stay reachable until the exec, because collecting
// it closes the descriptor.
func (l *Lock) Inheritable() (int, error) {
	var number int
	err := control(l.f, func(fd int) error {
		number = fd
		_, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0)
		return err
	})
	if err != nil {
		return 0, errx.Wrap("keep the lock open across exec", err)
	}
	return number, nil
}

// CloseOnExec undoes [Lock.Inheritable] for a lock that stays in this
// process because the exec did not happen: it sets close-on-exec on the
// lock's descriptor again, so no child that the process starts later
// inherits the lock.
func (l *Lock) CloseOnExec() error {
	err := control(l.f, func(fd int) error {
		_, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC)
		return err
	})
	return errx.Wrap("close the lock on exec", err)
}

// checkSocketMode verifies that path is a socket owned by the current user
// with exactly the owner-only mode.
func checkSocketMode(path string) error {
	perm, err := checkSocket(path)
	if err == nil && perm != socketMode {
		err = errx.Classify(errors.New(path+" has mode "+perm.String()+", not "+socketMode.String()), ErrSocketMode)
	}
	return err
}

// checkSocket verifies that path is a socket owned by the current user and
// returns its permission bits.
func checkSocket(path string) (fs.FileMode, error) {
	fi, st, err := lstat(path)
	if err != nil {
		return 0, err
	}
	switch {
	case fi.Mode()&fs.ModeSocket == 0:
		return 0, insecure(path, "is not a socket; remove it while no core runs")
	case int(st.Uid) != os.Geteuid():
		return 0, insecure(path, "is owned by another user")
	}
	return fi.Mode().Perm(), nil
}

// Probe performs a protocol handshake on the socket at path. It returns nil
// when a server answered, and an error when nothing usable did.
type Probe func(ctx context.Context, socket string) error

// Endpoint is a claimed runtime endpoint: the held lock and the listening
// socket.
type Endpoint struct {
	Layout
	lock     *Lock
	listener *Listener
}

// Listener returns the socket listener.
func (e *Endpoint) Listener() *Listener { return e.listener }

// Lock returns the held single-instance lock.
func (e *Endpoint) Lock() *Lock { return e.lock }

// Close closes the listener, which removes the socket, then releases the
// lock. The order matters: a new core may start as soon as the lock is free,
// and it must not find this core's socket.
func (e *Endpoint) Close() error {
	err := e.listener.Close()
	if errors.Is(err, net.ErrClosed) {
		// A server that stopped closed it already, which removed the
		// socket too.
		err = nil
	}
	return errors.Join(err, e.lock.Release())
}

// Claim prepares the runtime directory of l, takes the single-instance lock
// in the data directory ([Acquire]) and listens on the socket. An existing
// socket file is removed only when the lock was free and probe fails, that
// is when no process holds the lock and nothing answers the handshake; a
// socket that answers is left alone and reported as [ErrEndpointInUse]. A
// socket at the bind path ([BindName]) is removed under the same rule, when
// nothing accepts a connection on it. A held lock is reported as
// [ErrLocked] and nothing is touched. Claim never signals or kills any
// process.
func Claim(ctx context.Context, l Layout, probe Probe, clk clock.Clock) (*Endpoint, error) {
	if err := Prepare(l); err != nil {
		return nil, err
	}
	lock, err := Acquire(ctx, l.Lock, clk)
	if err != nil {
		return nil, err
	}
	return listen(ctx, l, probe, lock)
}

// ClaimHeld is [Claim] with a lock that this process holds already, such
// as one it adopted across a handoff ([Adopt]). It releases the lock when
// it fails.
func ClaimHeld(ctx context.Context, l Layout, probe Probe, lock *Lock) (*Endpoint, error) {
	if err := Prepare(l); err != nil {
		return nil, errors.Join(err, lock.Release())
	}
	return listen(ctx, l, probe, lock)
}

// listen clears a stale socket and listens on it while holding lock, and
// releases the lock when it fails.
func listen(ctx context.Context, l Layout, probe Probe, lock *Lock) (*Endpoint, error) {
	if err := clearStaleSocket(ctx, l.Socket, probe); err != nil {
		return nil, errors.Join(err, lock.Release())
	}
	if err := clearUnpublishedSocket(ctx, l.Dir); err != nil {
		return nil, errors.Join(err, lock.Release())
	}
	ln, err := Listen(ctx, l.Socket)
	if err != nil {
		return nil, errors.Join(err, lock.Release())
	}
	return &Endpoint{Layout: l, lock: lock, listener: ln}, nil
}

func clearStaleSocket(ctx context.Context, path string, probe Probe) error {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	// Refuse anything that is not our own socket before probing it.
	if _, err := checkSocket(path); err != nil {
		return err
	}
	if err := probe(ctx, path); err == nil {
		return errx.Classify(errors.New("the lock is free but a server answers on "+path), ErrEndpointInUse)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errx.Wrap("remove the stale socket", err)
	}
	return nil
}
