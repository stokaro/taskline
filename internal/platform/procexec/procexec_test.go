package procexec_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/testlimit"
)

// childFlag makes the test binary act as a child process; see childMain.
const childFlag = "-procexec.child"

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == childFlag {
		os.Exit(childMain(os.Args[2], os.Args[3:]))
	}
	os.Exit(m.Run())
}

// childMain implements the behaviors the tests start as child processes and
// returns the exit status. Status 2 reports a broken test setup.
func childMain(mode string, args []string) int {
	if mode == "exit" {
		code, err := strconv.Atoi(args[0])
		if err != nil {
			return 2
		}
		return code
	}
	if err := runChild(mode, args); err != nil {
		return 2
	}
	return 0
}

func runChild(mode string, args []string) error {
	switch mode {
	case "env":
		var b strings.Builder
		for _, name := range args {
			v, ok := config.OS().Lookup(name)
			b.WriteString(name + "=" + v + " set=" + strconv.FormatBool(ok) + "\n")
		}
		return writeOut(b.String())
	case "write":
		n, err := strconv.Atoi(args[0])
		if err != nil {
			return err
		}
		return writeOut(strings.Repeat("x", n))
	case "block":
		return blockUntilSignaled("ready\n", testGone(testPID(args)))
	case "quiet":
		return blockUntilSignaled("", testGone(testPID(args)))
	case "grandchild":
		// The grandchild stays in this process's group on purpose: the test
		// checks that killing the group reaches it. It shares stdout, so
		// the test sees end of file only once both processes are gone.
		pid, err := startGrandchild()
		if err != nil {
			return err
		}
		return blockUntilSignaled(strconv.Itoa(pid)+"\n", testGone(os.Getppid()))
	case "pid", "replace", "replace-fail":
		return runReplace(mode, args)
	case "orphan":
		// Like grandchild, but this process exits at once and leaves the
		// grandchild holding stdout.
		pid, err := startGrandchild()
		if err != nil {
			return err
		}
		return writeOut(strconv.Itoa(pid) + "\n")
	}
	return errors.New("unknown child mode " + mode)
}

// runReplace implements the child modes of the Replace tests.
func runReplace(mode string, args []string) error {
	switch mode {
	case "pid":
		return writeOut(strconv.Itoa(os.Getpid()))
	case "replace":
		// Replace this process with the test binary in the mode args name.
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return procexec.Replace(exe, append([]string{exe, childFlag}, args...), []string{"TASKLINE_PROBE=replaced"})
	}
	err := procexec.Replace(args[0], args, nil)
	if err == nil {
		return errors.New("replace returned without an error")
	}
	return writeOut(err.Error() + " not-replaced=" + strconv.FormatBool(errors.Is(err, procexec.ErrNotReplaced)))
}

// startGrandchild starts a quiet child of this process in its process
// group, sharing its stdout, and returns the process ID.
func startGrandchild() (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	argv := []string{self, childFlag, "quiet", strconv.Itoa(os.Getppid())}
	p, err := os.StartProcess(self, argv, &os.ProcAttr{Files: []*os.File{nil, os.Stdout, nil}})
	if err != nil {
		return 0, err
	}
	return p.Pid, nil
}

// testPID returns the process ID of the test binary: the argument when the
// child was started by another child, otherwise the parent.
func testPID(args []string) int {
	if len(args) > 0 {
		if pid, err := strconv.Atoi(args[0]); err == nil {
			return pid
		}
	}
	return os.Getppid()
}

// testGone returns a channel that is closed once the test process is gone,
// so a child of a test binary that crashed or was killed on a timeout does
// not keep running. It watches the test process, not the parent, because
// the group test kills the parent of the grandchild on purpose.
func testGone(pid int) <-chan struct{} {
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		clk := clock.Real{}
		for syscall.Kill(pid, 0) == nil {
			if clock.Sleep(context.Background(), clk, 50*time.Millisecond) != nil {
				return
			}
		}
	}()
	return gone
}

func writeOut(s string) error {
	_, err := os.Stdout.WriteString(s)
	return err
}

// blockUntilSignaled installs a SIGTERM handler, writes ready to stdout and
// waits for the signal, or until the test process is gone.
func blockUntilSignaled(ready string, testGone <-chan struct{}) error {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	if ready != "" {
		if err := writeOut(ready); err != nil {
			return err
		}
	}
	select {
	case <-ch:
		return nil
	case <-testGone:
		return errors.New("the test process is gone")
	}
}

func self(c *qt.C) string {
	c.Helper()
	path, err := os.Executable()
	c.Assert(err, qt.IsNil)
	return path
}

// waitLimit bounds every wait for a child. A child that a signal did not
// reach then fails its test instead of hanging the package.
const waitLimit = 3 * time.Second * testlimit.Scale

// wait waits for p to exit and returns the result of Wait.
func wait(c *qt.C, p *procexec.Process) error {
	c.Helper()
	timer := clock.Real{}.NewTimer(waitLimit)
	defer timer.Stop()
	select {
	case <-p.Done():
		return p.Wait()
	case <-timer.C():
		c.Fatalf("process %d did not exit within %v", p.PID(), waitLimit)
		return nil
	}
}

func TestExitStatus(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 1, 7} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "exit", strconv.Itoa(code)}})
			c.Assert(err, qt.IsNil)
			err = wait(c, p)
			if code == 0 {
				c.Assert(err, qt.IsNil)
				return
			}
			var ee *procexec.ExitError
			c.Assert(errors.As(err, &ee), qt.IsTrue)
			c.Assert(ee.Code, qt.Equals, code)
			c.Assert(ee.Signal, qt.Equals, syscall.Signal(0))
			c.Assert(ee.Error(), qt.Equals, "process exited with status "+strconv.Itoa(code))
		})
	}
}

func TestEnvironmentIsNotInherited(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	out := procexec.NewBuffer(1 << 16)
	p, err := procexec.Start(t.Context(), procexec.Spec{
		Path:   self(c),
		Args:   []string{childFlag, "env", "TASKLINE_PROBE", "HOME", "PATH"},
		Env:    []string{"TASKLINE_PROBE=1"},
		Stdout: out,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p), qt.IsNil)
	c.Assert(out.String(), qt.Equals, "TASKLINE_PROBE=1 set=true\nHOME= set=false\nPATH= set=false\n")
}

func TestRelativePathIsRefused(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := procexec.Start(t.Context(), procexec.Spec{Path: "taskline"})
	c.Assert(err, qt.ErrorMatches, `start a child process: the executable path is not absolute: taskline`)
}

func TestReplaceKeepsTheProcess(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want func(pid int) string
	}{{
		name: "same process ID",
		args: []string{"pid"},
		want: strconv.Itoa,
	}, {
		name: "explicit environment",
		args: []string{"env", "TASKLINE_PROBE", "TASKLINE_PARENT"},
		want: func(int) string { return "TASKLINE_PROBE=replaced set=true\nTASKLINE_PARENT= set=false\n" },
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			out := procexec.NewBuffer(1 << 16)
			p, err := procexec.Start(t.Context(), procexec.Spec{
				Path: self(c), Args: append([]string{childFlag, "replace"}, tc.args...), Env: []string{"TASKLINE_PARENT=1"}, Stdout: out,
			})
			c.Assert(err, qt.IsNil)
			c.Assert(wait(c, p), qt.IsNil)
			c.Assert(out.String(), qt.Equals, tc.want(p.PID()))
		})
	}
}

func TestReplaceFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	err := procexec.Replace("taskline", []string{"taskline"}, nil)
	c.Assert(err, qt.ErrorMatches, "replace the process: the executable path is not absolute: taskline")
	c.Assert(err, qt.ErrorIs, procexec.ErrNotReplaced)
	missing := filepath.Join(t.TempDir(), "missing")
	err = procexec.Replace(missing, []string{missing}, nil)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	c.Assert(err, qt.ErrorIs, procexec.ErrNotReplaced)
	c.Assert(err, qt.ErrorMatches, "replace the process with "+regexp.QuoteMeta(missing)+": stat .*: no such file or directory")

	// A failed exec returns; it runs in a child all the same, so a bug
	// cannot replace the test binary.
	file := filepath.Join(t.TempDir(), "not-executable")
	c.Assert(os.WriteFile(file, []byte("#!/bin/sh\n"), 0o600), qt.IsNil)
	out := procexec.NewBuffer(1 << 16)
	p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "replace-fail", file}, Stdout: out})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p), qt.IsNil)
	c.Assert(out.String(), qt.Equals, "replace the process with "+file+": permission denied not-replaced=false")
}

func TestMissingExecutable(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, err := procexec.Start(t.Context(), procexec.Spec{Path: "/nonexistent/taskline-probe"})
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
}

func TestKillReachesTheWholeGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	// An *os.File goes to the child as is, so both processes hold the
	// write end and nothing in this process copies from it.
	r, w, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(r.Close(), qt.IsNil) })
	p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "grandchild"}, Stdout: w})
	c.Assert(err, qt.IsNil)
	c.Assert(w.Close(), qt.IsNil)
	stdout := bufio.NewReader(r)
	line, err := stdout.ReadString('\n')
	c.Assert(err, qt.IsNil)
	grandchild, err := strconv.Atoi(strings.TrimSpace(line))
	c.Assert(err, qt.IsNil)
	c.Assert(syscall.Kill(grandchild, 0), qt.IsNil, qt.Commentf("the grandchild must be running before the kill"))
	gone := false
	c.Cleanup(func() {
		// A failed test must not leave the grandchild running.
		if !gone {
			c.Check(syscall.Kill(grandchild, syscall.SIGKILL), qt.IsNil)
		}
	})

	c.Assert(p.Kill(), qt.IsNil)
	var ee *procexec.ExitError
	c.Assert(errors.As(wait(c, p), &ee), qt.IsTrue)
	c.Assert(ee.Signal, qt.Equals, syscall.SIGKILL)
	c.Assert(ee.Code, qt.Equals, -1)
	c.Assert(ee.Error(), qt.Equals, "process ended by signal killed")

	// SIGKILL ends both processes at once, and the kernel closes the pipe
	// as each exits. A grandchild the kill missed keeps it open; the
	// deadline turns that into a failure instead of a hang.
	c.Assert(r.SetReadDeadline(clock.Real{}.Now().Add(time.Second*testlimit.Scale)), qt.IsNil)
	_, err = stdout.ReadByte()
	c.Assert(err, qt.ErrorIs, io.EOF, qt.Commentf("the grandchild still holds stdout"))
	waitGone(c, grandchild)
	gone = true
}

func TestSignalAfterExitIsANoOp(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "exit", "0"}})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p), qt.IsNil)
	c.Assert(p.Kill(), qt.IsNil)
	c.Assert(p.Signal(syscall.SIGTERM), qt.IsNil)
}

func TestSignalTerminatesGracefully(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	stdout, w := io.Pipe()
	p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "block"}, Stdout: w})
	c.Assert(err, qt.IsNil)
	c.Assert(p.PID() > 0, qt.IsTrue)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	c.Assert(err, qt.IsNil)
	c.Assert(line, qt.Equals, "ready\n", qt.Commentf("the child has installed its SIGTERM handler"))
	c.Assert(p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(wait(c, p), qt.IsNil, qt.Commentf("the child handles SIGTERM and exits with status zero"))
	c.Check(w.Close(), qt.IsNil)
}

func TestContextCancellationKills(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	ctx, cancel := context.WithCancel(t.Context())
	p, err := procexec.Start(ctx, procexec.Spec{Path: self(c), Args: []string{childFlag, "block"}})
	c.Assert(err, qt.IsNil)
	cancel()
	var ee *procexec.ExitError
	c.Assert(errors.As(wait(c, p), &ee), qt.IsTrue)
	c.Assert(ee.Signal, qt.Equals, syscall.SIGKILL)
}

func TestBufferKeepsOnlyTheLimit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	out := procexec.NewBuffer(10)
	p, err := procexec.Start(t.Context(), procexec.Spec{Path: self(c), Args: []string{childFlag, "write", "25"}, Stdout: out})
	c.Assert(err, qt.IsNil)
	c.Assert(wait(c, p), qt.IsNil)
	c.Assert(out.String(), qt.Equals, strings.Repeat("x", 10))
	c.Assert(out.Dropped(), qt.Equals, int64(15))
}

func TestBufferWrites(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	b := procexec.NewBuffer(4)
	n, err := b.Write([]byte("ab"))
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 2)
	n, err = b.Write([]byte("cdef"))
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, 4, qt.Commentf("a write always reports the full length so the writer keeps going"))
	c.Assert(b.String(), qt.Equals, "abcd")
	c.Assert(b.Dropped(), qt.Equals, int64(2))

	neg := procexec.NewBuffer(-1)
	_, err = neg.Write([]byte("x"))
	c.Assert(err, qt.IsNil)
	c.Assert(neg.String(), qt.Equals, "")
	c.Assert(neg.Dropped(), qt.Equals, int64(1))
}

func waitGone(c *qt.C, pid int) {
	c.Helper()
	clk := clock.Real{}
	deadline := clk.Now().Add(10 * time.Second * testlimit.Scale)
	for clk.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		c.Assert(clock.Sleep(c.Context(), clk, 20*time.Millisecond), qt.IsNil)
	}
	c.Fatalf("process %d is still running after its group was killed", pid)
}
