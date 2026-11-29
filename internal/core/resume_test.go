package core_test

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	"golang.org/x/sys/unix"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestServeLocalServesAgainWhenTheHandoffStopsBeforeTheExec: once the
// core has drained, it hashes the binary at the launch path again right
// before the exec. When the file changed during the drain or is gone, or
// the exec is refused before it runs, the process is unchanged: the core
// keeps the lock and serves the running build again, and maintenance can
// begin again. The launch path stand-in changes itself while the core
// checks it, after the core hashed it.
func TestServeLocalServesAgainWhenTheHandoffStopsBeforeTheExec(t *testing.T) {
	t.Parallel()
	refused := errx.Wrap("replace the process with /opt/taskline", syscall.ENOENT, procexec.ErrNotReplaced)
	tests := []struct {
		name    string
		prelude string
		execErr error
		log     string
		execs   int
	}{{
		name:    "the binary changed",
		prelude: `echo '# rebuilt' >>"$0"`,
		log: `error="the binary at .*/taskline is build sha256:[0-9a-f]{64}, not build sha256:[0-9a-f]{64}, ` +
			`which was checked; it changed during the drain"`,
	}, {
		name:    "the binary is gone",
		prelude: `/bin/rm "$0"`,
		log:     `error="check the binary at .*/taskline before the exec: open the executable: .*no such file or directory"`,
	}, {
		name:    "the exec is refused",
		execErr: refused,
		log:     `error="replace the process with /opt/taskline: no such file or directory"`,
		execs:   1,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			lp := newLaunchPath(c, tc.prelude)
			lp.reports(c, lp.id, 1, schemaHead(c))
			maint := new(core.Maintenance)
			h := startHandoff(c, lp.path, func(opts *core.Options) { opts.Maintenance = maint })
			if tc.execErr != nil {
				h.execErr = tc.execErr
			}
			r, err := drain(c, h.socket)
			c.Assert(err, qt.IsNil)
			c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: lp.id})

			timer := clock.Real{}.NewTimer(10 * time.Second * testlimit.Scale)
			defer timer.Stop()
			select {
			case socket := <-h.ready:
				c.Assert(socket, qt.Equals, h.socket)
			case serr := <-h.done:
				h.done <- serr
				c.Fatalf("ServeLocal returned instead of serving again: %v", serr)
			case <-timer.C():
				c.Fatal("the core did not serve again")
			}
			cl := dial(c, h.socket)
			c.Assert(cl.Hello().Server.BuildID, qt.Equals, buildID, qt.Commentf("the running build serves"))
			c.Assert(cl.Hello().State, qt.Equals, ipc.StateRunning)
			_, err = runtime.ReadMarker(h.layout)
			c.Assert(err, qt.ErrorIs, runtime.ErrNotFound)
			_, err = runtime.TryLock(h.layout.Lock)
			c.Assert(err, qt.ErrorIs, runtime.ErrLocked, qt.Commentf("the core kept the lock"))
			end, err := maint.Begin()
			c.Assert(err, qt.IsNil, qt.Commentf("maintenance can begin again"))
			end()
			log := h.log.String()
			c.Assert(log, qt.Contains, `level=WARN msg="did not hand off; serving the running build again" path=`+lp.path)
			c.Assert(regexp.MustCompile(tc.log).MatchString(log), qt.IsTrue, qt.Commentf("%s", log))

			calls := h.calls()
			c.Assert(calls, qt.HasLen, tc.execs)
			for _, call := range calls {
				// The descriptor passed to the refused exec is the lock's.
				fd := lockFD(c, call.env)
				flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
				c.Assert(err, qt.IsNil)
				c.Assert(flags&unix.FD_CLOEXEC, qt.Not(qt.Equals), 0, qt.Commentf("the kept lock does not leak into a child"))
			}
		})
	}
}

// lockFD returns the lock descriptor that the stand-in environment env
// passes to the new image.
func lockFD(c *qt.C, env []string) int {
	c.Helper()
	fd, err := strconv.Atoi(strings.TrimPrefix(env[0], config.EnvHandoffLockFD+"="))
	c.Assert(err, qt.IsNil)
	return fd
}

func TestServeLocalNeedsTheWholeHandoff(t *testing.T) {
	t.Parallel()
	environ := func(int) []string { return nil }
	exec := func(string, []string, []string) error { return errors.New("not reached") }
	for _, tc := range []struct {
		name string
		h    core.Handoff
	}{
		{name: "no arguments", h: core.Handoff{Path: "/opt/taskline", Environ: environ, Exec: exec}},
		{name: "no environment", h: core.Handoff{Path: "/opt/taskline", Args: []string{"taskline"}, Exec: exec}},
		{name: "no exec", h: core.Handoff{Path: "/opt/taskline", Args: []string{"taskline"}, Environ: environ}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			err := refusedStart(c, core.Options{Paths: paths(c), Handoff: tc.h})
			c.Assert(err, qt.ErrorMatches, "the handoff to /opt/taskline needs the arguments, the environment and the exec of the new image")
		})
	}
}

// TestServeLocalReportsALockThatProbesHold: probes that hold the lock for
// longer than a starting core waits are not a running core.
func TestServeLocalReportsALockThatProbesHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		p := paths(c)
		l, fd := inheritedLock(c, p)
		c.Assert(syscall.Flock(fd, syscall.LOCK_SH), qt.IsNil)
		c.Cleanup(func() { c.Check(syscall.Close(fd), qt.IsNil) })

		err := refusedStart(c, core.Options{Paths: p})
		c.Assert(err, qt.ErrorIs, runtime.ErrProbed)
		c.Assert(errors.Is(err, core.ErrAlreadyRunning), qt.IsFalse)
		c.Assert(err, qt.ErrorMatches, "the lock "+regexp.QuoteMeta(l.Lock)+" stayed held by probes for 2s")
	})
}
