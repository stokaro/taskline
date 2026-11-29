package hangup_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/hangup"
	"github.com/stokaro/taskline/internal/testlimit"
)

// limit bounds every wait for Wait to return.
var limit = 2 * time.Second * testlimit.Scale

// stream is a writing end and the reading end of its peer. Its hangup
// field says whether the system reports that the reading end closed.
type stream struct {
	name   string
	open   func(c *qt.C) (w, r *os.File)
	hangup bool
}

var streams = []stream{
	{name: "pipe", hangup: true, open: func(c *qt.C) (w, r *os.File) {
		c.Helper()
		r, w, err := os.Pipe()
		c.Assert(err, qt.IsNil)
		return w, r
	}},
	{name: "socket", hangup: true, open: socket},
	// macOS reports nothing for a named pipe whose reader closed: kqueue
	// keeps its write filter writable without EV_EOF, poll sets POLLOUT
	// alone, and only a write fails, with EPIPE.
	{name: "named pipe", hangup: runtime.GOOS != "darwin", open: func(c *qt.C) (w, r *os.File) {
		c.Helper()
		path := filepath.Join(c.TempDir(), "fifo")
		c.Assert(unix.Mkfifo(path, 0o600), qt.IsNil)
		// The reader opens first without blocking, so the writer's open
		// finds it and does not block either.
		rfd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		c.Assert(err, qt.IsNil)
		wfd, err := unix.Open(path, unix.O_WRONLY|unix.O_CLOEXEC, 0)
		c.Assert(err, qt.IsNil)
		return os.NewFile(uintptr(wfd), path), os.NewFile(uintptr(rfd), path)
	}},
}

// socket returns the two ends of a Unix stream socket pair.
func socket(c *qt.C) (w, r *os.File) {
	c.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	c.Assert(err, qt.IsNil)
	return os.NewFile(uintptr(fds[0]), "socket"), os.NewFile(uintptr(fds[1]), "peer")
}

// shutdown shuts one direction of the socket f. On macOS, shutting a
// direction that the peer has shut already answers ENOTCONN and leaves it
// shut.
func shutdown(c *qt.C, f *os.File, how int) {
	c.Helper()
	if err := unix.Shutdown(int(f.Fd()), how); !errors.Is(err, unix.ENOTCONN) {
		c.Assert(err, qt.IsNil)
	}
}

// waitLater runs Wait on its own goroutine, once that goroutine runs. The
// returned function waits for its result, at most limit.
func waitLater(ctx context.Context, c *qt.C, f *os.File) (result func() error) {
	c.Helper()
	done := make(chan error, 1)
	running := make(chan struct{})
	go func() {
		close(running)
		done <- hangup.Wait(ctx, f)
	}()
	<-running
	return func() error {
		c.Helper()
		timer := clock.Real{}.NewTimer(limit)
		defer timer.Stop()
		select {
		case err := <-done:
			return err
		case <-timer.C():
			c.Fatalf("Wait did not return within %v", limit)
			return nil
		}
	}
}

func TestWaitReturnsOnceTheLastReaderCloses(t *testing.T) {
	t.Parallel()
	for _, s := range streams {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if !s.hangup {
				t.Skip("this system does not report the hangup of a " + s.name)
			}
			c := qt.New(t)

			c.Run("closed before", func(c *qt.C) {
				w, r := s.open(c)
				c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
				c.Assert(r.Close(), qt.IsNil)
				c.Assert(waitLater(c.Context(), c, w)(), qt.IsNil)
			})

			c.Run("closed, and the context ended too", func(c *qt.C) {
				w, r := s.open(c)
				c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
				c.Assert(r.Close(), qt.IsNil)
				ctx, cancel := context.WithCancel(c.Context())
				cancel()
				c.Assert(waitLater(ctx, c, w)(), qt.IsNil, qt.Commentf("the hangup wins"))
			})

			c.Run("closed while it waits, with data left unread", func(c *qt.C) {
				w, r := s.open(c)
				c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
				_, err := w.WriteString(`{"jsonrpc":"2.0","id":1,"result":{}}` + "\n")
				c.Assert(err, qt.IsNil)
				result := waitLater(c.Context(), c, w)
				c.Assert(r.Close(), qt.IsNil)
				c.Assert(result(), qt.IsNil)
			})

			c.Run("a copy of the reading end outlives the reader", func(c *qt.C) {
				w, r := s.open(c)
				c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
				fd, err := unix.Dup(int(r.Fd()))
				c.Assert(err, qt.IsNil)
				held := os.NewFile(uintptr(fd), "held")
				c.Assert(r.Close(), qt.IsNil)

				// The copy still reads, so only the context ends the wait.
				errStop := errors.New("stop")
				ctx, cancel := context.WithCancelCause(c.Context())
				result := waitLater(ctx, c, w)
				cancel(errStop)
				c.Assert(result(), qt.ErrorIs, errStop)

				result = waitLater(c.Context(), c, w)
				c.Assert(held.Close(), qt.IsNil)
				c.Assert(result(), qt.IsNil)
			})
		})
	}
}

// TestWaitIgnoresAHalfClosedSocket shuts one direction of a socket whose
// peer still reads: the peer's writing side, this end's reading side, or
// both, as Bun before 1.3.10 did to the standard streams of its children.
// None is a hangup, before the wait or while it waits, and the stream
// still carries what this end writes; the peer's close is a hangup. Each
// wait ends with a context that has ended, since a hangup would win.
func TestWaitIgnoresAHalfClosedSocket(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		shut func(c *qt.C, w, r *os.File)
	}{
		{"the peer shut its writing side", func(c *qt.C, _, r *os.File) { shutdown(c, r, unix.SHUT_WR) }},
		{"this end's reading side is shut", func(c *qt.C, w, _ *os.File) { shutdown(c, w, unix.SHUT_RD) }},
		{"both, as Bun before 1.3.10", func(c *qt.C, w, r *os.File) {
			shutdown(c, w, unix.SHUT_RD)
			shutdown(c, r, unix.SHUT_WR)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			errStop := errors.New("stop")

			c.Run("before the wait", func(c *qt.C) {
				w, r := socket(c)
				c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
				tc.shut(c, w, r)
				ctx, cancel := context.WithCancelCause(c.Context())
				cancel(errStop)
				c.Assert(waitLater(ctx, c, w)(), qt.ErrorIs, errStop)

				_, err := w.WriteString("answer\n")
				c.Assert(err, qt.IsNil)
				got := make([]byte, len("answer\n"))
				_, err = io.ReadFull(r, got)
				c.Assert(err, qt.IsNil)
				c.Assert(string(got), qt.Equals, "answer\n")
				c.Assert(r.Close(), qt.IsNil)
				c.Assert(waitLater(c.Context(), c, w)(), qt.IsNil)
			})

			c.Run("while it waits", func(c *qt.C) {
				w, r := socket(c)
				c.Cleanup(func() {
					c.Check(w.Close(), qt.IsNil)
					c.Check(r.Close(), qt.IsNil)
				})
				ctx, cancel := context.WithCancelCause(c.Context())
				result := waitLater(ctx, c, w)
				tc.shut(c, w, r)
				cancel(errStop)
				c.Assert(result(), qt.ErrorIs, errStop)
			})
		})
	}
}

// TestWaitSeesTheCloseAfterDataArrives sends data to the watched socket, as
// the peer of a socket that carries both standard streams does (socat
// EXEC, sshd, inetd), and then closes the peer: the close is a hangup
// whether the last data is still unread or was read. Requests and answers
// go back and forth first, so that data also arrives while Wait blocks;
// poll on macOS no longer reports the close after that.
func TestWaitSeesTheCloseAfterDataArrives(t *testing.T) {
	t.Parallel()
	const (
		request = `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
		answer  = `{"jsonrpc":"2.0","id":1,"result":{}}` + "\n"
		rounds  = 100
	)
	// exchange sends what from writes and reads it on to.
	exchange := func(c *qt.C, from, to *os.File, what string) {
		c.Helper()
		_, err := from.WriteString(what)
		c.Assert(err, qt.IsNil)
		got := make([]byte, len(what))
		_, err = io.ReadFull(to, got)
		c.Assert(err, qt.IsNil)
		c.Assert(string(got), qt.Equals, what)
	}
	for _, read := range []bool{false, true} {
		t.Run(map[bool]string{false: "the last request unread", true: "every request read"}[read], func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			w, r := socket(c)
			c.Cleanup(func() { c.Check(w.Close(), qt.IsNil) })
			_, err := r.WriteString(request)
			c.Assert(err, qt.IsNil)
			result := waitLater(c.Context(), c, w)
			got := make([]byte, len(request))
			_, err = io.ReadFull(w, got)
			c.Assert(err, qt.IsNil)
			for range rounds {
				exchange(c, w, r, answer)
				exchange(c, r, w, request)
			}
			if read {
				exchange(c, r, w, request)
			} else {
				_, err = r.WriteString(request)
				c.Assert(err, qt.IsNil)
			}
			c.Assert(r.Close(), qt.IsNil)
			c.Assert(result(), qt.IsNil)
		})
	}
}

func TestWaitEndsWithTheContext(t *testing.T) {
	t.Parallel()
	for _, s := range streams {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			w, r := s.open(c)
			c.Cleanup(func() {
				c.Check(w.Close(), qt.IsNil)
				c.Check(r.Close(), qt.IsNil)
			})
			errStop := errors.New("stop")

			ctx, cancel := context.WithCancelCause(c.Context())
			result := waitLater(ctx, c, w)
			cancel(errStop)
			c.Assert(result(), qt.ErrorIs, errStop)

			// A context that ended before the call ends it at once.
			c.Assert(waitLater(ctx, c, w)(), qt.ErrorIs, errStop)
		})
	}
}

func TestWaitRefusesAFileWhoseHangupItCannotSee(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	file, err := os.Create(filepath.Join(c.TempDir(), "out"))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(file.Close(), qt.IsNil) })
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(null.Close(), qt.IsNil) })
	closed, err := os.Create(filepath.Join(c.TempDir(), "closed"))
	c.Assert(err, qt.IsNil)
	c.Assert(closed.Close(), qt.IsNil)

	for _, f := range []*os.File{file, null} {
		got := waitLater(c.Context(), c, f)()
		c.Assert(got, qt.ErrorIs, hangup.ErrUnsupported, qt.Commentf("%s", f.Name()))
		c.Assert(got, qt.ErrorMatches, "watch "+regexp.QuoteMeta(f.Name())+" for a hangup: it is neither a pipe nor a socket")
	}
	err = waitLater(c.Context(), c, closed)()
	c.Assert(err, qt.ErrorMatches, "watch .*closed for a hangup: .*")
	c.Assert(err, qt.Not(qt.ErrorIs), hangup.ErrUnsupported)
}

// TestWaitLeavesNoDescriptorAndTheModeAsTheyWere runs alone, since it
// counts the descriptors of the process.
func TestWaitLeavesNoDescriptorAndTheModeAsTheyWere(t *testing.T) {
	c := qt.New(t)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(null.Close(), qt.IsNil) })
	for _, s := range streams {
		w, r := s.open(c)
		before := openFiles(c)
		nonblock := nonblocking(c, w)

		ctx, cancel := context.WithCancel(c.Context())
		cancel()
		c.Assert(waitLater(ctx, c, w)(), qt.ErrorIs, context.Canceled)
		c.Assert(waitLater(c.Context(), c, null)(), qt.ErrorIs, hangup.ErrUnsupported)
		c.Assert(r.Close(), qt.IsNil)
		if s.hangup {
			c.Assert(waitLater(c.Context(), c, w)(), qt.IsNil)
		}

		c.Assert(openFiles(c), qt.Equals, before-1, qt.Commentf("%s: only the closed reader is gone", s.name))
		c.Assert(nonblocking(c, w), qt.Equals, nonblock, qt.Commentf("%s", s.name))
		c.Assert(w.Close(), qt.IsNil)
	}
}

// TestWaitDoesNotSpin leaves Wait idle for 300 ms on each stream and
// checks that the process spent at most 30 ms of CPU time meanwhile: a
// wait that polls instead of blocking spends all of it. It runs alone,
// since it measures the whole process.
func TestWaitDoesNotSpin(t *testing.T) {
	c := qt.New(t)
	const idle, most = 300 * time.Millisecond, 30 * time.Millisecond
	errStop := errors.New("stop")
	for _, s := range streams {
		w, r := s.open(c)
		before := cpuTime(c)
		ctx, cancel := context.WithCancelCause(c.Context())
		result := waitLater(ctx, c, w)
		timer := clock.Real{}.NewTimer(idle)
		<-timer.C()
		cancel(errStop)
		c.Assert(result(), qt.ErrorIs, errStop)
		used := cpuTime(c) - before
		c.Assert(used <= most, qt.IsTrue, qt.Commentf("%s: %v of CPU time while idle for %v", s.name, used, idle))
		c.Assert(r.Close(), qt.IsNil)
		c.Assert(w.Close(), qt.IsNil)
	}
}

// cpuTime returns the user and system CPU time of the process.
func cpuTime(c *qt.C) time.Duration {
	c.Helper()
	var ru unix.Rusage
	c.Assert(unix.Getrusage(unix.RUSAGE_SELF, &ru), qt.IsNil)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// openFiles counts the open descriptors of the process.
func openFiles(c *qt.C) int {
	c.Helper()
	entries, err := os.ReadDir("/dev/fd")
	c.Assert(err, qt.IsNil)
	return len(entries)
}

func nonblocking(c *qt.C, f *os.File) bool {
	c.Helper()
	rc, err := f.SyscallConn()
	c.Assert(err, qt.IsNil)
	var flags int
	var flagErr error
	c.Assert(rc.Control(func(fd uintptr) { flags, flagErr = unix.FcntlInt(fd, unix.F_GETFL, 0) }), qt.IsNil)
	c.Assert(flagErr, qt.IsNil)
	return flags&unix.O_NONBLOCK != 0
}
