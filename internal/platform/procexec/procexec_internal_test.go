package procexec

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/testlimit"
)

// TestSignalAnExitedGroupBeforeTheReap is a white-box test. The state it
// needs, a group whose leader has exited but was not reaped, lasts only
// until the goroutine that Start runs calls wait, so the exported API cannot
// hold it open. Darwin answers a group signal in that state with EPERM.
func TestSignalAnExitedGroupBeforeTheReap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	exe, err := os.Executable()
	c.Assert(err, qt.IsNil)
	r, w, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	// The child is started without Start, so nothing reaps it behind the
	// test's back. "-procexec.child" is childFlag of the external test
	// package, whose TestMain runs the child modes.
	proc, err := os.StartProcess(exe, []string{exe, "-procexec.child", "exit", "0"}, &os.ProcAttr{
		Files: []*os.File{nil, w, nil},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(w.Close(), qt.IsNil)
	// The pipe reaches EOF when the child exits; a short pause lets the
	// kernel finish turning it into a zombie.
	_, err = io.Copy(io.Discard, r)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Close(), qt.IsNil)
	c.Assert(clock.Sleep(t.Context(), clock.Real{}, 100*time.Millisecond), qt.IsNil)

	p := &Process{cmd: &exec.Cmd{Process: proc}, done: make(chan struct{})}
	c.Assert(p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(p.Kill(), qt.IsNil)
	state, err := proc.Wait()
	c.Assert(err, qt.IsNil)
	c.Assert(state.Success(), qt.IsTrue, qt.Commentf("the child exited on its own before the signals: %v", state))
}

func (p *Process) hasExited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

// TestNoSignalBetweenTheExitAndTheReap is a white-box test. Between the
// leader's exit and the end of Wait, the exported API looks the same as
// before the exit, so only the flag shows that the package has stopped
// signaling. A grandchild that keeps stdout open holds Wait for waitDelay,
// which keeps that moment open long enough to look at.
func TestNoSignalBetweenTheExitAndTheReap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	exe, err := os.Executable()
	c.Assert(err, qt.IsNil)
	out := NewBuffer(64)
	// "orphan" is a child mode of the external test package's TestMain.
	p, err := Start(t.Context(), Spec{Path: exe, Args: []string{"-procexec.child", "orphan"}, Stdout: out})
	c.Assert(err, qt.IsNil)
	clk := clock.Real{}
	// A child built with -race sleeps a second before it exits.
	deadline := clk.Now().Add(5 * time.Second * testlimit.Scale)
	for !strings.HasSuffix(out.String(), "\n") && clk.Now().Before(deadline) {
		c.Assert(clock.Sleep(t.Context(), clk, 5*time.Millisecond), qt.IsNil)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(out.String()))
	c.Assert(err, qt.IsNil, qt.Commentf("the child reports its grandchild: %q", out.String()))
	c.Cleanup(func() {
		err := syscall.Kill(grandchild, syscall.SIGKILL)
		c.Check(err == nil || errors.Is(err, syscall.ESRCH), qt.IsTrue, qt.Commentf("%v", err))
		<-p.Done()
	})

	for !p.hasExited() && clk.Now().Before(deadline) {
		c.Assert(clock.Sleep(t.Context(), clk, 5*time.Millisecond), qt.IsNil)
	}
	select {
	case <-p.Done():
		c.Fatal("the exit was not seen before Wait returned")
	default:
	}
	c.Assert(p.hasExited(), qt.IsTrue, qt.Commentf("the exit is seen while Wait still copies the output"))

	// The grandchild is still in the group, but the group is no longer
	// signaled: had it been, the grandchild would die, close stdout and let
	// Wait return long before waitDelay.
	c.Assert(p.Kill(), qt.IsNil)
	timer := clk.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-p.Done():
		c.Fatal("Kill after the exit reached the group")
	case <-timer.C():
	}
}

// TestWaitDelay: a process that left a child with its output open costs a
// caller two seconds, not nothing and not a minute.
func TestWaitDelay(t *testing.T) {
	t.Parallel()
	qt.Assert(t, waitDelay(), qt.Equals, 2000*time.Millisecond)
}
