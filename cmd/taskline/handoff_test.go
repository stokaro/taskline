package main_test

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/mcp"
)

// install puts a copy of the test binary with extra appended at path, the
// way a build replaces a helper: it writes a temporary file and renames it
// over the old one. Each extra makes another build; install returns its
// build ID.
func install(c *qt.C, path, extra string) string {
	c.Helper()
	self, err := os.Executable()
	c.Assert(err, qt.IsNil)
	b, err := fs.ReadFile(os.DirFS(filepath.Dir(self)), filepath.Base(self))
	c.Assert(err, qt.IsNil)
	c.Assert(os.MkdirAll(filepath.Dir(path), 0o700), qt.IsNil)
	tmp, err := writeTemp(filepath.Dir(path), append(b, extra...))
	c.Assert(err, qt.IsNil)
	c.Assert(os.Chmod(tmp, executable), qt.IsNil)
	c.Assert(os.Rename(tmp, path), qt.IsNil)
	id, err := buildinfo.IDOf(path)
	c.Assert(err, qt.IsNil)
	warm(c, path)
	return id
}

// writeTemp writes b to a new file in dir and returns the file's path.
//
// Linux refuses to execute a file that any process holds open for writing
// (ETXTBSY). The file is opened with close-on-exec, but a child that
// another test forks while the file is open still holds a copy of the
// descriptor until the child executes its own program, and the exec of
// the file fails if it comes in that window. Every fork of this process
// takes syscall.ForkLock for writing, so writeTemp holds it for reading
// from the open to the close: no child can copy the descriptor, the file
// has no writer once writeTemp returns, and an exec of it needs no retry.
func writeTemp(dir string, b []byte) (string, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	f, err := os.CreateTemp(dir, "taskline-*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	return f.Name(), errors.Join(err, f.Close())
}

// TestWriteTempLeavesNoWriterForAConcurrentStart writes a script with
// writeTemp, renames it into place and executes it, again and again,
// while other goroutines start processes, as the parallel tests of this
// package do. Without the fork lock in writeTemp, about one exec in a
// hundred failed with ETXTBSY on Linux. On macOS a file that is open for
// writing executes, so there the test has nothing to show. The test does
// not run in parallel: its own starts make the concurrent forks, and they
// would slow the processes of the other tests.
func TestWriteTempLeavesNoWriterForAConcurrentStart(t *testing.T) {
	c := qt.New(t)
	if goruntime.GOOS != "linux" {
		c.Skip("only Linux refuses to execute a file that a process holds open for writing")
	}
	var stop atomic.Bool
	var starts sync.WaitGroup
	defer func() {
		stop.Store(true)
		starts.Wait()
	}()
	for range concurrentStarters {
		starts.Go(func() {
			for !stop.Load() {
				p, err := procexec.Start(c.Context(), procexec.Spec{Path: "/bin/sh", Args: []string{"-c", ":"}})
				if !c.Check(err, qt.IsNil) {
					return
				}
				c.Check(p.Wait(), qt.IsNil)
			}
		})
	}
	dir := c.TempDir()
	path := filepath.Join(dir, "script")
	for range scriptRuns {
		tmp, err := writeTemp(dir, []byte("#!/bin/sh\n"))
		c.Assert(err, qt.IsNil)
		c.Assert(os.Chmod(tmp, executable), qt.IsNil)
		c.Assert(os.Rename(tmp, path), qt.IsNil)
		p, err := procexec.Start(c.Context(), procexec.Spec{Path: path})
		c.Assert(err, qt.IsNil)
		c.Assert(wait(c, p, startTimeout), qt.IsNil)
	}
}

// concurrentStarters is the number of goroutines that start processes
// while TestWriteTempLeavesNoWriterForAConcurrentStart executes its
// script scriptRuns times. Without the fork lock, under the race detector
// on a Linux host with three CPUs, 300 runs failed in each of 30 tries
// and 100 runs in 17 of 30; with it, the 300 runs take about 0.6 s.
const (
	concurrentStarters = 4
	scriptRuns         = 300
)

// warm runs `version --json` of the binary at path once, as the core does
// before it hands off to it. The first exec of a new file costs 0.7 to
// 0.8 s on macOS, which would otherwise count against the core's 2 s limit
// on that run.
func warm(c *qt.C, path string) {
	c.Helper()
	p, err := procexec.Start(c.Context(), procexec.Spec{Path: path, Args: []string{"version", "--json"}})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p, startTimeout), qt.IsNil)
}

// wmemDefault is the sysctl that sets the size of a Unix socket's send
// buffer on Linux.
const wmemDefault = "/proc/sys/net/core/wmem_default"

// requireBackpressure skips the test when the socket buffers of this host
// hold the answers that slowList keeps the core writing, so no request
// would run while the core drains. A Unix socket buffers 8 KiB on macOS
// and net.core.wmem_default bytes on Linux.
func requireBackpressure(c *qt.C) {
	c.Helper()
	if goruntime.GOOS != "linux" {
		return
	}
	b, err := os.ReadFile(wmemDefault)
	c.Assert(err, qt.IsNil)
	wmem, err := strconv.Atoi(strings.TrimSpace(string(b)))
	c.Assert(err, qt.IsNil)
	// An answer is a page of just under the byte budget. The test needs at
	// least one answer more than the buffer holds.
	if wmem >= (slowRequests-1)*ipc.PageBudget {
		c.Skipf("net.core.wmem_default is %d bytes: the socket buffer holds %d of the %d answers of about %d KiB "+
			"that must stay unwritten while the core drains", wmem, wmem/ipc.PageBudget, slowRequests, ipc.PageBudget>>10)
	}
}

// executable is the mode of an installed binary.
var executable fs.FileMode = 0o700

// layout returns the endpoint of the world's store.
func (w *world) layout() runtime.Layout {
	w.c.Helper()
	var base string
	for _, kv := range w.env {
		if v, ok := strings.CutPrefix(kv, config.EnvRuntimeDir+"="); ok {
			base = v
		}
	}
	l, err := runtime.Locate(base, w.data)
	w.c.Assert(err, qt.IsNil)
	return l
}

// spawn starts one taskline command without waiting for it.
func (w *world) spawn(args ...string) (p *procexec.Process, stdout, stderr *procexec.Buffer) {
	w.c.Helper()
	stdout, stderr = procexec.NewBuffer(1<<20), procexec.NewBuffer(1<<20)
	p, err := procexec.Start(w.c.Context(), procexec.Spec{
		Path: w.exe, Args: childArgs(mainArg, args), Env: w.env, Stdout: stdout, Stderr: stderr,
	})
	w.c.Assert(err, qt.IsNil)
	return p, stdout, stderr
}

func dialCore(c *qt.C, socket string) *local.Client {
	c.Helper()
	ctx, cancel := context.WithTimeout(c.Context(), startTimeout)
	defer cancel()
	cl, err := local.Dial(ctx, socket, ipc.ClientInfo{Name: "handoff-test"}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	return cl
}

// connectCore opens a session the way the command line does, waiting for a
// core that hands off.
func (w *world) connectCore() *local.Client {
	w.c.Helper()
	cl, err := local.Connect(w.c.Context(), w.layout(), clock.Real{}, func(ctx context.Context, socket string) (*local.Client, error) {
		return local.Dial(ctx, socket, ipc.ClientInfo{Name: "handoff-test"}, clock.Real{})
	})
	w.c.Assert(err, qt.IsNil)
	w.c.Cleanup(func() { w.c.Check(cl.Close(), qt.IsNil) })
	return cl
}

func drainCore(c *qt.C, cl *local.Client) ipc.DrainResult {
	c.Helper()
	var r ipc.DrainResult
	c.Assert(cl.Call(c.Context(), ipc.MethodDrain, ipc.DrainParams{API: new(ipc.Supported())}, &r), qt.IsNil)
	return r
}

// seed creates n tasks with the longest titles and excerpts, so that a
// page of them is larger than the socket buffers of both platforms.
func seed(c *qt.C, cl *local.Client, n int) {
	c.Helper()
	ws := cl.Hello().Workspaces[0].ID
	for i := range n {
		c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
			WorkspaceID: ws, IdempotencyKey: fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", i),
			Title: strings.Repeat("ж", 200), Excerpt: strings.Repeat("я", 500),
		}, nil), qt.IsNil)
	}
}

// count returns the number of tasks in the first workspace. A list
// returns each task once and names a next cursor only after a page with
// tasks, so a cursor that does not advance fails here instead of paging
// forever.
func count(c *qt.C, cl *local.Client) int {
	c.Helper()
	seen := map[string]bool{}
	q := ipc.ListTasksParams{WorkspaceID: cl.Hello().Workspaces[0].ID, Limit: 500}
	for {
		var page ipc.ListTasksResult
		c.Assert(cl.Call(c.Context(), ipc.MethodTasksList, q, &page), qt.IsNil)
		for i := range page.Tasks {
			id := page.Tasks[i].ID
			c.Assert(seen[id], qt.IsFalse, qt.Commentf("task %s is listed twice", id))
			seen[id] = true
		}
		if page.NextCursor == "" {
			return len(seen)
		}
		c.Assert(page.Tasks, qt.Not(qt.HasLen), 0, qt.Commentf("an empty page names a next cursor"))
		q.Cursor = page.NextCursor
	}
}

// slowList is a run of tasks.list requests whose answers the core is
// still writing: the client reads one byte and then stops reading. Each
// answer is a page of about 512 KiB, the core's byte budget, and the core
// writes the answers of a connection one at a time, so the requests stay
// running while the answers exceed what the socket buffers hold: 8 KiB on
// macOS, the sysctl net.core.wmem_default on Linux (1 MiB on the Docker
// host the tests ran on; requireBackpressure checks it). The core gives up
// on an answer that it could not write within 10 s, so a test reads the
// answers within writeWindow.
type slowList struct {
	c       *qt.C
	conn    net.Conn
	r       *bufio.Reader
	started time.Time
}

// writeWindow is how long a test may leave the answers of a slowList
// unread: half of the core's 10 s write timeout.
const writeWindow = 5 * time.Second

func frame(c *qt.C, id int, method string, params any) []byte {
	c.Helper()
	p, err := json.Marshal(params)
	c.Assert(err, qt.IsNil)
	b, err := json.Marshal(ipc.Request{JSONRPC: ipc.JSONRPCVersion, ID: jsontext.Value(strconv.Itoa(id)), Method: method, Params: p})
	c.Assert(err, qt.IsNil)
	return append(b, '\n')
}

func startSlowList(c *qt.C, socket, workspace string) *slowList {
	c.Helper()
	var d net.Dialer
	conn, err := d.DialContext(c.Context(), "unix", socket)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })
	c.Assert(conn.SetDeadline(clock.Real{}.Now().Add(startTimeout)), qt.IsNil)
	b := frame(c, 1, ipc.MethodHello, ipc.HelloParams{Client: ipc.ClientInfo{Name: "slow"}, API: ipc.Supported()})
	for id := range slowRequests {
		b = append(b, frame(c, 2+id, ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: workspace, Limit: 500})...)
	}
	_, err = conn.Write(b)
	c.Assert(err, qt.IsNil)
	r := bufio.NewReaderSize(conn, 16)
	line, err := r.ReadString('\n')
	c.Assert(err, qt.IsNil)
	var resp ipc.Response
	c.Assert(json.Unmarshal([]byte(line), &resp), qt.IsNil)
	c.Assert(resp.Error, qt.IsNil)
	// The first byte of the page: the core is writing it now.
	_, err = r.Peek(1)
	c.Assert(err, qt.IsNil)
	return &slowList{c: c, conn: conn, r: r, started: clock.Real{}.Now()}
}

// slowRequests is the most requests a connection may have running.
const slowRequests = 8

// finish reads every answer, in the order the core wrote them, and then
// the end of the connection, which the core closes once it has drained. It
// returns the size of the smallest page.
func (s *slowList) finish() int {
	s.c.Helper()
	elapsed := clock.Real{}.Now().Sub(s.started)
	s.c.Assert(elapsed < writeWindow, qt.IsTrue, qt.Commentf("the answers stayed unread for %v of the core's 10 s write timeout", elapsed))
	var ids []string
	smallest := 0
	for range slowRequests {
		line, err := s.r.ReadString('\n')
		s.c.Assert(err, qt.IsNil)
		var resp ipc.Response
		s.c.Assert(json.Unmarshal([]byte(line), &resp), qt.IsNil)
		s.c.Assert(resp.Error, qt.IsNil, qt.Commentf("the running requests finish"))
		var page ipc.ListTasksResult
		s.c.Assert(json.Unmarshal(resp.Result, &page), qt.IsNil)
		ids = append(ids, string(resp.ID))
		if smallest == 0 || len(page.Tasks) < smallest {
			smallest = len(page.Tasks)
		}
	}
	want := make([]string, slowRequests)
	for i := range want {
		want[i] = strconv.Itoa(2 + i)
	}
	s.c.Assert(ids, qt.ContentEquals, want)
	_, err := s.r.ReadByte()
	s.c.Assert(err, qt.IsNotNil, qt.Commentf("the core closes the connection once it has drained"))
	return smallest
}

// lockWatch tries to take the lock without pause and counts the times it
// was free.
type lockWatch struct {
	stop chan struct{}
	done chan struct{}
	free atomic.Int64
	errs atomic.Int64
	n    atomic.Int64
}

func watchLock(c *qt.C, path string) *lockWatch {
	c.Helper()
	lw := &lockWatch{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(lw.done)
		for {
			select {
			case <-lw.stop:
				return
			default:
			}
			lw.n.Add(1)
			lock, err := runtime.TryLock(path)
			switch {
			case err == nil:
				lw.free.Add(1)
				if lock.Release() != nil {
					lw.errs.Add(1)
				}
			case !errors.Is(err, runtime.ErrLocked):
				lw.errs.Add(1)
			}
			if clock.Sleep(context.Background(), clock.Real{}, time.Millisecond) != nil {
				return
			}
		}
	}()
	c.Cleanup(lw.end)
	return lw
}

func (lw *lockWatch) end() {
	select {
	case <-lw.stop:
	default:
		close(lw.stop)
	}
	<-lw.done
}

// TestCoreHandsOffToTheBinaryAtItsLaunchPath replaces the binary that a
// running core was started from and drains the core: the core finishes
// its running request, turns new ones away, keeps the lock and executes
// the new binary in place, and a tool call made meanwhile waits for it.
// Then the file changes once more while the core drains, so the core
// serves on instead of running a build it did not check. Last, the file
// changes after the exec, before the new image takes its build ID.
func TestCoreHandsOffToTheBinaryAtItsLaunchPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	requireBackpressure(c)
	w := newWorld(c)
	bin := filepath.Join(c.TempDir(), "bin", "taskline")
	idA := install(c, bin, "build A")
	w.exe = bin
	hold := c.TempDir()
	w.env = append(w.env, envHold+"="+hold)
	p := w.core()
	pid := p.p.PID()
	l := w.layout()

	owner := dialCore(c, p.socket)
	c.Assert(owner.Hello().Server, qt.Equals, ipc.ServerInfo{BuildID: idA, PID: pid})
	r := drainCore(c, owner)
	c.Assert(r.State, qt.Equals, ipc.StateRunning)
	c.Assert(r.Refusal.Reason, qt.Equals, ipc.RefusalUnchanged, qt.Commentf("%s", r.Refusal.Message))
	seed(c, owner, 300)
	w.ok("mcp", "register", "codex-work")
	br := w.bridge("codex-work", "2026-07-28")
	// The bridge keeps the session of this call to build A.
	var page ipc.ListTasksResult
	br.ok(c, mcp.ToolTasksList, map[string]any{"limit": 1}, &page)

	// A new build lands at the launch path; a client drains the core
	// while a request runs.
	idB := install(c, bin, "build B")
	watch := watchLock(c, l.Lock)
	slow := startSlowList(c, p.socket, owner.Hello().Workspaces[0].ID)
	other := dialCore(c, p.socket)
	r = drainCore(c, other)
	c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: idB})
	c.Assert(drainCore(c, other), qt.DeepEquals, r, qt.Commentf("drain is idempotent"))

	m, err := runtime.ReadMarker(l)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{m.Target, m.PID}, qt.DeepEquals, []any{idB, pid})
	const key = "bbbbbbbb-0000-4000-8000-000000000001"
	create := ipc.CreateTaskParams{WorkspaceID: owner.Hello().Workspaces[0].ID, IdempotencyKey: key, Title: "Sent during the handoff"}
	err = other.Call(c.Context(), ipc.MethodTasksCreate, create, nil)
	var ce *local.CallError
	c.Assert(errors.As(err, &ce), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeTemporarilyUnavailable)
	c.Assert(ce.Err.Message, qt.Equals, "the core is restarting to run a new build; retry on a new connection")
	status, statusOut, statusErr := w.spawn("status")
	second, _, secondErr := w.spawn("core", "serve-local")
	tool := br.callLater(c, mcp.ToolTasksList, map[string]any{"limit": 1})
	c.Assert(waitFor(c, startTimeout, func() bool { return strings.Contains(br.stderr.String(), "the core turned the call away") }),
		qt.IsTrue, qt.Commentf("the tool call did not reach the draining core: %s", br.stderr.String()))

	// The running request completes; the core then hands off.
	c.Assert(slow.finish() > 200, qt.IsTrue)
	cl := w.connectCore()
	c.Assert(cl.Hello().Server, qt.Equals, ipc.ServerInfo{BuildID: idB, PID: pid}, qt.Commentf("the same process runs the new build"))
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
	c.Assert(p.running(), qt.IsTrue)
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("the new image removes the marker"))
	watch.end()
	c.Assert(watch.free.Load(), qt.Equals, int64(0), qt.Commentf("the lock was free during the handoff"))
	c.Assert(watch.errs.Load(), qt.Equals, int64(0))
	c.Assert(watch.n.Load() > 10, qt.IsTrue)

	// The mutation that was turned away is applied once when retried.
	var applied, replayed ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, create, &applied), qt.IsNil)
	c.Assert(applied.Replayed, qt.IsFalse)
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, create, &replayed), qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(replayed.Task.ID, qt.Equals, applied.Task.ID)
	c.Assert(count(c, cl), qt.Equals, 301)

	// The clients that came during the drain waited for the new image: a
	// second core found the lock held, and status reports the new build.
	err = wait(c, second, startTimeout)
	var ee *procexec.ExitError
	c.Assert(errors.As(err, &ee), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ee.Code, qt.Equals, 1)
	c.Assert(secondErr.String(), qt.Contains, "a core is already running for the data directory")
	c.Assert(wait(c, status, startTimeout), qt.IsNil, qt.Commentf("%s", statusErr.String()))
	c.Assert(statusOut.String(), qt.Equals, "running\nbuild: "+idB+"\nstate: running\nsocket: "+p.socket+"\n")
	// So did the tool call, and the bridge's watch session, without a
	// failed dial.
	page = ipc.ListTasksResult{}
	c.Assert(tool(&page), qt.IsTrue)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(br.close(c), qt.Equals, 0, qt.Commentf("%s", br.stderr.String()))
	c.Assert(br.stderr.String(), qt.Contains, "the core ended the session; open a new one")
	c.Assert(br.stderr.String(), qt.Not(qt.Contains), `msg="open a session with the core"`)
	log := p.served(2)
	c.Assert(log, qt.Matches, drainingTo(bin, idB))
	c.Assert(log, qt.Contains, `msg="handing off"`)

	// Another build lands and the core drains, but the file changes once
	// more before the exec: the core does not run a build it did not
	// check, and serves the running build again.
	idC := install(c, bin, "build C")
	slow = startSlowList(c, p.socket, owner.Hello().Workspaces[0].ID)
	c.Assert(drainCore(c, dialCore(c, p.socket)).Target, qt.Equals, idC)
	idD := install(c, bin, "build D")
	slow.finish()
	cl = w.connectCore()
	c.Assert(cl.Hello().Server, qt.Equals, ipc.ServerInfo{BuildID: idB, PID: pid})
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	log = p.served(3)
	c.Assert(log, qt.Contains, `msg="did not hand off; serving the running build again" path=`+bin)
	c.Assert(log, qt.Contains, "is build "+idD+", not build "+idC+", which was checked; it changed during the drain")

	// The core drains to build D and executes it, and the file changes
	// once more before the new image takes its build ID. On Linux that is
	// the digest of the image that runs, so the new image serves build D.
	// macOS has no handle on the running image, so there the new image
	// takes the digest of the file, which is not the build that was
	// checked, and gives the store up (docs/architecture.md §5).
	c.Assert(os.WriteFile(filepath.Join(hold, "hold"), nil, 0o600), qt.IsNil)
	c.Assert(drainCore(c, dialCore(c, p.socket)).Target, qt.Equals, idD)
	held := filepath.Join(hold, "held")
	c.Assert(waitFor(c, startTimeout, func() bool { _, serr := os.Stat(held); return serr == nil }), qt.IsTrue,
		qt.Commentf("the new image did not start: %s", p.log()))
	idE := install(c, bin, "build E")
	c.Assert(os.Remove(filepath.Join(hold, "hold")), qt.IsNil)
	if goruntime.GOOS == "linux" {
		cl = w.connectCore()
		c.Assert(cl.Hello().Server, qt.Equals, ipc.ServerInfo{BuildID: idD, PID: pid})
		c.Assert(count(c, cl), qt.Equals, 301)
		return
	}
	err = p.wait()
	c.Assert(errors.As(err, &ee), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ee.Code, qt.Equals, 1)
	c.Assert(p.log(), qt.Contains, "taskline: this binary is build "+idE+", but the core checked build "+idD+
		"; the file at the launch path changed during the handoff")
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("the refused image released the lock"))
	c.Assert(lock.Release(), qt.IsNil)
	c.Assert(w.ok("status"), qt.Equals, "not running\nsocket: "+l.Socket+"\n")

	// Ordinary startup resumes with the store intact.
	next := w.core()
	c.Assert(dialCore(c, next.socket).Hello().Server.BuildID, qt.Equals, idE)
	c.Assert(count(c, dialCore(c, next.socket)), qt.Equals, 301)
}

// TestCoreHandsOffThroughASymlinkedLaunchPath starts the core through a
// symbolic link, as a package manager installs it, and upgrades it the
// way Homebrew does: it installs the new version next to the old one,
// points the link at it and deletes the old version. The launch path is
// the link, so the drain hands off to the new version on both platforms.
func TestCoreHandsOffThroughASymlinkedLaunchPath(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	root := c.TempDir()
	cellar := filepath.Join(root, "Cellar", "taskline")
	idV1 := install(c, filepath.Join(cellar, "1.0", "bin", "taskline"), "version 1")
	link := filepath.Join(root, "bin", "taskline")
	c.Assert(os.MkdirAll(filepath.Dir(link), 0o700), qt.IsNil)
	c.Assert(os.Symlink("../Cellar/taskline/1.0/bin/taskline", link), qt.IsNil)
	w.exe = link
	p := w.core()
	cl := dialCore(c, p.socket)
	c.Assert(cl.Hello().Server.BuildID, qt.Equals, idV1)

	idV2 := install(c, filepath.Join(cellar, "2.0", "bin", "taskline"), "version 2")
	c.Assert(os.Symlink("../Cellar/taskline/2.0/bin/taskline", link+".new"), qt.IsNil)
	c.Assert(os.Rename(link+".new", link), qt.IsNil)
	c.Assert(os.RemoveAll(filepath.Join(cellar, "1.0")), qt.IsNil)

	c.Assert(drainCore(c, cl), qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: idV2})
	next := w.connectCore()
	c.Assert(next.Hello().Server, qt.Equals, ipc.ServerInfo{BuildID: idV2, PID: p.p.PID()})
	c.Assert(p.log(), qt.Matches, drainingTo(link, idV2))
}

// drainingTo matches a log that holds the core's decision to hand off to
// the build at path, under the ID of the drain request.
func drainingTo(path, target string) string {
	return `(?s).*msg="draining to hand off" request_id=[0-9a-f]{12}-[1-9][0-9]* path=` + regexp.QuoteMeta(path+" target="+target) + `\n.*`
}

func TestCoreRefusesAnInheritedDescriptorThatIsNotTheLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	c.Assert(os.MkdirAll(w.data, 0o700), qt.IsNil)
	l := w.layout()
	// The lock file exists, as after any earlier core, and nothing holds it.
	f, err := os.OpenFile(l.Lock, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	c.Assert(err, qt.IsNil)
	c.Assert(f.Close(), qt.IsNil)
	w.env = append(w.env, config.EnvHandoffLockFD+"=0")

	_, errOut, code := w.run("core", "serve-local")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: adopt the lock of the previous image: "+l.Lock+" is not the file on the inherited descriptor 0\n")
	lock, err := runtime.TryLock(l.Lock)
	c.Assert(err, qt.IsNil, qt.Commentf("nothing holds the lock"))
	c.Assert(lock.Release(), qt.IsNil)
}

func TestVersionReportsTheBuild(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	bin := filepath.Join(c.TempDir(), "taskline")
	id := install(c, bin, "versioned")
	w.exe = bin

	var r ipc.VersionReport
	c.Assert(json.Unmarshal([]byte(w.ok("version", "--json")), &r), qt.IsNil)
	c.Assert(r.BuildID, qt.Equals, id)
	c.Assert(r.API, qt.Equals, ipc.Supported())
	c.Assert(r.Store.MinSchema, qt.Equals, 1)
	c.Assert(r.Store.MaxSchema >= 2, qt.IsTrue)

	// The core runs it with no environment and no other argument.
	out := procexec.NewBuffer(1 << 16)
	p, err := procexec.Start(c.Context(), procexec.Spec{Path: bin, Args: []string{"version", "--json"}, Stdout: out})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p, startTimeout), qt.IsNil)
	var bare ipc.VersionReport
	c.Assert(json.Unmarshal([]byte(out.String()), &bare), qt.IsNil)
	c.Assert(bare, qt.Equals, r)
}
