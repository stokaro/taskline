// Package hangup tells a process that the last reader of a pipe or socket
// it writes to has closed its end, without writing to it.
//
// A process that only answers requests learns that its reader is gone
// from a write that fails with EPIPE. A write made while another process
// still holds a copy of the reading end succeeds into the buffer, and then
// no write may follow: a stdio server whose client stopped reading, but
// keeps the server's standard input open, would wait for a request
// forever. A child that another thread forks holds such a copy of every
// descriptor until it execs, which on macOS can take seconds while the
// system scans the new binary.
//
// Each system reports the hangup on the writing end its own way. Measured
// on macOS 27 and Linux 6, for pipes, named pipes and Unix stream sockets,
// which libuv and Bun give a child as its standard streams:
//
//   - Linux: poll(2) sets POLLERR for a pipe without readers, and POLLERR
//     and POLLHUP for a socket whose peer closed, whatever events were
//     asked for. A socket that is only half closed, because the peer shut
//     its writing side or this end's reading side was shut, sets neither,
//     and data that arrives does not wake a poll for POLLHUP alone.
//   - macOS: poll(2) cannot be used. Asked for POLLHUP alone, it reports a
//     hangup when a socket's receiving side is shut, which Bun before
//     1.3.10 did to the standard streams of every child while their reader
//     still read, and once data arrives on the socket while it waits, it
//     no longer reports the close. kqueue(2) reports the end of the sending
//     side instead: EV_EOF on the write filter, set when the last reader
//     closes a pipe or the peer of a socket, and not by a half close or by
//     data that arrives. A named pipe whose reader closed shows in neither:
//     kqueue keeps its write filter writable without EV_EOF, poll sets
//     POLLOUT alone, and only a write fails, with EPIPE.
package hangup

import (
	"context"
	"errors"
	"os"

	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"
)

// ErrUnsupported classifies a [Wait] on a file whose hangup cannot be seen:
// it is neither a pipe nor a socket, such as a terminal, /dev/null or a
// regular file.
var ErrUnsupported = errx.NewSentinel("a hangup cannot be seen on this file")

// Wait blocks until no process holds the reading end of f, the writing end
// of a pipe or a socket, and returns nil. Data that f's readers left
// unread does not matter, and neither does data that arrives on a socket.
// A reader that keeps its end open but no longer reads is not a hangup,
// and neither is a socket whose peer shut only its writing side. Once ctx
// ends first, Wait returns the cause of ctx; when both have happened, the
// hangup wins. It returns an error classified [ErrUnsupported] at once
// when f is neither a pipe nor a socket. On macOS it does not see the
// hangup of a named pipe, which waits until ctx ends.
//
// Wait watches a duplicate of f's descriptor, so f can be written
// meanwhile, and it does not change f's blocking mode.
func Wait(ctx context.Context, f *os.File) (err error) {
	what := "watch " + f.Name() + " for a hangup"
	fd, err := watched(f)
	if err != nil {
		return errx.Wrap(what, err)
	}
	wakeR, wakeW, err := os.Pipe()
	if err != nil {
		return errx.Wrap(what, errors.Join(err, unix.Close(fd)))
	}
	// Closing the writing end of the wake pipe makes its reading end
	// readable, which ends the wait.
	woken := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { woken <- wakeW.Close() })
	defer func() {
		var closeW error
		if stop() {
			closeW = wakeW.Close()
		} else {
			closeW = <-woken
		}
		if cerr := errors.Join(closeW, wakeR.Close(), unix.Close(fd)); cerr != nil {
			err = errors.Join(err, errx.Wrap(what, cerr))
		}
	}()
	// Fd puts wakeR into blocking mode, which does not matter, since it is
	// only watched; it stays open until the deferred Close.
	hup, err := await(fd, int(wakeR.Fd()))
	if err != nil {
		return errx.Wrap(what, err)
	}
	if hup {
		return nil
	}
	return context.Cause(ctx)
}

// watched returns a duplicate of f's descriptor, with close-on-exec, once
// it checked that f is a pipe or a socket.
func watched(f *os.File) (int, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var (
		fd     int
		dupErr error
	)
	if err := rc.Control(func(raw uintptr) {
		fd, dupErr = unix.FcntlInt(raw, unix.F_DUPFD_CLOEXEC, 0)
	}); err != nil {
		return 0, err
	}
	if dupErr != nil {
		return 0, dupErr
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, errors.Join(err, unix.Close(fd))
	}
	if kind := st.Mode & unix.S_IFMT; kind != unix.S_IFIFO && kind != unix.S_IFSOCK {
		return 0, errors.Join(errx.Classify(errors.New("it is neither a pipe nor a socket"), ErrUnsupported), unix.Close(fd))
	}
	return fd, nil
}
