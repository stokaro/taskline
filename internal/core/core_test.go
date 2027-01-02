package core_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// The build the cores of these tests run as.
const (
	buildID     = "sha256:core-test"
	testVersion = "v0.0.0-core-test"
)

func paths(c *qt.C) config.Paths {
	c.Helper()
	// The default temp directory on macOS is too long for a socket path.
	rt, err := os.MkdirTemp("/tmp", "tlc")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(rt), qt.IsNil) })
	return config.Paths{DataDir: filepath.Join(c.TempDir(), "data"), RuntimeBase: rt}
}

// running is a ServeLocal call in a goroutine.
type running struct {
	socket string
	cancel context.CancelFunc
	done   chan error
}

func serve(c *qt.C, p config.Paths) *running {
	c.Helper()
	return serveLogged(c, p, nil)
}

// serveLogged is serve with the core logging to log.
func serveLogged(c *qt.C, p config.Paths, log *slog.Logger) *running {
	c.Helper()
	ctx, cancel := context.WithCancel(c.Context())
	ready := make(chan string, 1)
	r := &running{cancel: cancel, done: make(chan error, 1)}
	go func() {
		r.done <- core.ServeLocal(ctx, core.Options{
			Paths: p, BuildID: buildID, Version: testVersion, Clock: clock.Real{}, IDs: ids.Random(), Logger: log,
			Ready: func(socket string) { ready <- socket },
		})
	}()
	c.Cleanup(func() {
		cancel()
		c.Check(<-r.done, qt.IsNil)
	})
	r.socket = awaitReady(c, ready, r.done)
	return r
}

// readyWait bounds how long a test waits for a core to begin to serve.
const readyWait = 10 * time.Second * testlimit.Scale

// awaitReady returns the socket that a core announces on ready. A core
// that returns on done first, or does not announce itself within
// readyWait, fails the test; the bound makes a mutant that skips the
// announcement fail instead of hanging.
func awaitReady(c *qt.C, ready <-chan string, done chan error) string {
	c.Helper()
	timer := clock.Real{}.NewTimer(readyWait)
	defer timer.Stop()
	select {
	case socket := <-ready:
		return socket
	case err := <-done:
		done <- err
		c.Fatalf("ServeLocal returned before it was ready: %v", err)
	case <-timer.C():
		c.Fatalf("the core did not begin to serve within %v", readyWait)
	}
	return ""
}

func (r *running) wait(c *qt.C) error {
	c.Helper()
	timer := clock.Real{}.NewTimer(10 * time.Second * testlimit.Scale)
	defer timer.Stop()
	select {
	case err := <-r.done:
		r.done <- err
		return err
	case <-timer.C():
		c.Fatalf("ServeLocal did not return")
		return nil
	}
}

func dial(c *qt.C, socket string) *local.Client {
	c.Helper()
	cl, err := local.Dial(c.Context(), socket, ipc.ClientInfo{Name: "core-test"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	return cl
}

func TestServeLocalServesUntilStopped(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	r := serve(c, p)
	fi, err := os.Stat(p.DataDir)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o700))
	_, err = os.Stat(filepath.Join(p.DataDir, core.StoreFile))
	c.Assert(err, qt.IsNil)

	cl := dial(c, r.socket)
	h := cl.Hello()
	c.Assert(h.Server, qt.Equals, ipc.ServerInfo{BuildID: buildID, PID: os.Getpid()})
	c.Assert(h.State, qt.Equals, ipc.StateRunning)
	// A new store is at the newest schema the binary holds.
	migs, err := migrations.All()
	c.Assert(err, qt.IsNil)
	latest := migs[len(migs)-1].Version
	c.Assert(h.Store.SchemaVersion, qt.Equals, latest)
	c.Assert([]int{h.Store.MinSchema, h.Store.MaxSchema}, qt.DeepEquals, []int{1, latest})
	c.Assert(h.Store.StoreID, qt.Not(qt.Equals), "")
	c.Assert(h.Workspaces, qt.HasLen, 1)

	var res ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: h.Workspaces[0].ID, IdempotencyKey: "0b0b0b0b-1111-4222-8333-444455556666", Title: "Water the plants",
	}, &res), qt.IsNil)
	c.Assert(res.Task.Title, qt.Equals, "Water the plants")

	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)

	_, err = os.Lstat(r.socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("stopping removes the socket"))
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	assertReleased(c, l.Lock)

	// The next core finds the task.
	r = serve(c, p)
	cl = dial(c, r.socket)
	c.Assert(cl.Hello().Store.StoreID, qt.Equals, h.Store.StoreID)
	var page ipc.ListTasksResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: h.Workspaces[0].ID}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].ID, qt.Equals, res.Task.ID)
}

func TestServeLocalStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r := serve(c, paths(c))
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)
	_, err := os.Lstat(r.socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
}

func TestSecondServeLocalIsRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	r := serve(c, p)
	err := core.ServeLocal(c.Context(), core.Options{Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random()})
	c.Assert(err, qt.ErrorIs, core.ErrAlreadyRunning)
	c.Assert(err, qt.ErrorMatches, "a core is already running for the data directory "+p.DataDir)
	dial(c, r.socket)

	// The runtime base comes from the environment; another one must not
	// give the same store a second core.
	other := p
	other.RuntimeBase = paths(c).RuntimeBase
	err = core.ServeLocal(c.Context(), core.Options{Paths: other, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random()})
	c.Assert(err, qt.ErrorIs, core.ErrAlreadyRunning)
	dial(c, r.socket)
}

func TestServeLocalRefusesAnAnsweringSocketWithAFreeLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	// A server answers on the store's socket without holding its lock, as
	// a core of a build that kept the lock elsewhere would.
	ln, err := runtime.Listen(c.Context(), l.Socket)
	c.Assert(err, qt.IsNil)
	answer(c, ln, refuseHello)

	err = core.ServeLocal(c.Context(), core.Options{Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random()})
	c.Assert(err, qt.ErrorIs, core.ErrAlreadyRunning)
	c.Assert(err, qt.ErrorMatches, "a core is already running on "+l.Socket)
}

func TestServeLocalRefusesARelativeOrUnusableDataDir(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	file := filepath.Join(c.TempDir(), "file")
	c.Assert(os.WriteFile(file, nil, 0o600), qt.IsNil)
	err := core.ServeLocal(c.Context(), core.Options{
		Paths: config.Paths{DataDir: filepath.Join(file, "data"), RuntimeBase: p.RuntimeBase}, Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.ErrorMatches, "create the data directory: .*")
}

func TestServeLocalReleasesTheEndpointWhenTheStoreFails(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(p.DataDir, core.StoreFile), []byte("not a database, just synthetic bytes"), 0o600), qt.IsNil)
	err := core.ServeLocal(c.Context(), core.Options{Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random()})
	c.Assert(err, qt.IsNotNil)
	c.Assert(errors.Is(err, core.ErrAlreadyRunning), qt.IsFalse)

	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	_, err = os.Lstat(l.Socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	assertReleased(c, l.Lock)
}

// assertReleased takes and releases the lock at path, which a core that
// ended has released. A child that another test forks holds a copy of
// every descriptor of this process until it runs its program, but
// [runtime.Lock.Release] unlocks the file before it closes it, so such a
// copy keeps neither the core's lock nor the test's.
func assertReleased(c *qt.C, path string) {
	c.Helper()
	lock, err := runtime.TryLock(path)
	c.Assert(err, qt.IsNil, qt.Commentf("the core released the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

// syncBuffer is a bytes.Buffer safe for the writes of a serving core.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestRunAnnouncesTheSocketAndLogs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	stdout, stderr := &syncBuffer{}, &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- core.Run(ctx, p, stdout, stderr) }()

	waitForRun(c, done, func() bool { return strings.HasSuffix(stdout.String(), "\n") }, "Run wrote no line")
	line := stdout.String()
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	c.Assert(line, qt.Equals, "serving "+l.Socket+"\n")
	cl := dial(c, l.Socket)
	c.Assert(cl.Hello().Server.BuildID, qt.Matches, `sha256:[0-9a-f]{64}`)
	cancel()
	c.Assert(<-done, qt.IsNil)
	c.Assert(stderr.String(), qt.Contains, "msg=serving socket="+l.Socket)
	c.Assert(stderr.String(), qt.Contains, "msg=stopped")
	c.Assert(stderr.String(), qt.Not(qt.Contains), "announce", qt.Commentf("the socket line was written"))
	c.Assert(stderr.String(), qt.Not(qt.Contains), "migrated", qt.Commentf("a new store needs no migration"))
}

func TestRunLogsAFailedAnnouncement(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)

	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	stderr := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- core.Run(ctx, p, failingWriter{}, stderr) }()

	waitForRun(c, done, func() bool { return strings.Contains(stderr.String(), "msg=serving") }, "Run did not start serving")
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	// The core answers hello only after it tried to announce the socket,
	// so the warning is in the log once the dial succeeds.
	dial(c, l.Socket)
	c.Assert(stderr.String(), qt.Contains, "could not announce the socket")
	cancel()
	c.Assert(<-done, qt.IsNil, qt.Commentf("the core serves without its announcement"))
	c.Assert(stderr.String(), qt.Contains, "error=\"stdout is gone\"")
}

// failingWriter is a stdout whose reader has gone.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout is gone") }

// waitForRun waits until cond holds within readyWait, and fails the test at once
// if Run returns first, so a core that cannot start fails the test without
// waiting out the bound.
func waitForRun(c *qt.C, done <-chan error, cond func() bool, msg string) {
	c.Helper()
	clk := clock.Real{}
	deadline := clk.Now().Add(readyWait)
	for clk.Now().Before(deadline) {
		if cond() {
			return
		}
		select {
		case err := <-done:
			c.Fatalf("%s; Run returned: %v", msg, err)
		default:
		}
		c.Assert(clock.Sleep(c.Context(), clk, 10*time.Millisecond), qt.IsNil)
	}
	c.Fatalf("%s within %v", msg, readyWait)
}

// fakeListener answers every connection with handle.
func fakeListener(c *qt.C, handle func(net.Conn)) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tlp")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	socket := filepath.Join(dir, "s.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(c.Context(), "unix", socket)
	c.Assert(err, qt.IsNil)
	answer(c, l, func(_ *qt.C, conn net.Conn) { handle(conn) })
	return socket
}

// answer handles every connection to l until the test ends.
func answer(c *qt.C, l net.Listener, handle func(*qt.C, net.Conn)) {
	c.Helper()
	var wg sync.WaitGroup
	c.Cleanup(func() {
		c.Check(l.Close(), qt.IsNil)
		wg.Wait()
	})
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { handle(c, conn) })
		}
	})
}

// refuseHello answers hello with an error, as a server that is alive but
// will not talk.
func refuseHello(c *qt.C, conn net.Conn) {
	frame, err := local.NewFrameReader(conn, ipc.MaxFrameSize).Next()
	c.Check(err, qt.IsNil)
	var req ipc.Request
	c.Check(json.Unmarshal(frame, &req), qt.IsNil)
	b, err := json.Marshal(ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: req.ID, Error: &ipc.Error{
		Code: ipc.RPCInvalidRequest, Message: "unsupported", Data: &ipc.ErrorData{Code: ipc.CodeIncompatibleVersion},
	}})
	c.Check(err, qt.IsNil)
	_, err = conn.Write(append(b, '\n'))
	c.Check(err, qt.IsNil)
	c.Check(conn.Close(), qt.IsNil)
}

func TestProbe(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	probe := core.Probe(clock.Real{})

	live := serve(c, paths(c))
	c.Assert(probe(c.Context(), live.socket), qt.IsNil, qt.Commentf("a core answers hello"))

	refusing := fakeListener(c, func(conn net.Conn) { refuseHello(c, conn) })
	c.Assert(probe(c.Context(), refusing), qt.IsNil, qt.Commentf("an error answer still proves a live server"))

	closing := fakeListener(c, func(conn net.Conn) { c.Check(conn.Close(), qt.IsNil) })
	c.Assert(probe(c.Context(), closing), qt.IsNotNil, qt.Commentf("a peer that hangs up is not a core"))

	c.Assert(probe(c.Context(), filepath.Join(c.TempDir(), "missing.sock")), qt.ErrorIs, local.ErrUnavailable)

	silent := fakeListener(c, func(conn net.Conn) {
		// Read and never answer, until the prober hangs up.
		_, err := io.Copy(io.Discard, conn)
		c.Check(err, qt.IsNil)
		c.Check(conn.Close(), qt.IsNil)
	})
	start := clock.Real{}.Now()
	err := probe(c.Context(), silent)
	c.Assert(err, qt.IsNotNil, qt.Commentf("a peer that never answers is not a core"))
	c.Assert(clock.Real{}.Now().Sub(start) < 5*time.Second, qt.IsTrue, qt.Commentf("the probe is bounded"))
	c.Assert(err, qt.ErrorIs, context.DeadlineExceeded)
}

// signalWriter closes seen once a written log line contains want.
type signalWriter struct {
	want string
	once sync.Once
	seen chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

func TestServeLocalWithoutAReadyCallback(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	log := &signalWriter{want: "msg=serving", seen: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- core.ServeLocal(ctx, core.Options{
			Paths: paths(c), BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
			Logger: slog.New(slog.NewTextHandler(log, nil)),
		})
	}()
	select {
	case <-log.seen:
	case err := <-done:
		c.Fatalf("ServeLocal returned before serving: %v", err)
	}
	cancel()
	c.Assert(<-done, qt.IsNil)
}

func TestLogFlushBeforeWriterRelease(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	c.Assert(os.Mkdir(p.DataDir, 0o700), qt.IsNil)
	layout, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	checks := 0
	check := func() {
		checks++
		l, lockErr := runtime.TryLock(layout.Lock)
		if l != nil {
			c.Check(l.Release(), qt.IsNil)
		}
		c.Check(lockErr, qt.ErrorIs, runtime.ErrLocked)
	}
	err = core.ServeLocal(ctx, core.Options{
		Paths: p, BuildID: buildID, Version: testVersion, Clock: clock.Real{}, IDs: ids.Random(),
		Ready:    func(string) { cancel() },
		StartLog: func() func() { check(); return check },
	})
	c.Assert(err, qt.IsNil)
	c.Assert(checks, qt.Equals, 2)
	lock, err := runtime.TryLock(layout.Lock)
	c.Assert(err, qt.IsNil)
	c.Assert(lock.Release(), qt.IsNil)
}
