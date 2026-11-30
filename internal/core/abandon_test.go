package core_test

import (
	"context"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/testlimit"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// grace is the drain grace of the cores that these tests stop with a
// command that never ends. It is a duration the core must honor, so it is
// not scaled.
const grace = 300 * time.Millisecond

// stopLimit bounds how long a stop or a handoff may take past the grace:
// closing the store and, for a handoff, checking the binary again.
const stopLimit = grace + 5*time.Second*testlimit.Scale

// stuckStore holds the first local request's write transaction after
// arm, once its command has written, until the test ends. It ignores
// cancellation to simulate a command that never returns.
type stuckStore struct {
	application.Store
	armed   atomic.Bool
	entered chan context.Context
	release chan struct{}
}

// stuckStoreOf sets opts up to run its commands on a stuckStore, which it
// returns.
func stuckStoreOf(c *qt.C, opts *core.Options) *stuckStore {
	s := &stuckStore{entered: make(chan context.Context, 1), release: make(chan struct{})}
	c.Cleanup(func() { close(s.release) })
	core.WrapStore(opts, func(inner application.Store) application.Store {
		s.Store = inner
		return s
	})
	return s
}

func (s *stuckStore) arm() { s.armed.Store(true) }

func (s *stuckStore) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	// Local requests have a positive sequence. Background writes such
	// as a source scan use the reserved zero sequence.
	_, seq, localRequest := strings.Cut(application.RequestID(ctx), "-")
	if !localRequest || strings.HasPrefix(seq, "0") || !s.armed.CompareAndSwap(true, false) {
		return s.Store.Update(ctx, fn)
	}
	return s.Store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		s.entered <- ctx
		<-s.release
		return nil
	})
}

// receive returns the next value of ch, or fails the test when none comes
// within limit.
func receive[T any](c *qt.C, ch <-chan T, limit time.Duration, msg string) T {
	c.Helper()
	timer := clock.Real{}.NewTimer(limit)
	defer timer.Stop()
	select {
	case v := <-ch:
		return v
	case <-timer.C():
		c.Fatal(msg)
		var zero T
		return zero
	}
}

// stuckKey is the idempotency key of the command that never ends.
const stuckKey = "0c0c0c0c-1111-4222-8333-444455556666"

// createStuck sends tasks.create on a new owner session and waits until
// the command holds its write transaction. It returns the command's
// context and the result of the call, which comes when the connection
// closes.
func createStuck(c *qt.C, socket string, store *stuckStore) (ctx context.Context, call <-chan error) {
	c.Helper()
	cl := dial(c, socket)
	store.arm()
	done := make(chan error, 1)
	go func() {
		var res ipc.MutationResult
		done <- cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
			WorkspaceID: cl.Hello().Workspaces[0].ID, IdempotencyKey: stuckKey, Title: "Never saved",
		}, &res)
	}()
	return receive(c, store.entered, readyWait, "the command did not reach the store"), done
}

// assertRolledBack checks with a new core on p that the abandoned command
// left no task and no receipt, and that its retry is applied: the store's
// writer is free again, and the idempotency key is unused.
func assertRolledBack(c *qt.C, p config.Paths) {
	c.Helper()
	r := serve(c, p)
	cl := dial(c, r.socket)
	ws := cl.Hello().Workspaces[0].ID
	var page ipc.ListTasksResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksList, ipc.ListTasksParams{WorkspaceID: ws}, &page), qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 0, qt.Commentf("the abandoned command was rolled back"))
	var res ipc.MutationResult
	c.Assert(cl.Call(c.Context(), ipc.MethodTasksCreate, ipc.CreateTaskParams{
		WorkspaceID: ws, IdempotencyKey: stuckKey, Title: "Never saved",
	}, &res), qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, ipc.Outcome(application.OutcomeApplied))
	c.Assert(res.Replayed, qt.IsFalse, qt.Commentf("the abandoned command stored no receipt"))
}

// abandonedLog matches the log entry of the abandoned command with the
// request ID of ctx.
func abandonedLog(ctx context.Context) string {
	return `(?s).*level=ERROR msg="abandon a request that did not end within the drain grace" method=tasks.create request_id=` +
		regexp.QuoteMeta(application.RequestID(ctx)) + ` grace=300ms\n.*`
}

// TestServeLocalStopsPastACommandThatDoesNotEnd stops a core, as SIGTERM
// does, while a command holds a write transaction and never returns. The
// core waits for the grace, abandons the command, logs it and returns an
// error classified ErrAbandoned that names it; the command's transaction
// is rolled back.
func TestServeLocalStopsPastACommandThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	log := &syncBuffer{}
	opts := core.Options{
		Paths: p, BuildID: buildID, Version: testVersion, Clock: clock.Real{}, IDs: ids.Random(),
		Logger: slog.New(slog.NewTextHandler(log, nil)), DrainGrace: grace,
	}
	store := stuckStoreOf(c, &opts)
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	ready := make(chan string, 1)
	opts.Ready = func(socket string) { ready <- socket }
	done := make(chan error, 1)
	go func() { done <- core.ServeLocal(ctx, opts) }()
	socket := awaitReady(c, ready, done)
	cmd, call := createStuck(c, socket, store)

	clk := clock.Real{}
	start := clk.Now()
	cancel()
	err := receive(c, done, stopLimit, "ServeLocal did not return past the grace")
	c.Assert(clk.Now().Sub(start) >= grace, qt.IsTrue, qt.Commentf("the core waits for the grace"))
	c.Assert(err, qt.ErrorIs, local.ErrAbandoned)
	c.Assert(err, qt.ErrorMatches, `stopped waiting for the requests that did not end within 300ms of the drain: `+
		`tasks.create \(request `+regexp.QuoteMeta(application.RequestID(cmd))+`\)`)
	c.Assert(context.Cause(cmd), qt.ErrorIs, local.ErrAbandoned)
	c.Assert(receive(c, call, stopLimit, "the client was not told"), qt.IsNotNil, qt.Commentf("the call gets no answer"))
	c.Assert(log.String(), qt.Matches, abandonedLog(cmd))
	assertRolledBack(c, p)
}

// TestServeLocalHandsOffPastACommandThatDoesNotEnd drains a core for a
// handoff while a command holds a write transaction and never returns.
// The handoff waits for the grace, abandons the command and goes on, so a
// fixed build can replace a stuck one; the command's transaction is
// rolled back.
func TestServeLocalHandsOffPastACommandThatDoesNotEnd(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	lp := newLaunchPath(c, "")
	head := schemaHead(c)
	lp.reports(c, lp.id, head, head)
	var store *stuckStore
	h := startHandoff(c, lp.path, func(opts *core.Options) {
		opts.DrainGrace = grace
		store = stuckStoreOf(c, opts)
	})
	cmd, call := createStuck(c, h.socket, store)

	clk := clock.Real{}
	start := clk.Now()
	r, err := drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: lp.id})
	err = receive(c, h.done, stopLimit, "the handoff did not go on past the grace")
	h.done <- err
	c.Assert(clk.Now().Sub(start) >= grace, qt.IsTrue, qt.Commentf("the handoff waits for the grace"))
	c.Assert(err, qt.ErrorIs, errExec)
	c.Assert(err, qt.ErrorIs, local.ErrAbandoned, qt.Commentf("the failed exec reports the abandoned command too"))
	calls := h.calls()
	c.Assert(calls, qt.HasLen, 1, qt.Commentf("the exec runs past the abandoned command"))
	c.Assert(calls[0].lockHeld, qt.IsTrue)
	c.Assert(calls[0].socketGone, qt.IsTrue)
	c.Assert(context.Cause(cmd), qt.ErrorIs, local.ErrAbandoned)
	c.Assert(receive(c, call, stopLimit, "the client was not told"), qt.IsNotNil, qt.Commentf("the call gets no answer"))
	c.Assert(h.log.String(), qt.Matches, abandonedLog(cmd))
	assertRolledBack(c, h.paths)
}

// TestServeLocalReportsAnAbandonmentAtALaterStop drains a core for a
// handoff while a command holds a write transaction and never returns,
// and the binary at the launch path changes during the drain. The drain
// abandons the command, the handoff stops before the exec and the core
// serves the running build again. A later stop, which abandons nothing,
// still returns an error classified ErrAbandoned that names the command,
// so the process exits with the status of an abandonment.
func TestServeLocalReportsAnAbandonmentAtALaterStop(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	lp := newLaunchPath(c, `echo '# rebuilt' >>"$0"`)
	lp.reports(c, lp.id, 1, schemaHead(c))
	var store *stuckStore
	h := startHandoff(c, lp.path, func(opts *core.Options) {
		opts.DrainGrace = grace
		store = stuckStoreOf(c, opts)
	})
	cmd, call := createStuck(c, h.socket, store)

	r, err := drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: lp.id})
	c.Assert(receive(c, h.ready, stopLimit, "the core did not serve again"), qt.Equals, h.socket)
	c.Assert(receive(c, call, stopLimit, "the client was not told"), qt.IsNotNil, qt.Commentf("the call gets no answer"))
	c.Assert(h.calls(), qt.HasLen, 0, qt.Commentf("the handoff stopped before the exec"))
	c.Assert(h.log.String(), qt.Matches, abandonedLog(cmd))

	h.cancel()
	err = receive(c, h.done, stopLimit, "ServeLocal did not return")
	h.done <- nil
	c.Assert(err, qt.ErrorIs, local.ErrAbandoned)
	c.Assert(err, qt.ErrorMatches, `stopped waiting for the requests that did not end within 300ms of the drain: `+
		`tasks.create \(request `+regexp.QuoteMeta(application.RequestID(cmd))+`\)`)
	assertRolledBack(c, h.paths)
}
