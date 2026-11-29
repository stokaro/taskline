package local_test

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// layout returns the endpoint of a new store under a short directory.
func layout(c *qt.C) runtime.Layout {
	c.Helper()
	root, err := os.MkdirTemp("/tmp", "tlh")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(root), qt.IsNil) })
	root, err = filepath.EvalSymlinks(root)
	c.Assert(err, qt.IsNil)
	data := filepath.Join(root, "data")
	c.Assert(os.Mkdir(data, 0o700), qt.IsNil)
	l, err := runtime.Locate(filepath.Join(root, "rt"), data)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	return l
}

// handingOff puts l in the state of a core that hands off: the marker lies
// next to the socket and the lock is held, until the test ends.
func handingOff(c *qt.C, l runtime.Layout) {
	c.Helper()
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:next", PID: 4242, Time: clock.Real{}.Now().UTC()}), qt.IsNil)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })
}

// serveAt runs s on the socket of l and returns the result of Serve.
func serveAt(ctx context.Context, c *qt.C, s *local.Server, l runtime.Layout) <-chan error {
	c.Helper()
	ln, err := runtime.Listen(ctx, l.Socket)
	c.Assert(err, qt.IsNil)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	c.Cleanup(func() {
		s.Drain()
		within(c, s.Drained(), realLimit, "the server did not drain")
	})
	return done
}

// chmod changes the mode of path, to make the unsafe entries that clients
// must refuse.
func chmod(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

func dialer(ctx context.Context, socket string) (*local.Client, error) {
	return local.Dial(ctx, socket, ipc.ClientInfo{Name: "test"}, clock.Real{})
}

// connectNow runs Connect and fails the test unless it returns within
// realLimit.
func connectNow(c *qt.C, l runtime.Layout) (*local.Client, error) {
	c.Helper()
	start := clock.Real{}.Now()
	cl, err := local.Connect(bounded(c), l, clock.Real{}, dialer)
	c.Assert(clock.Real{}.Now().Sub(start) < realLimit, qt.IsTrue)
	if cl != nil {
		c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	}
	return cl, err
}

func TestConnectWithoutAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	_, err := connectNow(c, l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("no socket"))

	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:next", PID: 4242}), qt.IsNil)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(lock.Release(), qt.IsNil)
	_, err = connectNow(c, l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("a marker without a held lock is stale"))

	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	ln.SetUnlinkOnClose(false)
	c.Assert(ln.Close(), qt.IsNil)
	_, err = connectNow(c, l)
	c.Assert(err, qt.ErrorIs, local.ErrUnavailable, qt.Commentf("a socket nobody listens on"))
	c.Assert(os.Remove(l.Socket), qt.IsNil)

	serveAt(c.Context(), c, newServer(c, newFake(c)), l)
	cl, err := connectNow(c, l)
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
}

// drainingServer serves on the socket of l and drains with a request that
// runs until the returned function is called; that function returns once
// the server has stopped and removed the socket.
func drainingServer(c *qt.C, l runtime.Layout, buildID string) (finish func()) {
	c.Helper()
	fake := newFake(c)
	started, release := make(chan struct{}), make(chan struct{})
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		close(started)
		<-release
		return application.TaskPage{}, nil
	}
	s := newServerWith(c, fake, func(cfg *local.Config) { cfg.Server.BuildID = buildID })
	served := serveAt(c.Context(), c, s, l)
	busy, err := local.Dial(bounded(c), l.Socket, ipc.ClientInfo{Name: "busy"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(busy.Close(), qt.IsNil) })
	answered := make(chan error, 1)
	go func() {
		// The answer may go to a connection that the test closed.
		answered <- busy.Call(context.Background(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil)
	}()
	reach(c, started, "the request did not start")
	s.Drain()
	return func() {
		close(release)
		timer := clock.Real{}.NewTimer(realLimit)
		defer timer.Stop()
		select {
		case err := <-served:
			c.Assert(err, qt.IsNil)
		case <-timer.C():
			c.Fatal("the draining server did not stop")
		}
	}
}

func TestConnectReturnsADrainingCoreWithoutAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	finish := drainingServer(c, l, "sha256:old")
	defer finish()
	cl, err := connectNow(c, l)
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateDraining, qt.Commentf("a core that stops is not waited for"))
}

func TestConnectWaitsForTheSocketDuringAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	handingOff(c, l)
	done := make(chan struct{})
	var (
		cl  *local.Client
		err error
	)
	go func() {
		defer close(done)
		cl, err = local.Connect(c.Context(), l, clock.Real{}, dialer)
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case <-done:
		c.Fatalf("Connect returned while the core hands off: %v", err)
	default:
	}
	serveAt(c.Context(), c, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Server.BuildID = "sha256:next" }), l)
	within(c, done, realLimit, "Connect did not find the new image")
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, "sha256:next")
	c.Assert(cl.Close(), qt.IsNil)
}

func TestConnectWaitsPastTheDrainingCoreDuringAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	finish := drainingServer(c, l, "sha256:old")
	handingOff(c, l)
	done := make(chan struct{})
	var (
		cl  *local.Client
		err error
	)
	go func() {
		defer close(done)
		cl, err = local.Connect(c.Context(), l, clock.Real{}, dialer)
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case <-done:
		c.Fatalf("Connect returned the draining core: %v", err)
	default:
	}
	finish()
	serveAt(c.Context(), c, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Server.BuildID = "sha256:next" }), l)
	within(c, done, realLimit, "Connect did not find the new image")
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, "sha256:next")
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
	c.Assert(cl.Close(), qt.IsNil)
}

func TestConnectGivesUpOnAHandoffAfterThirtySeconds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		marker func(c *qt.C, l runtime.Layout)
		msg    string
	}{{
		name: "readable marker",
		marker: func(c *qt.C, l runtime.Layout) {
			c.Assert(runtime.WriteMarker(l, runtime.Marker{PID: 4242, Time: clock.Real{}.Now().Add(-11 * time.Second)}), qt.IsNil)
		},
		msg: `the core \(PID 4242\) began replacing itself with the binary at its launch path 41s ago and did not accept ` +
			`a session within 30s; it may be migrating the store, which can take longer: see its log and try again later`,
	}, {
		name:   "marker without a time",
		marker: func(c *qt.C, l runtime.Layout) { c.Assert(runtime.WriteMarker(l, runtime.Marker{PID: 4242}), qt.IsNil) },
		msg:    `the core \(PID 4242\) began replacing itself with the binary at its launch path and did not accept .*`,
	}, {
		name:   "unreadable marker",
		marker: func(c *qt.C, l runtime.Layout) { c.Assert(os.WriteFile(l.Marker, []byte("?"), 0o600), qt.IsNil) },
		msg:    `the core began replacing itself with the binary at its launch path and did not accept .*`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := qt.New(t)
				l := layout(c)
				handingOff(c, l)
				tc.marker(c, l)

				start := clock.Real{}.Now()
				_, err := local.Connect(t.Context(), l, clock.Real{}, dialer)
				c.Assert(err, qt.ErrorIs, local.ErrHandoffTimeout)
				c.Assert(err, qt.ErrorMatches, tc.msg)
				elapsed := clock.Real{}.Now().Sub(start)
				c.Assert(elapsed >= local.HandoffWait && elapsed < local.HandoffWait+100*time.Millisecond, qt.IsTrue,
					qt.Commentf("waited %v", elapsed))
			})
		})
	}
}

func TestConnectStopsWaitingWithTheContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := layout(c)
		handingOff(c, l)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := local.Connect(ctx, l, clock.Real{}, dialer)
		c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
		c.Assert(err, qt.ErrorMatches, "wait for the core to come back from its handoff: .*")
	})
}

func TestConnectFailsAtOnceOnAnInsecureEndpoint(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	handingOff(c, l)
	chmod(c, l.Dir, 0o755)
	_, err := connectNow(c, l)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
}

func TestConnectReportsAnUnusableLockFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	c.Assert(runtime.WriteMarker(l, runtime.Marker{PID: 4242}), qt.IsNil)
	c.Assert(os.Mkdir(l.Lock, 0o700), qt.IsNil)
	_, err := connectNow(c, l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure, qt.Commentf("the probe failure joins the first"))
}

func TestConnectWaitsForTheSocketModeDuringAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	// The socket has the default mode, as for the instant between bind
	// and chmod in a starting core of an earlier build.
	var lc net.ListenConfig
	ln, err := lc.Listen(c.Context(), "unix", l.Socket)
	c.Assert(err, qt.IsNil)
	chmod(c, l.Socket, 0o755)
	_, err = connectNow(c, l)
	c.Assert(err, qt.ErrorIs, runtime.ErrSocketMode, qt.Commentf("without a handoff the mode fails at once"))

	handingOff(c, l)
	done := make(chan struct{})
	var cl *local.Client
	go func() {
		defer close(done)
		cl, err = local.Connect(c.Context(), l, clock.Real{}, dialer)
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case <-done:
		c.Fatalf("Connect returned before the socket was restricted: %v", err)
	default:
	}
	chmod(c, l.Socket, 0o600)
	s := newServer(c, newFake(c))
	served := make(chan error, 1)
	go func() { served <- s.Serve(c.Context(), ln) }()
	c.Cleanup(func() {
		s.Drain()
		within(c, s.Drained(), realLimit, "the server did not drain")
	})
	within(c, done, realLimit, "Connect did not find the restricted socket")
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Close(), qt.IsNil)
	s.Drain()
	c.Assert(<-served, qt.IsNil)
}

// startingCore listens on the socket of l and answers as a core that opens
// its store, until the returned function is called; that function then
// serves s on the same socket.
func startingCore(c *qt.C, l runtime.Layout, s *local.Server) (serve func()) {
	c.Helper()
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	starting := local.AnswerStarting(c.Context(), ln, local.StartingConfig{Clock: clock.Real{}})
	return func() {
		c.Assert(starting.Stop(), qt.IsNil)
		served := make(chan error, 1)
		go func() { served <- s.Serve(c.Context(), ln) }()
		c.Cleanup(func() {
			s.Drain()
			within(c, s.Drained(), realLimit, "the server did not drain")
			c.Check(<-served, qt.IsNil)
		})
	}
}

// holdLock holds the lock of l until the test ends, as a core does, and
// returns the function that lets it go earlier.
func holdLock(c *qt.C, l runtime.Layout) (release func()) {
	c.Helper()
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil)
	var once sync.Once
	release = func() { once.Do(func() { c.Check(lock.Release(), qt.IsNil) }) }
	c.Cleanup(release)
	return release
}

// startingAnswer is the error of a dial that a starting core answered.
func startingAnswer() error {
	return &local.CallError{Method: ipc.MethodHello, Err: ipc.Error{
		Code: ipc.RPCCommandFailed, Message: local.StartingMessage,
		Data: &ipc.ErrorData{Code: ipc.CodeTemporarilyUnavailable, Retryable: true},
	}}
}

// TestConnectReturnsAStartingCoreWithoutAHandoff: a core that answers
// temporarily_unavailable but holds no lock is not coming back, so the
// first answer stands.
func TestConnectReturnsAStartingCoreWithoutAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	startingCore(c, l, newServer(c, newFake(c)))
	_, err := connectNow(c, l)
	ce, ok := errors.AsType[*local.CallError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeTemporarilyUnavailable)
	c.Assert(ce.Err.Data.Retryable, qt.IsTrue)
	c.Assert(ce.Err.Message, qt.Equals, local.StartingMessage)
}

// TestConnectWaitsForACoreThatStarts: in an ordinary start there is no
// marker, but the core holds the lock while it opens its store, so a
// client run right after the core started waits until it serves.
func TestConnectWaitsForACoreThatStarts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	holdLock(c, l)
	serve := startingCore(c, l, newServer(c, newFake(c)))
	done := make(chan struct{})
	var (
		cl  *local.Client
		err error
	)
	go func() {
		defer close(done)
		cl, err = local.Connect(c.Context(), l, clock.Real{}, dialer)
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case <-done:
		c.Fatalf("Connect returned while the core opens its store: %v", err)
	default:
	}
	serve()
	within(c, done, realLimit, "Connect did not find the core")
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
	c.Assert(cl.Close(), qt.IsNil)
}

// TestConnectWaitsOnlyForATemporarilyUnavailableCore: with the lock held
// and no marker, another failure is the answer at once, and a core that
// lets go of the lock while it starts gets one more attempt.
func TestConnectWaitsOnlyForATemporarilyUnavailableCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	release := holdLock(c, l)
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })
	attempts := 0
	_, err = local.Connect(bounded(c), l, clock.Real{}, func(context.Context, string) (*local.Client, error) {
		attempts++
		return nil, errors.New("connection refused")
	})
	c.Assert(err, qt.ErrorMatches, "connection refused")
	c.Assert(attempts, qt.Equals, 1)

	attempts = 0
	_, err = local.Connect(bounded(c), l, clock.Real{}, func(context.Context, string) (*local.Client, error) {
		attempts++
		if attempts == 2 {
			release()
		}
		return nil, startingAnswer()
	})
	c.Assert(err, qt.ErrorMatches, "hello: "+regexp.QuoteMeta(local.StartingMessage))
	c.Assert(errors.Is(err, local.ErrStartTimeout), qt.IsFalse)
	c.Assert(attempts, qt.Equals, 3, qt.Commentf("waits, then tries once more after the lock is free"))
}

// TestConnectGivesUpOnAStartingCoreAfterThirtySeconds: a core that holds
// the lock and answers temporarily_unavailable for HandoffWait makes
// Connect fail with its last answer.
func TestConnectGivesUpOnAStartingCoreAfterThirtySeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		l := layout(c)
		holdLock(c, l)
		ln, err := runtime.Listen(c.Context(), l.Socket)
		c.Assert(err, qt.IsNil)
		c.Cleanup(func() { c.Check(ln.Close(), qt.IsNil) })

		start := clock.Real{}.Now()
		_, err = local.Connect(t.Context(), l, clock.Real{}, func(context.Context, string) (*local.Client, error) {
			return nil, startingAnswer()
		})
		c.Assert(err, qt.ErrorIs, local.ErrStartTimeout)
		c.Assert(err, qt.ErrorMatches, `the core holds the lock but did not accept a session within 30s: hello: `+
			`the core is starting: .*`)
		ce, ok := errors.AsType[*local.CallError](err)
		c.Assert(ok && ce.Err.Data.Retryable, qt.IsTrue)
		elapsed := clock.Real{}.Now().Sub(start)
		c.Assert(elapsed >= local.HandoffWait && elapsed < local.HandoffWait+100*time.Millisecond, qt.IsTrue,
			qt.Commentf("waited %v", elapsed))
	})
}

func TestConnectWaitsForAStartingCoreDuringAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	handingOff(c, l)
	serve := startingCore(c, l, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Server.BuildID = "sha256:next" }))
	done := make(chan struct{})
	var (
		cl  *local.Client
		err error
	)
	go func() {
		defer close(done)
		cl, err = local.Connect(c.Context(), l, clock.Real{}, dialer)
	}()
	c.Assert(clock.Sleep(c.Context(), clock.Real{}, 200*time.Millisecond), qt.IsNil)
	select {
	case <-done:
		c.Fatalf("Connect returned while the new image opens the store: %v", err)
	default:
	}
	serve()
	within(c, done, realLimit, "Connect did not find the new image")
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, "sha256:next")
	c.Assert(cl.Close(), qt.IsNil)
}

// TestConnectTriesOnceMoreWhenTheMarkerGoes: an attempt fails while the
// new image is not serving, and the new image removes the marker before
// Connect looks for it. The next attempt reaches the new image.
func TestConnectTriesOnceMoreWhenTheMarkerGoes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	l := layout(c)
	serveAt(c.Context(), c, newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.Server.BuildID = "sha256:next" }), l)
	handingOff(c, l)
	attempts := 0
	cl, err := local.Connect(bounded(c), l, clock.Real{}, func(ctx context.Context, socket string) (*local.Client, error) {
		attempts++
		switch attempts {
		case 1:
			return nil, errors.New("connection refused")
		case 2:
			c.Assert(runtime.RemoveMarker(l), qt.IsNil)
			return nil, errors.New("connection refused")
		}
		return dialer(ctx, socket)
	})
	c.Assert(err, qt.IsNil)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, "sha256:next")
	c.Assert(cl.Close(), qt.IsNil)
	c.Assert(attempts, qt.Equals, 3)

	attempts = 0
	_, err = local.Connect(bounded(c), l, clock.Real{}, func(context.Context, string) (*local.Client, error) {
		attempts++
		return nil, errors.New("connection refused")
	})
	c.Assert(err, qt.ErrorMatches, "connection refused")
	c.Assert(attempts, qt.Equals, 1, qt.Commentf("without a handoff the first attempt is the answer"))
}
