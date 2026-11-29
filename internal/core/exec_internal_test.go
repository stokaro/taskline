package core

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
)

// TestExecTargetClosesTheLockOnExecWhenTheExecFails is a white-box test:
// after a failed exec, ServeLocal closes the lock right after execTarget
// returns and releases syscall.ForkLock, so a child forked in between is
// the only thing that could tell, and only by chance. So the test calls
// execTarget, which must return with close-on-exec set again, whatever
// the exec's error.
func TestExecTargetClosesTheLockOnExecWhenTheExecFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		err         error
		notExecuted bool
	}{
		{name: "refused before the exec", err: errx.Classify(errors.New("refused"), procexec.ErrNotReplaced), notExecuted: true},
		{name: "failed exec", err: errors.New("exec failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			dir := c.TempDir()
			path := filepath.Join(dir, "taskline")
			c.Assert(os.WriteFile(path, []byte(tc.name), 0o600), qt.IsNil)
			id, err := buildinfo.IDOf(path)
			c.Assert(err, qt.IsNil)
			lock, err := runtime.TryLock(filepath.Join(dir, "core.lock"))
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })

			lockFD, inheritable := -1, false
			opts := Options{Logger: slog.New(slog.DiscardHandler), Handoff: Handoff{
				Path:    path,
				Args:    []string{path},
				Environ: func(fd int) []string { lockFD = fd; return nil },
				Exec: func(string, []string, []string) error {
					flags, ferr := unix.FcntlInt(uintptr(lockFD), unix.F_GETFD, 0)
					inheritable = ferr == nil && flags&unix.FD_CLOEXEC == 0
					return tc.err
				},
			}}
			err = execTarget(c.Context(), opts, lock, id)
			c.Assert(err, qt.ErrorIs, tc.err)
			c.Assert(errors.Is(err, errNotExecuted), qt.Equals, tc.notExecuted)
			c.Assert(inheritable, qt.IsTrue, qt.Commentf("the exec gets the lock"))
			flags, err := unix.FcntlInt(uintptr(lockFD), unix.F_GETFD, 0)
			c.Assert(err, qt.IsNil)
			c.Assert(flags&unix.FD_CLOEXEC, qt.Not(qt.Equals), 0, qt.Commentf("a child forked after the failed exec would keep the lock"))
		})
	}
}

// TestExecTargetDoesNotResumeWithAnInheritableLock: when close-on-exec
// cannot be set again after an exec that did not run, the lock descriptor
// could reach every child the core starts, so the core must exit rather
// than serve again. A released lock makes CloseOnExec fail; the test is
// white-box for the reason above.
func TestExecTargetDoesNotResumeWithAnInheritableLock(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	path := filepath.Join(dir, "taskline")
	c.Assert(os.WriteFile(path, []byte("build"), 0o600), qt.IsNil)
	id, err := buildinfo.IDOf(path)
	c.Assert(err, qt.IsNil)
	lock, err := runtime.TryLock(filepath.Join(dir, "core.lock"))
	c.Assert(err, qt.IsNil)

	refused := errx.Classify(errors.New("refused"), procexec.ErrNotReplaced)
	opts := Options{Logger: slog.New(slog.DiscardHandler), Handoff: Handoff{
		Path:    path,
		Args:    []string{path},
		Environ: func(int) []string { return nil },
		Exec: func(string, []string, []string) error {
			c.Check(lock.Release(), qt.IsNil)
			return refused
		},
	}}
	err = execTarget(c.Context(), opts, lock, id)
	c.Assert(err, qt.ErrorIs, refused)
	c.Assert(err, qt.ErrorMatches, `(?s)refused\nclose the lock on exec: .*`)
	c.Assert(errors.Is(err, errNotExecuted), qt.IsFalse, qt.Commentf("the core would serve again"))
}

// TestModuleVersion is a white-box test: the build info of a test binary
// decides by itself which branch moduleVersion takes, so only a call with
// chosen build info checks both.
func TestModuleVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bi   *debug.BuildInfo
		want string
	}{
		{"no build info", nil, "(devel)"},
		{"no module version", &debug.BuildInfo{}, "(devel)"},
		{"a module version", &debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}}, "v1.2.3"},
	} {
		qt.Check(t, moduleVersion(tc.bi), qt.Equals, tc.want, qt.Commentf("%s", tc.name))
	}
}
