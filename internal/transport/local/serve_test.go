package local_test

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// chanListener hands out the connections and errors queued on it. Unlike a
// Unix socket it works inside a synctest bubble.
type chanListener struct {
	queue   chan accepted
	closed  chan struct{}
	once    sync.Once
	mu      sync.Mutex
	returns []time.Time
}

type accepted struct {
	conn net.Conn
	err  error
}

func newChanListener() *chanListener {
	return &chanListener{queue: make(chan accepted, 64), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	var a accepted
	select {
	case a = <-l.queue:
	case <-l.closed:
		a.err = net.ErrClosed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.returns = append(l.returns, clock.Real{}.Now())
	return a.conn, a.err
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (*chanListener) Addr() net.Addr { return &net.UnixAddr{Name: "chan", Net: "unix"} }

// fail queues an accept failure with errno, wrapped as the net package
// wraps it.
func (l *chanListener) fail(errno syscall.Errno) {
	l.queue <- accepted{err: &net.OpError{Op: "accept", Net: "unix", Err: os.NewSyscallError("accept", errno)}}
}

// dial queues the server end of a new in-memory connection and returns
// the client end.
func (l *chanListener) dial(c *qt.C) *peer {
	c.Helper()
	client, server := net.Pipe()
	c.Cleanup(func() { c.Check(client.Close(), qt.IsNil) })
	l.queue <- accepted{conn: server}
	return newPeer(c, client, bubbleLimit)
}

// gaps returns the time between consecutive returns of Accept.
func (l *chanListener) gaps() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []time.Duration
	for i := 1; i < len(l.returns); i++ {
		out = append(out, l.returns[i].Sub(l.returns[i-1]))
	}
	return out
}

// serveOn runs Serve on l until the test ends and returns its result.
func serveOn(c *qt.C, s *local.Server, l net.Listener) <-chan error {
	c.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Serve(c.Context(), l) }()
	c.Cleanup(func() {
		s.Drain()
		<-s.Drained()
	})
	return done
}

// anyPeer accepts every connection, which an in-memory one needs: it has
// no peer credentials.
func anyPeer(cfg *local.Config) { cfg.Peer = func(net.Conn) error { return nil } }

func TestServeRetriesAfterAShortage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		logs := &logRecorder{}
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.Logger = logs.logger()
		})
		l := newChanListener()
		for range 10 {
			l.fail(syscall.EMFILE)
		}
		first := l.dial(c)
		serveOn(c, s, l)
		first.hello()

		// A served connection resets the delay.
		for _, errno := range []syscall.Errno{syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED} {
			l.fail(errno)
		}
		l.dial(c).hello()

		ms := time.Millisecond
		gaps := l.gaps()
		doubling := []time.Duration{5 * ms, 10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 320 * ms, 640 * ms, time.Second, time.Second}
		c.Assert(gaps[:10], qt.DeepEquals, doubling)
		c.Assert(gaps[11:], qt.DeepEquals, []time.Duration{5 * ms, 10 * ms, 20 * ms, 40 * ms})
		retries := logs.find("accept a connection")
		c.Assert(retries, qt.HasLen, 14)
		c.Assert(retries[0].Attrs, qt.DeepEquals, map[string]string{
			"error": "accept unix: accept: too many open files", "retry_in": "5ms",
		})
	})
}

func TestServeDrainsDuringARetryPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		s := newServerWith(c, newFake(c), anyPeer)
		l := newChanListener()
		l.fail(syscall.EMFILE)
		clk := clock.Real{}
		start := clk.Now()
		done := serveOn(c, s, l)
		synctest.Wait()
		s.Drain()
		c.Assert(<-done, qt.IsNil)
		c.Assert(clk.Now().Sub(start), qt.Equals, time.Duration(0), qt.Commentf("the pause ends with the drain"))
	})
}

// TestServeTurnsAwayAConnectionOverTheCap fills the cap and checks that a
// further connection gets one retryable error and is closed, after the
// same peer check as a served one, and that a connection is served again
// once one ends.
func TestServeTurnsAwayAConnectionOverTheCap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		logs := &logRecorder{}
		var refuse atomic.Bool
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			cfg.Logger, cfg.MaxConnections = logs.logger(), 2
			cfg.Peer = func(net.Conn) error {
				if refuse.Load() {
					return errors.New("synthetic peer check failure")
				}
				return nil
			}
		})
		l := newChanListener()
		serveOn(c, s, l)
		first := l.dial(c)
		first.hello()
		l.dial(c).hello()

		// The turned-away client has not sent anything yet.
		third := l.dial(c)
		r := third.recv()
		c.Assert(string(r.ID), qt.Equals, "null")
		c.Assert(r.Error.Code, qt.Equals, ipc.RPCCommandFailed)
		c.Assert(r.Error.Message, qt.Equals, "the core is at its connection limit (2); retry later")
		c.Assert(r.Error.Data.Code, qt.Equals, ipc.CodeTemporarilyUnavailable)
		c.Assert(r.Error.Data.Retryable, qt.IsTrue)
		_, err := third.frames.Next()
		c.Assert(err, qt.IsNotNil, qt.Commentf("the server closes a connection it turns away"))
		c.Assert(logs.find("refuse a connection"), qt.DeepEquals, []logEntry{{
			Level: slog.LevelWarn, Msg: "refuse a connection",
			Attrs: map[string]string{"request_id": r.Error.Data.RequestID, "error": r.Error.Message},
		}})

		// A peer that fails the check is closed unanswered, at the cap too.
		refuse.Store(true)
		fourth := l.dial(c)
		_, err = fourth.frames.Next()
		c.Assert(err, qt.ErrorIs, io.EOF)
		c.Assert(logs.find("refuse a connection"), qt.HasLen, 2)
		refuse.Store(false)

		c.Assert(first.conn.Close(), qt.IsNil)
		// Let the server end the first session and free its slot.
		synctest.Wait()
		l.dial(c).hello()
	})
}

// TestServeDrainsPastATurnedAwayPeerThatDoesNotRead turns a connection
// away while its peer does not read the answer; an in-memory pipe has no
// buffer, so the answer blocks. The drain closes that connection too, and
// Serve returns at once.
func TestServeDrainsPastATurnedAwayPeerThatDoesNotRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		s := newServerWith(c, newFake(c), func(cfg *local.Config) {
			anyPeer(cfg)
			cfg.MaxConnections = 1
		})
		l := newChanListener()
		done := serveOn(c, s, l)
		l.dial(c).hello()
		l.dial(c)
		synctest.Wait()

		clk := clock.Real{}
		start := clk.Now()
		s.Drain()
		c.Assert(<-done, qt.IsNil)
		c.Assert(clk.Now().Sub(start), qt.Equals, time.Duration(0))
	})
}

func TestServeRefusesAConnectionWithoutCredentials(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		logs := &logRecorder{}
		s := newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Logger = logs.logger() })
		l := newChanListener()
		serveOn(c, s, l)

		// The default check needs the credentials of a Unix socket peer.
		// The server may close the pipe before the test sets a deadline on
		// it; ends accepts that. It logs the refusal before it closes.
		p := l.dial(c)
		c.Assert(p.ends(), qt.IsTrue, qt.Commentf("the server closes a connection it refuses"))
		c.Assert(logs.find("refuse a connection"), qt.DeepEquals, []logEntry{{
			Level: slog.LevelWarn, Msg: "refuse a connection",
			Attrs: map[string]string{"error": "the connection is not a Unix socket connection"},
		}})
	})
}
