package main_test

import (
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/procexec"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func decode[T any](c *qt.C, s string) T {
	c.Helper()
	var v T
	c.Assert(json.Unmarshal([]byte(s), &v), qt.IsNil, qt.Commentf("%s", s))
	return v
}

type status struct {
	Running bool      `json:"running"`
	Socket  string    `json:"socket"`
	BuildID string    `json:"build_id"`
	PID     int       `json:"pid"`
	State   ipc.State `json:"state"`
}

// TestCommandLineThroughTheSocket starts the core as a subprocess and
// drives it with the CLI, as a person or a script would.
func TestCommandLineThroughTheSocket(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	c.Assert(w.ok("status"), qt.Equals, "not running\n")
	c.Assert(decode[status](c, w.ok("status", "--json")), qt.Equals, status{})
	_, errOut, code := w.run("task", "list")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "no core is running; start one with: taskline core serve-local")

	core := w.core()
	st := decode[status](c, w.ok("status", "--json"))
	c.Assert(st.Running, qt.IsTrue)
	c.Assert(st.Socket, qt.Equals, core.socket)
	c.Assert(st.PID, qt.Equals, core.p.PID())
	c.Assert(st.BuildID, qt.Matches, `sha256:[0-9a-f]{64}`)
	c.Assert(st.State, qt.Equals, ipc.StateRunning)
	c.Assert(w.ok("status"), qt.Equals, "running\nbuild: "+st.BuildID+"\nstate: running\nsocket: "+core.socket+"\n")

	first := decode[ipc.MutationResult](c, w.ok("task", "add", "--json", "Call", "the", "plumber", "--urgency", "high"))
	c.Assert(first.Outcome, qt.Equals, ipc.Outcome("applied"))
	c.Assert(first.Task.Title, qt.Equals, "Call the plumber")
	c.Assert(first.Task.Urgency, qt.Equals, ipc.Urgency("high"))
	second := w.ok("task", "add", "Заплатить за ёлку", "--excerpt", "Dvořák pays")
	c.Assert(second, qt.Matches, `[0-9a-f-]{36} open, revision 1 \(applied\)\n`)

	list := decode[ipc.ListTasksResult](c, w.ok("task", "list", "--json"))
	c.Assert(list.Tasks, qt.HasLen, 2)
	c.Assert(list.Tasks[0].ID, qt.Equals, first.Task.ID)
	c.Assert(list.Tasks[1].Title, qt.Equals, "Заплатить за ёлку")
	c.Assert(list.Tasks[1].Excerpt, qt.Equals, "Dvořák pays")
	text := w.ok("task", "list")
	c.Assert(text, qt.Matches, `ID +STATUS +REVISION +TITLE\n`+first.Task.ID+` +open +1 +Call the plumber\n.*Заплатить за ёлку\n`)

	page := w.ok("task", "list", "--limit", "1")
	c.Assert(page, qt.Matches, `(?s).*Call the plumber\nnext: \S+\n`)
	cursor := strings.TrimPrefix(strings.TrimSpace(page[strings.LastIndex(page, "next: "):]), "next: ")
	rest := decode[ipc.ListTasksResult](c, w.ok("task", "list", "--json", "--cursor", cursor))
	c.Assert(rest.Tasks, qt.HasLen, 1)
	c.Assert(rest.Tasks[0].Title, qt.Equals, "Заплатить за ёлку")
	all := decode[ipc.ListTasksResult](c, w.ok("task", "list", "--json", "--all", "--limit", "1"))
	c.Assert(all.Tasks, qt.HasLen, 2)
	c.Assert(all.NextCursor, qt.Equals, "")

	c.Assert(w.ok("task", "complete", first.Task.ID), qt.Equals, first.Task.ID+" completed, revision 1 (looked up) -> 2 (applied)\n")
	// The completion after revision 1 changed the status, which a
	// completion sets too, so the conflict names it.
	_, errOut, code = w.run("task", "complete", first.Task.ID, "--revision", "1")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals,
		"taskline: tasks.complete: expected revision 1, but the task is at revision 2 (revision_conflict)\n"+
			"changed since that revision: status\n")
	_, errOut, code = w.run("task", "complete", "00000000-0000-4000-8000-000000000000")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Equals, "taskline: tasks.get: the task 00000000-0000-4000-8000-000000000000 does not exist (not_found)\n")
	c.Assert(w.ok("task", "edit", "--revision", "2", "--pin", "--title", "Call the plumber today", first.Task.ID), qt.Equals,
		first.Task.ID+" completed, pinned, revision 2 -> 3 (applied)\n", qt.Commentf("a completed task can be edited"))

	// A retry with the same key returns the stored result; the same key
	// for a different request is refused.
	key := "5a5a5a5a-1111-4222-8333-444455556666"
	once := decode[ipc.MutationResult](c, w.ok("task", "add", "--json", "--idempotency-key", key, "Retried"))
	again := decode[ipc.MutationResult](c, w.ok("task", "add", "--json", "--idempotency-key", key, "Retried"))
	c.Assert(again.Task.ID, qt.Equals, once.Task.ID)
	c.Assert(again.Replayed, qt.IsTrue)
	_, errOut, code = w.run("task", "add", "--idempotency-key", key, "Something else")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "(idempotency_conflict)")
	_, errOut, code = w.run("task", "add", "   ")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "(validation_failed)")

	// SIGTERM drains and stops the core; the data survives a restart.
	c.Assert(core.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(core.wait(), qt.IsNil, qt.Commentf("%s", core.log()))
	_, err := os.Lstat(core.socket)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("a clean stop removes the socket"))
	c.Assert(w.ok("status"), qt.Equals, "not running\nsocket: "+core.socket+"\n")

	w.core()
	after := decode[ipc.ListTasksResult](c, w.ok("task", "list", "--json"))
	c.Assert(after.Tasks, qt.HasLen, 3)
	c.Assert(after.Tasks[0].Status, qt.Equals, ipc.Status("completed"))
	c.Assert(after.Tasks[0].Revision, qt.Equals, int64(3))
	c.Assert([]any{after.Tasks[0].Title, after.Tasks[0].Pinned}, qt.DeepEquals, []any{"Call the plumber today", true})
}

func TestSecondCoreDoesNotTakeOver(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	first := w.core()
	_, errOut, code := w.run("core", "serve-local")
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "taskline: a core is already running for the data directory "+w.data)
	c.Assert(first.running(), qt.IsTrue)
	w.ok("task", "add", "Still served by the first core")
	st := decode[status](c, w.ok("status", "--json"))
	c.Assert(st.PID, qt.Equals, first.p.PID())
}

func TestCoreRecoversAStaleSocketAfterKill(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	first := w.core()
	w.ok("task", "add", "Before the crash")
	c.Assert(first.p.Kill(), qt.IsNil)
	c.Assert(first.wait(), qt.ErrorMatches, "process ended by signal killed")
	_, err := os.Lstat(first.socket)
	c.Assert(err, qt.IsNil, qt.Commentf("kill -9 leaves the socket behind"))
	c.Assert(w.ok("status"), qt.Equals, "not running\nsocket: "+first.socket+"\n")

	second := w.core()
	c.Assert(second.socket, qt.Equals, first.socket)
	list := decode[ipc.ListTasksResult](c, w.ok("task", "list", "--json"))
	c.Assert(list.Tasks, qt.HasLen, 1)
	c.Assert(list.Tasks[0].Title, qt.Equals, "Before the crash")
}

// TestUnrelatedListenerIsNotKilled puts a process that is not a core on
// the socket path. The new core removes the path because the lock is free
// and the handshake fails, but it never signals that process.
func TestUnrelatedListenerIsNotKilled(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	// A first run creates the runtime directory; then it stops cleanly.
	first := w.core()
	c.Assert(first.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(first.wait(), qt.IsNil)

	squatter := w.start(dumbArg, first.socket)
	second := w.core()
	c.Assert(second.socket, qt.Equals, first.socket)
	w.ok("task", "add", "Served by the new core")
	c.Assert(second.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(second.wait(), qt.IsNil)
	c.Assert(squatter.running(), qt.IsTrue, qt.Commentf("the unrelated process is left alone"))
}

// TestSecondSignalEndsADrainingCore stops a core whose drain does not
// finish: the first SIGINT starts the drain, a later one ends the process.
func TestSecondSignalEndsADrainingCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	stuck := w.start(stuckArg, "core", "serve-local")
	c.Assert(stuck.p.Signal(syscall.SIGINT), qt.IsNil)
	c.Assert(waitFor(c, stopTimeout, func() bool { return strings.Contains(stuck.log(), "draining") }), qt.IsTrue,
		qt.Commentf("the first signal starts the drain: %s", stuck.log()))
	c.Assert(stuck.running(), qt.IsTrue, qt.Commentf("the first signal does not end the process"))

	// The default action returns just after the drain begins, so the
	// signal repeats until it ends the process.
	ended := waitFor(c, stopTimeout, func() bool {
		c.Assert(stuck.p.Signal(syscall.SIGINT), qt.IsNil)
		return !stuck.running()
	})
	c.Assert(ended, qt.IsTrue, qt.Commentf("a second signal must end a draining core"))
	err := stuck.wait()
	ee, ok := errors.AsType[*procexec.ExitError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ee.Signal, qt.Equals, syscall.SIGINT)
}

// TestCoreSurvivesAClosedStderr gives the core a stderr that nobody reads.
// Its log lines are lost, but it serves and drains as usual instead of
// dying of SIGPIPE at the first one.
func TestCoreSurvivesAClosedStderr(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)

	r, wr, err := os.Pipe()
	c.Assert(err, qt.IsNil)
	c.Assert(r.Close(), qt.IsNil)
	c.Cleanup(func() { c.Check(wr.Close(), qt.IsNil) })
	core := w.startWith(wr, mainArg, "core", "serve-local")
	w.ok("task", "add", "Logged nowhere")
	c.Assert(core.p.Signal(syscall.SIGTERM), qt.IsNil)
	c.Assert(core.wait(), qt.IsNil)
}

// TestChildrenStopWithoutTheTestBinary starts each child mode with a test
// binary process ID that is not its parent, which is what a child sees
// once the test binary is gone. Each must end on its own.
func TestChildrenStopWithoutTheTestBinary(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{mainArg, "core", "serve-local"},
		{stuckArg, "core", "serve-local"},
		{dumbArg, "dumb.sock"},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			w := newWorld(c)

			// Process 1 is never the parent of a process the test starts.
			// The working directory keeps the relative socket path short.
			argv := append([]string{args[0], "1"}, args[1:]...)
			p, err := procexec.Start(c.Context(), procexec.Spec{Path: w.exe, Args: argv, Env: w.env, Dir: c.TempDir()})
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(p.Kill(), qt.IsNil) })
			timer := clock.Real{}.NewTimer(stopTimeout)
			defer timer.Stop()
			select {
			case <-p.Done():
			case <-timer.C():
				c.Fatalf("%v kept running without the test binary", args)
			}
		})
	}
}
