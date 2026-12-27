// Package procexec starts child processes and replaces the image of this
// one. It is the only package allowed to import os/exec (internal/archtest),
// so every child process gets the same treatment: an explicit argv with no
// shell, an explicit environment with nothing inherited, its own process
// group so that it and its descendants can be stopped together while it
// runs, and output captured into bounded buffers. [Replace] is the one exec
// in place, with the same explicit argv and environment.
package procexec

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/go-extras/errx"
)

// waitDelay bounds how long Wait keeps copying output after the process has
// exited, for the case where a descendant still holds the pipes open.
func waitDelay() time.Duration { return 2 * time.Second }

// Spec describes a child process.
type Spec struct {
	// Path is the absolute path of the executable. It is run directly; no
	// shell and no PATH lookup is involved.
	Path string
	// Args are the arguments after argv[0], which is always Path.
	Args []string
	// Env is the complete environment of the child. Nothing is inherited
	// from the parent, so a nil Env starts the child with no environment.
	Env []string
	// Dir is the working directory; empty means the parent's.
	Dir string
	// Stdin is the child's standard input; nil means no input.
	Stdin io.Reader
	// Stdout and Stderr receive the child's output; nil discards it.
	Stdout, Stderr io.Writer
}

// Process is a started child process.
type Process struct {
	cmd  *exec.Cmd
	done chan struct{}
	// mu orders signals against the exit. The reaper sets exited under mu
	// once the process has exited and before it is reaped, while the exited
	// leader still holds its process and group IDs, so a signal never goes
	// to a group ID that a new process could have taken.
	mu     sync.Mutex
	exited bool
	err    error
}

// Start starts the process described by s. Canceling ctx kills the
// process group.
func Start(ctx context.Context, s Spec) (*Process, error) {
	if !filepath.IsAbs(s.Path) {
		return nil, errx.Wrap("start a child process", errors.New("the executable path is not absolute: "+s.Path))
	}
	// The executable path and arguments come from the caller by design: this
	// package is the single audited place that starts programs.
	cmd := exec.CommandContext(ctx, s.Path, s.Args...) // #nosec G204 -- the sanctioned process starter; argv is explicit and no shell is used
	cmd.Env = append([]string{}, s.Env...)
	cmd.Dir = s.Dir
	cmd.Stdin = s.Stdin
	cmd.Stdout = s.Stdout
	cmd.Stderr = s.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay()

	p := &Process{cmd: cmd, done: make(chan struct{})}
	cmd.Cancel = p.Kill
	if err := cmd.Start(); err != nil {
		return nil, errx.Wrap("start "+filepath.Base(s.Path), err)
	}
	go p.reap()
	return p, nil
}

// ErrNotReplaced classifies a [Replace] that refused before the exec:
// this process is unchanged and can go on.
var ErrNotReplaced = errx.NewSentinel("the process was not replaced")

// Replace replaces the image of this process with the executable at path,
// with the arguments args (args[0] included) and the complete environment
// env, as execve(2) does: the process ID, the parent and every descriptor
// without close-on-exec stay, and everything else of this process ends. It
// returns only when it fails. A relative or missing path is refused before
// the exec, with an error classified [ErrNotReplaced]. A failed exec
// leaves this process with the limit on open files it started with, not
// the one the Go runtime raised it to (syscall.Exec), so after any other
// error the process should exit. The local core uses Replace to hand off
// to the binary at its launch path (docs/architecture.md §5).
func Replace(path string, args, env []string) error {
	if !filepath.IsAbs(path) {
		return errx.Wrap("replace the process", errors.New("the executable path is not absolute: "+path), ErrNotReplaced)
	}
	what := "replace the process with " + path
	if _, err := os.Stat(path); err != nil {
		return errx.Wrap(what, err, ErrNotReplaced)
	}
	// The path and arguments come from the caller by design, as in Start:
	// this package is the single audited place that runs programs.
	err := syscall.Exec(path, args, env) // #nosec G204 -- the sanctioned exec in place; argv is explicit and no shell is used
	return errx.Wrap(what, err)
}

// reap waits for the process. Wait reaps it first and then may keep
// copying output for up to waitDelay, so the exit is observed before Wait
// starts. When the platform cannot report the exit without reaping (it is
// out of descriptors, for one), exited is set only after Wait, and a signal
// in between can reach a group whose ID was freed.
func (p *Process) reap() {
	if awaitExit(p.cmd.Process.Pid) == nil {
		p.markExited()
	}
	err := p.cmd.Wait()
	p.mu.Lock()
	p.exited = true
	p.err = err
	p.mu.Unlock()
	close(p.done)
}

func (p *Process) markExited() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exited = true
}

// PID returns the process ID, which is also its process group ID.
func (p *Process) PID() int { return p.cmd.Process.Pid }

// Done returns a channel that is closed once the process has exited and was
// reaped.
func (p *Process) Done() <-chan struct{} { return p.done }

// Wait waits for the process to exit. It returns nil for a zero exit status
// and an [*ExitError] for any other termination.
func (p *Process) Wait() error {
	<-p.done
	return exitError(p.err)
}

// Kill sends SIGKILL to the process group. It does nothing once the process
// has exited; see [Process.Signal].
func (p *Process) Kill() error { return p.Signal(syscall.SIGKILL) }

// Signal sends sig to the process group. It does nothing once the process
// has exited, even when descendants that it started live on in its group:
// from the exit on, the group can empty and its ID pass to an unrelated
// process, so the package no longer addresses it.
func (p *Process) Signal(sig syscall.Signal) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited {
		return nil
	}
	pid := p.cmd.Process.Pid
	err := syscall.Kill(-pid, sig)
	if errors.Is(err, syscall.EPERM) {
		// Darwin refuses to signal a group whose members have all exited
		// but are not reaped yet, which is the moment between the exit and
		// the reaper's wait. The leader itself can still be signaled then.
		// If it is alive, it gets the signal; a group member that the group
		// signal could not reach is not one this package started.
		err = syscall.Kill(pid, sig)
	}
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

// ExitError reports a process that did not exit with status zero.
type ExitError struct {
	// Code is the exit status, or -1 when the process was ended by a signal.
	Code int
	// Signal is the signal that ended the process, or zero.
	Signal syscall.Signal
}

// Error describes the termination.
func (e *ExitError) Error() string {
	if e.Signal != 0 {
		return "process ended by signal " + e.Signal.String()
	}
	return "process exited with status " + strconv.Itoa(e.Code)
}

func exitError(err error) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return err
	}
	status, ok := ee.Sys().(syscall.WaitStatus)
	if ok && status.Signaled() {
		return &ExitError{Code: -1, Signal: status.Signal()}
	}
	return &ExitError{Code: ee.ExitCode()}
}

// Buffer is an io.Writer that keeps at most a fixed number of bytes and
// counts the rest, so a chatty child cannot exhaust memory. It is safe for
// concurrent use.
type Buffer struct {
	mu      sync.Mutex
	limit   int
	buf     bytes.Buffer
	dropped int64
}

// NewBuffer returns a Buffer that keeps the first limit bytes written to it.
func NewBuffer(limit int) *Buffer { return &Buffer{limit: max(limit, 0)} }

// Write keeps what fits under the limit and always reports len(b) written.
func (b *Buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.limit - b.buf.Len()
	keep := min(room, len(p))
	b.buf.Write(p[:keep])
	b.dropped += int64(len(p) - keep)
	return len(p), nil
}

// String returns the kept bytes.
func (b *Buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Dropped returns how many bytes did not fit.
func (b *Buffer) Dropped() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}
