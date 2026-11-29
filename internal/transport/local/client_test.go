package local_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// socketPath returns a path short enough for sun_path; the default temp
// directory on macOS is too long.
func socketPath(c *qt.C) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tl")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	return filepath.Join(dir, "s")
}

// serve runs s on a Unix socket until the test ends and returns the
// socket path and the result of Serve.
func serve(ctx context.Context, c *qt.C, s *local.Server) (string, <-chan error) {
	c.Helper()
	path := socketPath(c)
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "unix", path)
	c.Assert(err, qt.IsNil)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	c.Cleanup(func() {
		s.Drain()
		within(c, s.Drained(), realLimit, "the server did not drain")
	})
	return path, done
}

func dial(c *qt.C, path string) *local.Client {
	c.Helper()
	cl, err := local.Dial(bounded(c), path, ipc.ClientInfo{Name: "test", BuildID: "sha256:client"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	return cl
}

func TestClientAndServerOverASocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	listed := task(c, 1, "")
	fake.list = func(context.Context, application.ListTasks) (application.TaskPage, error) {
		return application.TaskPage{Tasks: []application.TaskEntity{{Task: listed}}}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path, done := serve(ctx, c, newServer(c, fake))

	cl := dial(c, path)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, "sha256:synthetic")
	var page ipc.ListTasksResult
	c.Assert(cl.Call(t.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.DeepEquals, []ipc.TaskSummary{ipc.SummaryOf(application.TaskEntity{Task: listed})})
	c.Assert(cl.Call(t.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil), qt.IsNil)

	err := cl.Call(t.Context(), ipc.MethodTasksComplete, ipc.CompleteTaskParams{WorkspaceID: "bad"}, nil)
	var ce *local.CallError
	c.Assert(errors.As(err, &ce), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(ce.Method, qt.Equals, ipc.MethodTasksComplete)
	c.Assert(err, qt.ErrorMatches, `(?s)tasks.complete: workspace_id: .*`)

	// Canceling the serve context drains the server, which then closes
	// its listener and connections and returns.
	cancel()
	c.Assert(<-done, qt.IsNil)
	c.Assert(cl.Call(t.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil), qt.IsNotNil)
	_, err = local.Dial(bounded(c), path, ipc.ClientInfo{Name: "late"}, clock.Real{})
	c.Assert(err, qt.ErrorIs, local.ErrUnavailable)
}

func TestDialFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := local.Dial(bounded(c), socketPath(c), ipc.ClientInfo{Name: "x"}, clock.Real{})
	c.Assert(err, qt.ErrorIs, local.ErrUnavailable, qt.Commentf("no socket file"))

	// A socket file that nobody listens on refuses connections.
	path := socketPath(c)
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", path)
	c.Assert(err, qt.IsNil)
	ul, ok := l.(*net.UnixListener)
	c.Assert(ok, qt.IsTrue)
	ul.SetUnlinkOnClose(false)
	c.Assert(l.Close(), qt.IsNil)
	_, err = local.Dial(bounded(c), path, ipc.ClientInfo{Name: "x"}, clock.Real{})
	c.Assert(err, qt.ErrorIs, local.ErrUnavailable, qt.Commentf("stale socket file"))

	// A server that refuses hello fails the dial.
	path, _ = serve(t.Context(), c, newServer(c, newFake(c)))
	_, err = local.Dial(bounded(c), path, ipc.ClientInfo{}, clock.Real{})
	var ce *local.CallError
	c.Assert(errors.As(err, &ce), qt.IsTrue)
	c.Assert(ce.Code(), qt.Equals, ipc.CodeValidationFailed)
}

func TestServeRefusesAPeerOfAnotherUser(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	logs := &logRecorder{}
	other := os.Geteuid() + 1
	s := newServerWith(c, newFake(c), func(cfg *local.Config) {
		cfg.Logger = logs.logger()
		cfg.Peer = func(conn net.Conn) error { return runtime.CheckPeer(conn, other) }
	})
	path, _ := serve(t.Context(), c, s)

	ctx := bounded(c)
	_, err := local.Dial(ctx, path, ipc.ClientInfo{Name: "x"}, clock.Real{})
	c.Assert(err, qt.ErrorMatches, "hello: .*", qt.Commentf("the server closes the connection unanswered"))
	c.Assert(ctx.Err(), qt.IsNil)
	refused := logs.find("refuse a connection")
	c.Assert(refused, qt.HasLen, 1)
	c.Assert(refused[0].Attrs["error"], qt.Matches, "the peer runs as user [0-9]+, not "+strconv.Itoa(other))
}

func TestDialTakesAnErrorWithANullID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	late := `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"too late",` +
		`"data":{"code":"incompatible_version","request_id":"9"}}}`
	path, _ := scriptedServer(c, func(ipc.Request) string { return late })

	ctx := bounded(c)
	_, err := local.Dial(ctx, path, ipc.ClientInfo{Name: "x"}, clock.Real{})
	ce, ok := errors.AsType[*local.CallError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeIncompatibleVersion)
	c.Assert(err, qt.ErrorMatches, "hello: too late")

	// A result must carry the id of its request.
	path, _ = scriptedServer(c, func(ipc.Request) string { return `{"jsonrpc":"2.0","id":null,"result":{}}` })
	_, err = local.Dial(ctx, path, ipc.ClientInfo{Name: "x"}, clock.Real{})
	c.Assert(err, qt.ErrorMatches, "hello: the response id null does not match the request id 1")
}

// TestDialAtTheConnectionLimit fills a server's only slot. A second Dial
// gets the server's retryable answer instead of waiting for its deadline,
// whichever of the client's hello and the server's answer comes first.
func TestDialAtTheConnectionLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s := newServerWith(c, newFake(c), func(cfg *local.Config) { cfg.MaxConnections = 1 })
	path, _ := serve(c.Context(), c, s)
	dial(c, path)

	_, err := local.Dial(bounded(c), path, ipc.ClientInfo{Name: "test"}, clock.Real{})
	ce, ok := errors.AsType[*local.CallError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeTemporarilyUnavailable)
	c.Assert(ce.Err.Data.Retryable, qt.IsTrue)
	c.Assert(err, qt.ErrorMatches, `hello: the core is at its connection limit \(1\); retry later`)
}

func TestCancelingACallEndsIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	started, release := make(chan struct{}), make(chan struct{})
	fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return application.TaskPage{}, nil
	}
	path, _ := serve(t.Context(), c, newServer(c, fake))
	cl := dial(c, path)

	ctx, cancel := context.WithCancel(bounded(c))
	go func() {
		defer cancel()
		select {
		case <-started:
		case <-ctx.Done():
		}
	}()
	err := cl.Call(ctx, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil)
	close(release)
	c.Assert(err, qt.ErrorIs, context.Canceled)
	c.Assert(err, qt.ErrorMatches, "(?s)tasks.list: context canceled\n.*")
}

func TestClientDeadlines(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	deadlines := make(chan time.Duration, 1)
	fake.list = func(ctx context.Context, _ application.ListTasks) (application.TaskPage, error) {
		d, ok := ctx.Deadline()
		c.Check(ok, qt.IsTrue)
		deadlines <- d.Sub(clock.Real{}.Now())
		<-ctx.Done()
		return application.TaskPage{}, ctx.Err()
	}
	path, _ := serve(t.Context(), c, newServer(c, fake))
	cl := dial(c, path)

	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := cl.Call(ctx, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil)
	// The server's deadline starts when the request arrives, so the
	// client's context normally expires first; the server's own deadline
	// error is the other possible outcome of the race.
	if ce, ok := errors.AsType[*local.CallError](err); ok {
		c.Assert(ce.Code(), qt.Equals, ipc.CodeCanceled)
	} else {
		c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
	}
	d := <-deadlines
	c.Assert(d <= 300*time.Millisecond, qt.IsTrue, qt.Commentf("the client sends its deadline: %v", d))

	expired, cancel := context.WithCancel(t.Context())
	cancel()
	err = cl.Call(expired, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil)
	c.Assert(err, qt.ErrorIs, context.Canceled)
}

// fixedClock is a clock that stands still an hour ahead of real time, so
// a context deadline derived from it never expires during the test.
type fixedClock struct{ now time.Time }

func (f fixedClock) Now() time.Time                     { return f.now }
func (fixedClock) NewTimer(d time.Duration) clock.Timer { return clock.Real{}.NewTimer(d) }

// recordingServer accepts one connection, records every request and
// answers each with the given result. A request is recorded before it is
// answered, so it is in the channel once the call that sent it returns.
func recordingServer(c *qt.C, results map[string]string) (string, <-chan ipc.Request) {
	c.Helper()
	return scriptedServer(c, func(req ipc.Request) string {
		return `{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":` + results[req.Method] + "}"
	})
}

// scriptedServer is recordingServer with each response frame, without its
// newline, built by respond.
func scriptedServer(c *qt.C, respond func(ipc.Request) string) (string, <-chan ipc.Request) {
	c.Helper()
	path := socketPath(c)
	var lc net.ListenConfig
	l, err := lc.Listen(c.Context(), "unix", path)
	c.Assert(err, qt.IsNil)
	reqs := make(chan ipc.Request, 8)
	done := make(chan struct{})
	// The client closes first (its cleanup is registered later), which
	// ends the loop below; the test then waits for the goroutine.
	c.Cleanup(func() {
		c.Check(l.Close(), qt.IsNil)
		within(c, done, realLimit, "the scripted server did not stop")
	})
	go func() {
		defer close(done)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { c.Check(conn.Close(), qt.IsNil) }()
		frames := local.NewFrameReader(conn, ipc.MaxFrameSize)
		for {
			frame, err := frames.Next()
			if err != nil {
				return
			}
			var req ipc.Request
			if !c.Check(json.Unmarshal(frame, &req), qt.IsNil) {
				return
			}
			select {
			case reqs <- req:
			case <-c.Context().Done():
				return
			}
			if _, err := conn.Write([]byte(respond(req) + "\n")); err != nil {
				return
			}
		}
	}()
	return path, reqs
}

func TestClientRequestsOnTheWire(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path, reqs := recordingServer(c, map[string]string{ipc.MethodHello: `{}`, ipc.MethodTasksList: `"not a page"`})
	clk := fixedClock{now: clock.Real{}.Now().Add(time.Hour)}

	cl, err := local.Dial(t.Context(), path, ipc.ClientInfo{Name: "wire"}, clk)
	c.Assert(err, qt.IsNil)
	t.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	hello := received(c, reqs)
	c.Assert(string(hello.ID), qt.Equals, "1")
	c.Assert(hello.TimeoutMS, qt.Equals, ipc.DefaultTimeout.Milliseconds())

	// The smallest deadline a request can carry is one millisecond.
	ctx, cancel := context.WithDeadline(t.Context(), clk.now.Add(time.Millisecond))
	defer cancel()
	var page ipc.ListTasksResult
	err = cl.Call(ctx, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, &page)
	c.Assert(err, qt.ErrorMatches, "decode the result of tasks.list: .*")
	list := received(c, reqs)
	c.Assert(string(list.ID), qt.Equals, "2")
	c.Assert(list.TimeoutMS, qt.Equals, int64(1))

	// Less than that is not sent at all.
	short, cancelShort := context.WithDeadline(t.Context(), clk.now.Add(time.Millisecond-time.Microsecond))
	defer cancelShort()
	err = cl.Call(short, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil)
	c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
	c.Assert(cl.Call(t.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: wsID}, nil), qt.IsNil)
	c.Assert(string(received(c, reqs).ID), qt.Equals, "3")
}

// received returns the request recorded for the call that just returned.
func received(c *qt.C, reqs <-chan ipc.Request) ipc.Request {
	c.Helper()
	select {
	case r := <-reqs:
		return r
	default:
		c.Fatal("the call returned without sending a request")
		return ipc.Request{}
	}
}

// serveWithin runs Serve, which must return within realLimit.
func serveWithin(c *qt.C, s *local.Server, l net.Listener) error {
	c.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Serve(c.Context(), l) }()
	timer := clock.Real{}.NewTimer(realLimit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C():
		s.Drain()
		c.Fatal("Serve did not return")
		return nil
	}
}

type failingListener struct {
	net.Listener
	err error
}

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }

func TestServeReturnsAnAcceptFailure(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", socketPath(c))
	c.Assert(err, qt.IsNil)
	boom := errors.New("synthetic accept failure")

	s := newServer(c, newFake(c))
	err = serveWithin(c, s, failingListener{Listener: l, err: boom})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(err, qt.ErrorMatches, "synthetic accept failure")
	select {
	case <-s.Drained():
	default:
		c.Fatal("an accept failure must drain the server")
	}

	// The listener is closed once; a second close reports it.
	err = serveWithin(c, newServer(c, newFake(c)), failingListener{Listener: l, err: boom})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(err, qt.ErrorIs, net.ErrClosed)
}
