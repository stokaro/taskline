package core_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// schemaHead returns the newest store schema version, the version of a new
// store.
func schemaHead(c *qt.C) int {
	c.Helper()
	_, hi, err := sqlite.SchemaRange()
	c.Assert(err, qt.IsNil)
	return hi
}

// launchPath is a stand-in for the binary at a core's launch path: a
// script that prints the file report as its `version --json` output, after
// running prelude. The script does not change when the report does, so the
// report can carry the script's own build ID.
type launchPath struct {
	path   string
	id     string
	report string
}

func newLaunchPath(c *qt.C, prelude string) *launchPath {
	c.Helper()
	dir := c.TempDir()
	lp := &launchPath{path: filepath.Join(dir, "taskline"), report: filepath.Join(dir, "report.json")}
	script := "#!/bin/sh\n" + prelude + "\nexec /bin/cat " + lp.report + "\n"
	// The core executes the script. Linux refuses to execute a file that
	// any process holds open for writing (ETXTBSY), close-on-exec or not,
	// and a child that another test forks while the file is open holds
	// a copy of the descriptor until the child executes its own program.
	// Every fork takes syscall.ForkLock for writing, so none copies the
	// descriptor while the write holds it for reading.
	syscall.ForkLock.RLock()
	err := os.WriteFile(lp.path, []byte(script), 0o600)
	syscall.ForkLock.RUnlock()
	c.Assert(err, qt.IsNil)
	setMode(c, lp.path, 0o700)
	id, err := buildinfo.IDOf(lp.path)
	c.Assert(err, qt.IsNil)
	lp.id = id
	return lp
}

// reports writes the report for build id with the schema range lo to hi.
func (lp *launchPath) reports(c *qt.C, id string, lo, hi int) {
	c.Helper()
	lp.write(c, `{"build_id":"`+id+`","version":"v0.0.0-synthetic","api":{"min":{"major":1,"minor":0},`+
		`"max":{"major":1,"minor":0}},"store":{"min_schema":`+strconv.Itoa(lo)+`,"max_schema":`+strconv.Itoa(hi)+`}}`)
}

func (lp *launchPath) write(c *qt.C, report string) {
	c.Helper()
	c.Assert(os.WriteFile(lp.report, []byte(report), 0o600), qt.IsNil)
}

// execCall is what the exec stand-in saw.
type execCall struct {
	path       string
	args, env  []string
	cloexec    bool
	lockFile   bool
	lockHeld   bool
	lockErr    error
	marker     runtime.Marker
	markerErr  error
	socketGone bool
	walGone    bool
}

// errExec stands in for a failed exec(2).
var errExec = errors.New("exec failed")

// handoffCore is a core whose handoff runs a stand-in for exec.
type handoffCore struct {
	*running
	paths  config.Paths
	layout runtime.Layout
	log    *syncBuffer
	// ready receives the socket each time the core begins to serve.
	ready chan string
	// execErr is what the exec stand-in returns.
	execErr error

	mu    sync.Mutex
	execs []execCall
}

// startHandoff starts a core that hands off to the binary at path. Its
// exec records what it sees and fails with errExec.
func startHandoff(c *qt.C, path string, adjust func(*core.Options)) *handoffCore {
	c.Helper()
	p := paths(c)
	h := &handoffCore{paths: p, log: &syncBuffer{}, ready: make(chan string, 4), execErr: errExec}
	opts := core.Options{
		Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(), Logger: slog.New(slog.NewTextHandler(h.log, nil)),
		Handoff: core.Handoff{
			Path:    path,
			Args:    []string{path, "core", "serve-local"},
			Environ: func(fd int) []string { return []string{config.EnvHandoffLockFD + "=" + strconv.Itoa(fd)} },
			Exec:    h.exec,
		},
	}
	if adjust != nil {
		adjust(&opts)
	}
	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	h.layout = l
	ctx, cancel := context.WithCancel(c.Context())
	opts.Ready = func(socket string) {
		select {
		case h.ready <- socket:
		default:
			c.Error("the core began to serve more often than the test expects")
		}
	}
	h.running = &running{cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- core.ServeLocal(ctx, opts) }()
	c.Cleanup(func() {
		cancel()
		if err := <-h.done; err != nil && !errors.Is(err, errExec) {
			c.Errorf("ServeLocal: %v", err)
		}
	})
	h.socket = awaitReady(c, h.ready, h.done)
	return h
}

func (h *handoffCore) exec(path string, args, env []string) error {
	call := execCall{path: path, args: args, env: env}
	fd, err := strconv.Atoi(strings.TrimPrefix(env[0], config.EnvHandoffLockFD+"="))
	if err == nil {
		flags, ferr := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		call.cloexec = ferr == nil && flags&unix.FD_CLOEXEC != 0
		var st, want syscall.Stat_t
		call.lockFile = syscall.Fstat(fd, &st) == nil && syscall.Stat(h.layout.Lock, &want) == nil &&
			st.Dev == want.Dev && st.Ino == want.Ino
	}
	call.lockHeld, call.lockErr = runtime.LockHeld(h.layout.Lock)
	call.marker, call.markerErr = runtime.ReadMarker(h.layout)
	_, err = os.Lstat(h.layout.Socket)
	call.socketGone = errors.Is(err, fs.ErrNotExist)
	_, err = os.Lstat(filepath.Join(h.paths.DataDir, core.StoreFile+"-wal"))
	call.walGone = errors.Is(err, fs.ErrNotExist)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.execs = append(h.execs, call)
	return h.execErr
}

func (h *handoffCore) calls() []execCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]execCall(nil), h.execs...)
}

// drain sends drain on a new owner session.
func drain(c *qt.C, socket string) (ipc.DrainResult, error) {
	c.Helper()
	cl := dial(c, socket)
	var r ipc.DrainResult
	err := cl.Call(c.Context(), ipc.MethodDrain, ipc.DrainParams{API: new(ipc.Supported())}, &r)
	return r, err
}

// assertServing checks that the core still serves and that no handoff is
// under way.
func (h *handoffCore) assertServing(c *qt.C) {
	c.Helper()
	cl := dial(c, h.socket)
	c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
	var page ipc.ListTasksResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: cl.Hello().Workspaces[0].ID}, &page), qt.IsNil)
	_, err := runtime.ReadMarker(h.layout)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	c.Assert(h.calls(), qt.HasLen, 0)
}

func TestServeLocalHandsOffToANewBuild(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	lp := newLaunchPath(c, "echo 'a note on stderr' >&2")
	head := schemaHead(c)
	lp.reports(c, lp.id, head, head)
	h := startHandoff(c, lp.path, nil)
	cl := dial(c, h.socket)
	var res ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: cl.Hello().Workspaces[0].ID, IdempotencyKey: "0b0b0b0b-1111-4222-8333-444455556666", Title: "Water the plants",
	}, &res), qt.IsNil)

	r, err := drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: lp.id})

	err = h.wait(c)
	c.Assert(err, qt.ErrorIs, core.ErrHandoff)
	c.Assert(err, qt.ErrorIs, errExec)
	c.Assert(err, qt.ErrorMatches, "hand off to "+lp.path+": exec failed")
	calls := h.calls()
	c.Assert(calls, qt.HasLen, 1)
	call := calls[0]
	c.Assert(call.path, qt.Equals, lp.path)
	c.Assert(call.args, qt.DeepEquals, []string{lp.path, "core", "serve-local"})
	c.Assert(call.cloexec, qt.IsFalse, qt.Commentf("the lock descriptor survives the exec"))
	c.Assert(call.lockFile, qt.IsTrue, qt.Commentf("the descriptor passed is the lock file"))
	c.Assert(call.lockErr, qt.IsNil)
	c.Assert(call.lockHeld, qt.IsTrue, qt.Commentf("the lock is held across the handoff"))
	c.Assert(call.markerErr, qt.IsNil)
	c.Assert(call.marker.Target, qt.Equals, lp.id)
	c.Assert(call.marker.PID, qt.Equals, os.Getpid())
	c.Assert(call.socketGone, qt.IsTrue, qt.Commentf("the socket is gone before the exec"))
	c.Assert(call.walGone, qt.IsTrue, qt.Commentf("the store is closed before the exec"))

	// The exec failed: the core gave everything up.
	_, err = runtime.ReadMarker(h.layout)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	assertReleased(c, h.layout.Lock)
	log := h.log.String()
	c.Assert(log, qt.Matches, `(?s).*msg="draining to hand off" `+request+` path=`+regexp.QuoteMeta(lp.path+" target="+lp.id)+`\n.*`,
		qt.Commentf("the decision names the drain request"))
	c.Assert(log, qt.Contains, `msg="handing off"`)
	c.Assert(log, qt.Contains, `msg="the binary at the launch path wrote to stderr"`)
	c.Assert(log, qt.Contains, `stderr="a note on stderr"`)

	// The next core finds the task.
	r2 := serve(c, h.paths)
	page := ipc.ListTasksResult{}
	cl = dial(c, r2.socket)
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: cl.Hello().Workspaces[0].ID}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
}

func TestServeLocalRefusesADrain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// setup returns the launch path; it may change the options.
		setup  func(c *qt.C, opts *core.Options) string
		reason ipc.RefusalReason
		msg    string
	}{{
		name: "same build",
		setup: func(c *qt.C, opts *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.reports(c, lp.id, 1, schemaHead(c))
			opts.BuildID = lp.id
			return lp.path
		},
		reason: ipc.RefusalUnchanged,
		msg:    `the binary at .*/taskline is the running build`,
	}, {
		name: "no launch path",
		setup: func(*qt.C, *core.Options) string {
			return ""
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `this core does not know its launch path`,
	}, {
		name: "missing binary",
		setup: func(c *qt.C, _ *core.Options) string {
			return filepath.Join(c.TempDir(), "taskline")
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `the binary at .*/taskline cannot be read: open the executable: .*`,
	}, {
		name: "not executable",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.reports(c, lp.id, 1, schemaHead(c))
			c.Assert(os.Chmod(lp.path, 0o600), qt.IsNil)
			return lp.path
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `the binary at .*/taskline did not describe itself: start taskline: .*permission denied`,
	}, {
		name: "fails",
		setup: func(c *qt.C, _ *core.Options) string {
			return newLaunchPath(c, "echo 'unknown command' >&2; exit 3").path
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `the binary at .*/taskline did not describe itself: process exited with status 3`,
	}, {
		name: "malformed report",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.write(c, "taskline v1.0.0")
			return lp.path
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `the binary at .*/taskline did not describe itself: its report does not decode: .*`,
	}, {
		name: "oversized report",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.write(c, `{"version":"`+strings.Repeat("v", 16<<10)+`"}`)
			return lp.path
		},
		reason: ipc.RefusalTargetUnusable,
		msg:    `the binary at .*/taskline did not describe itself: it wrote more than 16384 bytes`,
	}, {
		name: "another build in the report",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.reports(c, "sha256:other", 1, schemaHead(c))
			return lp.path
		},
		reason: ipc.RefusalTargetUnusable,
		msg: `the binary at .*/taskline reports build sha256:other, but its file has build sha256:[0-9a-f]{64}; ` +
			`it changed while it was checked`,
	}, {
		name: "older schema",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.reports(c, lp.id, 1, schemaHead(c)-1)
			return lp.path
		},
		reason: ipc.RefusalSchemaUnsupported,
		msg:    `the binary at .*/taskline opens store schema versions 1 to \d+, and the store is at version \d+`,
	}, {
		name: "newer schema only",
		setup: func(c *qt.C, _ *core.Options) string {
			lp := newLaunchPath(c, "")
			lp.reports(c, lp.id, schemaHead(c)+1, schemaHead(c)+2)
			return lp.path
		},
		reason: ipc.RefusalSchemaUnsupported,
		msg:    `the binary at .*/taskline opens store schema versions \d+ to \d+, and the store is at version \d+`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			var path string
			h := startHandoff(c, "", func(opts *core.Options) {
				path = tc.setup(c, opts)
				opts.Handoff.Path = path
			})
			r, err := drain(c, h.socket)
			c.Assert(err, qt.IsNil)
			c.Assert(r.State, qt.Equals, ipc.StateRunning)
			c.Assert(r.Target, qt.Equals, "")
			c.Assert(r.Refusal, qt.IsNotNil)
			c.Assert(r.Refusal.Reason, qt.Equals, tc.reason)
			c.Assert(r.Refusal.Message, qt.Matches, tc.msg)
			h.assertServing(c)
			c.Assert(h.log.String(), qt.Matches, `(?s).*msg="refused a drain" `+request+` reason=`+string(tc.reason)+` .*`)
		})
	}
}

func TestServeLocalGivesUpOnALaunchPathThatHangs(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	lp := newLaunchPath(c, "exec /bin/sleep 30")
	h := startHandoff(c, lp.path, nil)
	start := clock.Real{}.Now()
	r, err := drain(c, h.socket)
	elapsed := clock.Real{}.Now().Sub(start)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Refusal, qt.IsNotNil)
	c.Assert(r.Refusal.Reason, qt.Equals, ipc.RefusalTargetUnusable)
	c.Assert(r.Refusal.Message, qt.Matches, `the binary at .*/taskline did not describe itself: it did not finish within 2s`)
	c.Assert(elapsed >= 2*time.Second && elapsed < 5*time.Second, qt.IsTrue, qt.Commentf("took %v", elapsed))
	h.assertServing(c)
}

func TestServeLocalRefusesADrainDuringMaintenance(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	ran := filepath.Join(c.TempDir(), "ran")
	lp := newLaunchPath(c, "/usr/bin/touch "+ran)
	head := schemaHead(c)
	lp.reports(c, lp.id, 1, head)
	maint := new(core.Maintenance)
	end, err := maint.Begin()
	c.Assert(err, qt.IsNil)
	h := startHandoff(c, lp.path, func(opts *core.Options) { opts.Maintenance = maint })

	r, err := drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Refusal, qt.DeepEquals, &ipc.DrainRefusal{Reason: ipc.RefusalMaintenance, Message: "a maintenance operation is running"})
	_, err = os.Lstat(ran)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("the binary is not even run"))
	h.assertServing(c)

	end()
	end() // Ending twice is harmless.
	r, err = drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r.State, qt.Equals, ipc.StateDraining)
	_, err = maint.Begin()
	c.Assert(err, qt.ErrorIs, core.ErrHandingOff, qt.Commentf("no maintenance begins once the core hands off"))
	c.Assert(h.wait(c), qt.ErrorIs, errExec)
}

func TestServeLocalRefusesADrainWhenMaintenanceBeginsDuringTheCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	dir := c.TempDir()
	started, proceed := filepath.Join(dir, "started"), filepath.Join(dir, "proceed")
	// The wait ends after 30 s, so the script does not outlive a test
	// binary that exits before it writes proceed.
	lp := newLaunchPath(c, "/usr/bin/touch "+started+"; i=0; "+
		"while [ ! -e "+proceed+" ] && [ $i -lt 3000 ]; do /bin/sleep 0.01; i=$((i+1)); done")
	lp.reports(c, lp.id, 1, schemaHead(c))
	maint := new(core.Maintenance)
	h := startHandoff(c, lp.path, func(opts *core.Options) { opts.Maintenance = maint })

	type answer struct {
		r   ipc.DrainResult
		err error
	}
	answered := make(chan answer, 1)
	cl := dial(c, h.socket)
	go func() {
		var r ipc.DrainResult
		err := cl.Call(c.Context(), ipc.MethodDrain, ipc.DrainParams{}, &r)
		answered <- answer{r, err}
	}()
	waitFile(c, started, func() {
		select {
		case a := <-answered:
			c.Fatalf("the drain was answered before the binary ran: %+v, %v", a.r, a.err)
		default:
		}
	})
	end, err := maint.Begin()
	c.Assert(err, qt.IsNil)
	c.Assert(os.WriteFile(proceed, nil, 0o600), qt.IsNil)
	a := <-answered
	c.Assert(a.err, qt.IsNil)
	c.Assert(a.r.Refusal, qt.DeepEquals, &ipc.DrainRefusal{
		Reason: ipc.RefusalMaintenance, Message: "a maintenance operation began while the binary was checked",
	})
	h.assertServing(c)
	end()
}

// waitFile waits up to 2 s for path to exist, calling check between
// attempts. The limit is not scaled with testlimit.Scale: the binary
// that creates path runs under the core's describeTimeout of 2 s, which
// does not scale, and the test must act before that ends.
func waitFile(c *qt.C, path string, check func()) {
	c.Helper()
	clk := clock.Real{}
	deadline := clk.Now().Add(2 * time.Second)
	for {
		if _, err := os.Lstat(path); err == nil {
			return
		}
		check()
		if !clk.Now().Before(deadline) {
			c.Fatalf("%s did not appear", path)
		}
		c.Assert(clock.Sleep(c.Context(), clk, 5*time.Millisecond), qt.IsNil)
	}
}

func TestServeLocalKeepsServingWhenTheMarkerCannotBeWritten(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	lp := newLaunchPath(c, "")
	lp.reports(c, lp.id, 1, schemaHead(c))
	maint := new(core.Maintenance)
	h := startHandoff(c, lp.path, func(opts *core.Options) { opts.Maintenance = maint })
	setMode(c, h.layout.Dir, 0o500)
	_, err := drain(c, h.socket)
	setMode(c, h.layout.Dir, 0o700)
	var ce *local.CallError
	c.Assert(errors.As(err, &ce), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeInternal)
	h.assertServing(c)
	end, err := maint.Begin()
	c.Assert(err, qt.IsNil, qt.Commentf("maintenance can begin again"))
	end()

	// A write that fails late leaves nothing at the marker path either,
	// which would make clients wait for a handoff that does not come. A
	// directory there makes the rename fail.
	c.Assert(os.Mkdir(h.layout.Marker, 0o700), qt.IsNil)
	_, err = drain(c, h.socket)
	c.Assert(errors.As(err, &ce), qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeInternal)
	pending, err := runtime.HandoffPending(h.layout)
	c.Assert(err, qt.IsNil)
	c.Assert(pending, qt.IsFalse)
	h.assertServing(c)
}

// inheritedLock returns a descriptor that holds the lock of p's store
// alone, as the previous image of a core leaves it. The caller owns it.
func inheritedLock(c *qt.C, p config.Paths) (runtime.Layout, int) {
	c.Helper()
	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	return l, lockDescriptor(c, l.Lock)
}

// lockDescriptor opens the lock file at path and takes the lock on the new
// descriptor, which the caller owns. The descriptor is close-on-exec from
// the start, so a child that a parallel test starts cannot inherit it and
// keep the lock.
func lockDescriptor(c *qt.C, path string) int {
	c.Helper()
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	c.Assert(err, qt.IsNil)
	c.Assert(syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB), qt.IsNil)
	return fd
}

// refusedStart runs ServeLocal with opts, which must make it fail before
// it serves. A core that serves anyway is stopped at once, so the test
// fails instead of waiting for its deadline.
func refusedStart(c *qt.C, opts core.Options) error {
	c.Helper()
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	served := false
	opts.BuildID, opts.Clock, opts.IDs = buildID, clock.Real{}, ids.Random()
	opts.Ready = func(string) {
		served = true
		cancel()
	}
	err := core.ServeLocal(ctx, opts)
	c.Assert(served, qt.IsFalse, qt.Commentf("the core served: %v", err))
	return err
}

func TestServeLocalCompletesAHandoff(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := paths(c)
	l, fd := inheritedLock(c, p)
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: buildID, PID: os.Getpid()}), qt.IsNil)
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	done := make(chan error, 1)
	ready := make(chan string, 1)
	go func() {
		done <- core.ServeLocal(ctx, core.Options{
			Paths: p, BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
			Handoff: core.Handoff{Adopt: true, LockFD: fd},
			Ready:   func(socket string) { ready <- socket },
		})
	}()
	socket := awaitReady(c, ready, done)
	_, err := runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("the new image removes the marker before it serves"))
	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
	c.Assert(dial(c, socket).Hello().State, qt.Equals, ipc.StateRunning)
	cancel()
	c.Assert(<-done, qt.IsNil)
	assertReleased(c, l.Lock)
}

func TestServeLocalRefusesToCompleteABrokenHandoff(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// marker writes the marker, if any.
		marker func(c *qt.C, l runtime.Layout)
		msg    string
	}{{
		name: "another build",
		marker: func(c *qt.C, l runtime.Layout) {
			c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:checked", PID: os.Getpid()}), qt.IsNil)
		},
		msg: "this binary is build " + buildID + ", but the core checked build sha256:checked; " +
			"the file at the launch path changed during the handoff",
	}, {
		name: "another process",
		marker: func(c *qt.C, l runtime.Layout) {
			c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: buildID, PID: os.Getpid() + 1}), qt.IsNil)
		},
		msg: "the handoff marker names process " + strconv.Itoa(os.Getpid()+1) + ", not this one",
	}, {
		name:   "no marker",
		marker: func(*qt.C, runtime.Layout) {},
		msg:    "complete the handoff: read the handoff marker: .*",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			p := paths(c)
			l, fd := inheritedLock(c, p)
			tc.marker(c, l)
			err := refusedStart(c, core.Options{Paths: p, Handoff: core.Handoff{Adopt: true, LockFD: fd}})
			c.Assert(err, qt.ErrorIs, core.ErrHandoff)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			_, err = runtime.ReadMarker(l)
			c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("the marker is removed"))
			assertReleased(c, l.Lock)
			_, err = os.Stat(filepath.Join(p.DataDir, core.StoreFile))
			c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("the store is not opened"))
		})
	}
}

func TestServeLocalRefusesAnInheritedDescriptorThatIsNotTheLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := paths(c)
	l, fd := inheritedLock(c, p)
	c.Cleanup(func() { c.Check(syscall.Close(fd), qt.IsNil) })
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: buildID, PID: os.Getpid()}), qt.IsNil)
	other, err := syscall.Open(filepath.Join(p.DataDir, "other"), syscall.O_RDWR|syscall.O_CREAT|syscall.O_CLOEXEC, 0o600)
	c.Assert(err, qt.IsNil)
	err = refusedStart(c, core.Options{Paths: p, Handoff: core.Handoff{Adopt: true, LockFD: other}})
	c.Assert(err, qt.ErrorIs, core.ErrHandoff)
	c.Assert(err, qt.ErrorIs, runtime.ErrInsecure)
	c.Assert(err, qt.ErrorMatches, "adopt the lock of the previous image: .*/core.lock is not the file on the inherited descriptor \\d+")
	_, err = runtime.TryLock(l.Lock)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("the real holder is not disturbed"))
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound, qt.Commentf("the marker of this process is removed"))
}

func TestServeLocalRefusesToAdoptTheLockOfAnotherCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := paths(c)
	r := serve(c, p)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	fd, err := syscall.Open(l.Lock, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	c.Assert(err, qt.IsNil)
	// A marker of another process, which this one must not remove.
	other := runtime.Marker{Target: "sha256:next", PID: os.Getpid() + 1}
	c.Assert(runtime.WriteMarker(l, other), qt.IsNil)
	err = refusedStart(c, core.Options{Paths: p, Handoff: core.Handoff{Adopt: true, LockFD: fd}})
	c.Assert(err, qt.ErrorIs, core.ErrHandoff)
	c.Assert(err, qt.ErrorIs, runtime.ErrLocked)
	m, err := runtime.ReadMarker(l)
	c.Assert(err, qt.IsNil)
	c.Assert(m.PID, qt.Equals, other.PID, qt.Commentf("the marker of another process stays"))
	c.Assert(runtime.RemoveMarker(l), qt.IsNil)
	c.Assert(dial(c, r.socket).Hello().State, qt.Equals, ipc.StateRunning, qt.Commentf("the running core is not disturbed"))
}

func TestServeLocalRemovesAStaleMarker(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p := paths(c)
	c.Assert(os.MkdirAll(p.DataDir, 0o700), qt.IsNil)
	l, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.Prepare(l), qt.IsNil)
	// A core that was killed in its handoff left the marker; no process
	// holds the lock.
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: "sha256:gone", PID: 1 << 22}), qt.IsNil)
	pending, err := runtime.HandoffPending(l)
	c.Assert(err, qt.IsNil)
	c.Assert(pending, qt.IsFalse)

	r := serve(c, p)
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	dial(c, r.socket)
}

func TestVersionDescribesTheRunningExecutable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r, err := core.Version()
	c.Assert(err, qt.IsNil)
	build, err := buildinfo.Current()
	c.Assert(err, qt.IsNil)
	c.Assert(r.BuildID, qt.Equals, build.ID)
	c.Assert(r.Version, qt.Not(qt.Equals), "")
	c.Assert(r.API, qt.Equals, ipc.Supported())
	lo, hi, err := sqlite.SchemaRange()
	c.Assert(err, qt.IsNil)
	c.Assert(r.Store, qt.Equals, ipc.SchemaRange{MinSchema: lo, MaxSchema: hi})
}

// The Run tests change the process environment, so they do not run in
// parallel.

func TestRunRefusesABadHandoffDescriptor(t *testing.T) {
	t.Setenv(config.EnvHandoffLockFD, "lock")
	c := qt.New(t)

	err := core.Run(c.Context(), paths(c), io.Discard, io.Discard)
	c.Assert(err, qt.ErrorIs, config.ErrInvalid)
}

func TestRunAdoptsTheInheritedLock(t *testing.T) {
	c := qt.New(t)
	p := paths(c)
	l, fd := inheritedLock(c, p)
	build, err := buildinfo.Current()
	c.Assert(err, qt.IsNil)
	c.Assert(runtime.WriteMarker(l, runtime.Marker{Target: build.ID, PID: os.Getpid()}), qt.IsNil)
	t.Setenv(config.EnvHandoffLockFD, strconv.Itoa(fd))

	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	stdout := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- core.Run(ctx, p, stdout, io.Discard) }()
	waitForRun(c, done, func() bool { return strings.HasSuffix(stdout.String(), "\n") }, "Run wrote no line")
	_, err = runtime.ReadMarker(l)
	c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
	cancel()
	c.Assert(<-done, qt.IsNil)
}
