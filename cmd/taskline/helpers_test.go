package main_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/cmd/taskline"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/testlimit"
)

// The test binary doubles as the taskline binary: started with mainArg it
// runs the command line, so the tests exercise the real process boundary
// without building a separate executable. Every child mode takes the
// process ID of the test binary as its first argument and stops once that
// process is no longer its parent, so a child of a test binary that
// crashed or was killed on a timeout does not keep running.
const (
	mainArg = "taskline-main"
	// With stuckArg the child runs the command line with a core that
	// announces itself and then ignores the drain, as a core would whose
	// running requests never finish.
	stuckArg = "taskline-stuck"
	// With dumbArg the child listens on a socket and closes every
	// connection, like an unrelated program squatting on the path.
	dumbArg = "taskline-dumb-listener"
	// With holdArg the child holds its standard input and output and
	// does nothing with them until it is killed or the test binary is
	// gone, like a process that inherited them. With the argument
	// "line" it first copies one line from its input to its output.
	holdArg = "taskline-hold"
)

func TestMain(m *testing.M) {
	if slices.Equal(os.Args[1:], []string{"version", "--json"}) {
		// A core runs this before it hands off to the binary at its launch
		// path, with no environment and a two-second limit. syscall.Exit
		// skips the second that the race detector's exit takes.
		syscall.Exit(main.Main(context.Background(), os.Args[1:], main.Serve))
	}
	if len(os.Args) > 2 {
		if code, ok := child(os.Args[1], os.Args[2], os.Args[3:]); ok {
			os.Exit(code)
		}
	}
	os.Exit(m.Run())
}

// child runs a child mode and returns its exit status; ok is false when
// mode names none.
func child(mode, testPID string, args []string) (code int, ok bool) {
	pid, err := strconv.Atoi(testPID)
	if err != nil {
		return 0, false
	}
	gone := parentGone(pid)
	// The test binary going away is the child's SIGTERM.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-gone
		cancel()
	}()
	switch mode {
	case mainArg:
		holdAdopted(gone)
		return main.Main(ctx, args, main.Serve), true
	case stuckArg:
		return main.Main(ctx, args, stuck(gone)), true
	case dumbArg:
		// The listener runs until it is killed or the test binary is
		// gone; any other return is a failure.
		if err := dumbListener(args[0], gone); err != nil {
			return 2, true
		}
		return 0, true
	case holdArg:
		if slices.Contains(args, "line") {
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil {
				return 2, true
			}
			if _, err := os.Stdout.WriteString(line); err != nil {
				return 2, true
			}
		}
		<-gone
		return 0, true
	}
	return 0, false
}

// envHold names a directory for holdAdopted.
const envHold = "TASKLINE_TEST_HOLD"

// holdAdopted holds a new image of a core that handed off, before it takes
// its build ID, while the file "hold" exists in the directory that envHold
// names. It creates the file "held" there while it waits, so a test can
// change the binary at the launch path in that window.
func holdAdopted(gone <-chan struct{}) {
	env := config.OS()
	dir, ok := env.Lookup(envHold)
	if _, adopted := env.Lookup(config.EnvHandoffLockFD); !ok || !adopted {
		return
	}
	dir = filepath.Clean(dir)
	hold := filepath.Join(dir, "hold")
	if _, err := os.Stat(hold); err != nil {
		return
	}
	if os.WriteFile(filepath.Join(dir, "held"), nil, 0o600) != nil {
		return
	}
	clk := clock.Real{}
	for {
		if _, err := os.Stat(hold); err != nil {
			return
		}
		select {
		case <-gone:
			return
		default:
		}
		if clock.Sleep(context.Background(), clk, 5*time.Millisecond) != nil {
			return
		}
	}
}

// parentGone returns a channel that is closed once pid is no longer the
// parent of this process: the parent exited and the child was reparented.
func parentGone(pid int) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		clk := clock.Real{}
		for os.Getppid() == pid {
			if clock.Sleep(context.Background(), clk, 50*time.Millisecond) != nil {
				return
			}
		}
	}()
	return gone
}

// stuck returns a serve function that announces a socket, reports the
// drain on stderr and then waits for the test binary to go away.
func stuck(gone <-chan struct{}) func(context.Context, config.Paths, io.Writer, io.Writer) error {
	return func(ctx context.Context, _ config.Paths, stdout, stderr io.Writer) error {
		if _, err := io.WriteString(stdout, "serving stuck\n"); err != nil {
			return err
		}
		<-ctx.Done()
		if _, err := io.WriteString(stderr, "draining\n"); err != nil {
			return err
		}
		<-gone
		return errors.New("the test binary is gone")
	}
}

func dumbListener(path string, gone <-chan struct{}) error {
	var lc net.ListenConfig
	l, err := lc.Listen(context.Background(), "unix", path)
	if err != nil {
		return err
	}
	closed := make(chan error, 1)
	go func() {
		<-gone
		closed <- l.Close()
	}()
	if _, err := os.Stdout.WriteString("serving " + path + "\n"); err != nil {
		return err
	}
	for {
		conn, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return <-closed
		}
		if err != nil {
			return err
		}
		if err := conn.Close(); err != nil {
			return err
		}
	}
}

// world is one data directory and one runtime directory.
type world struct {
	c    *qt.C
	exe  string
	data string
	env  []string
}

func newWorld(c *qt.C) *world {
	c.Helper()
	exe, err := os.Executable()
	c.Assert(err, qt.IsNil)
	// The default temp directory on macOS is too long for a socket path.
	rt, err := os.MkdirTemp("/tmp", "tl")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(rt), qt.IsNil) })
	data := filepath.Join(c.TempDir(), "data")
	env := []string{
		"TASKLINE_DATA_DIR=" + data, "TASKLINE_RUNTIME_DIR=" + rt,
		// A child of a test binary built with -cover warns on stderr
		// without a coverage directory; the tests compare stderr.
		"GOCOVERDIR=" + c.TempDir(),
	}
	return &world{c: c, exe: exe, data: data, env: env}
}

// childArgs returns the arguments that start mode with args.
func childArgs(mode string, args []string) []string {
	return append([]string{mode, strconv.Itoa(os.Getpid())}, args...)
}

// Limits of the waits for a child. A command can take more than a second
// with -race, whose runtime sleeps a second before exiting; a child that
// was signaled or killed ends sooner. A child that never ends fails the
// test instead of hanging it.
const (
	startTimeout = 30 * time.Second * testlimit.Scale
	stopTimeout  = 10 * time.Second * testlimit.Scale
)

// wait waits up to limit for p to exit and returns the result of Wait.
func wait(c *qt.C, p *procexec.Process, limit time.Duration) error {
	c.Helper()
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-p.Done():
		return p.Wait()
	case <-timer.C():
		c.Fatalf("process %d did not exit within %v", p.PID(), limit)
		return nil
	}
}

// run runs one taskline command to completion.
func (w *world) run(args ...string) (stdout, stderr string, code int) {
	w.c.Helper()
	return w.runWith(nil, args...)
}

// runWith is run with stdin as the command's standard input.
func (w *world) runWith(stdin io.Reader, args ...string) (stdout, stderr string, code int) {
	w.c.Helper()
	out, errOut := procexec.NewBuffer(1<<20), procexec.NewBuffer(1<<20)
	p, err := procexec.Start(w.c.Context(), procexec.Spec{
		Path: w.exe, Args: childArgs(mainArg, args), Env: w.env, Stdin: stdin, Stdout: out, Stderr: errOut,
	})
	w.c.Assert(err, qt.IsNil)
	err = wait(w.c, p, startTimeout)
	if ee, ok := errors.AsType[*procexec.ExitError](err); ok {
		return out.String(), errOut.String(), ee.Code
	}
	w.c.Assert(err, qt.IsNil)
	return out.String(), errOut.String(), 0
}

// ok runs a command that must succeed and returns its output.
func (w *world) ok(args ...string) string {
	w.c.Helper()
	out, errOut, code := w.run(args...)
	w.c.Assert(code, qt.Equals, 0, qt.Commentf("taskline %v: %s", args, errOut))
	return out
}

// proc is a started child that announced its socket.
type proc struct {
	c      *qt.C
	p      *procexec.Process
	socket string
	stderr *procexec.Buffer
}

// readyWriter reports the socket from the first "serving <socket>" line.
type readyWriter struct {
	mu    sync.Mutex
	buf   []byte
	ready chan string
	once  sync.Once
}

func (r *readyWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	if i := bytes.IndexByte(r.buf, '\n'); i >= 0 {
		line := string(r.buf[:i])
		if socket, ok := strings.CutPrefix(line, "serving "); ok {
			r.once.Do(func() { r.ready <- socket })
		}
	}
	return len(p), nil
}

// start starts a child mode and waits for its "serving <socket>" line.
func (w *world) start(mode string, args ...string) *proc {
	w.c.Helper()
	errOut := procexec.NewBuffer(1 << 20)
	p := w.startWith(errOut, mode, args...)
	p.stderr = errOut
	return p
}

// startWith is start with the child's stderr going to stderr.
func (w *world) startWith(stderr io.Writer, mode string, args ...string) *proc {
	w.c.Helper()
	rw := &readyWriter{ready: make(chan string, 1)}
	p, err := procexec.Start(w.c.Context(), procexec.Spec{
		Path: w.exe, Args: childArgs(mode, args), Env: w.env, Stdout: rw, Stderr: stderr,
	})
	w.c.Assert(err, qt.IsNil)
	w.c.Cleanup(func() {
		w.c.Check(p.Kill(), qt.IsNil)
		timer := clock.Real{}.NewTimer(stopTimeout)
		defer timer.Stop()
		select {
		case <-p.Done():
		case <-timer.C():
			w.c.Errorf("process %d is still running %v after it was killed", p.PID(), stopTimeout)
		}
	})
	timer := clock.Real{}.NewTimer(startTimeout)
	defer timer.Stop()
	select {
	case socket := <-rw.ready:
		return &proc{c: w.c, p: p, socket: socket}
	case <-p.Done():
		w.c.Fatalf("%s %v exited before serving: %v\n%s", mode, args, p.Wait(), captured(stderr))
	case <-timer.C():
		w.c.Fatalf("%s %v did not serve within %v\n%s", mode, args, startTimeout, captured(stderr))
	}
	return nil
}

// core starts `taskline core serve-local`.
func (w *world) core() *proc {
	w.c.Helper()
	return w.start(mainArg, "core", "serve-local")
}

// wait waits for a child that was told to stop.
func (p *proc) wait() error {
	p.c.Helper()
	return wait(p.c, p.p, stopTimeout)
}

// log returns what the child wrote to stderr, when that was captured.
func (p *proc) log() string {
	if p.stderr == nil {
		return ""
	}
	return p.stderr.String()
}

// served waits until the child has logged n times that it serves, checks
// that it logged no more, and returns its log. The core logs the line
// before it accepts a connection, but the test reads its stderr through a
// pipe, so a client can reach the core before the line arrives.
func (p *proc) served(n int) string {
	p.c.Helper()
	count := func() int { return strings.Count(p.log(), "msg=serving") }
	p.c.Assert(waitFor(p.c, startTimeout, func() bool { return count() >= n }), qt.IsTrue, qt.Commentf("%s", p.log()))
	log := p.log()
	p.c.Assert(strings.Count(log, "msg=serving"), qt.Equals, n, qt.Commentf("%s", log))
	return log
}

// captured returns what a buffer passed as a child's output holds.
func captured(w io.Writer) string {
	if s, ok := w.(fmt.Stringer); ok {
		return s.String()
	}
	return ""
}

// waitFor polls cond until it holds or limit passes, and reports whether
// it held.
func waitFor(c *qt.C, limit time.Duration, cond func() bool) bool {
	c.Helper()
	clk := clock.Real{}
	deadline := clk.Now().Add(limit)
	for !cond() {
		if !clk.Now().Before(deadline) {
			return false
		}
		c.Assert(clock.Sleep(c.Context(), clk, 10*time.Millisecond), qt.IsNil)
	}
	return true
}

// running reports whether the process is still alive.
func (p *proc) running() bool {
	select {
	case <-p.p.Done():
		return false
	default:
		return true
	}
}
