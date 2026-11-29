package core_test

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// denialStore counts the denials that the command layer's committed
// writes record: one for a new denial record or a repeated denial, and n
// for a count of n.
type denialStore struct {
	application.Store
	denials atomic.Int64
}

// watchDenials makes the command layer of a core started with opts write
// through a denialStore, which it returns.
func watchDenials(opts *core.Options) *denialStore {
	s := &denialStore{}
	core.WrapStore(opts, func(inner application.Store) application.Store {
		s.Store = inner
		return s
	})
	return s
}

func (s *denialStore) Update(ctx context.Context, fn func(ctx context.Context, tx application.Tx) error) error {
	var n int64
	err := s.Store.Update(ctx, func(ctx context.Context, tx application.Tx) error {
		n = 0
		return fn(ctx, denialTx{Tx: tx, n: &n})
	})
	if err == nil {
		s.denials.Add(n)
	}
	return err
}

type denialTx struct {
	application.Tx
	n *int64
}

func (t denialTx) InsertAudit(ctx context.Context, r application.AuditRecord) error {
	err := t.Tx.InsertAudit(ctx, r)
	if err == nil && r.Outcome == application.OutcomeDenied {
		*t.n++
	}
	return err
}

func (t denialTx) RepeatDenial(ctx context.Context, r application.AuditRecord, since time.Time) (domain.AuditID, bool, error) {
	id, repeated, err := t.Tx.RepeatDenial(ctx, r, since)
	if repeated {
		*t.n++
	}
	return id, repeated, err
}

func (t denialTx) CountDenials(ctx context.Context, id domain.AuditID, n int, last time.Time) error {
	err := t.Tx.CountDenials(ctx, id, n, last)
	if err == nil {
		*t.n += int64(n)
	}
	return err
}

// refuseThrice registers an MCP client on the core at socket and has it
// refused clients.list three times, which a burst counts in memory: the
// owner alone lists clients.
func refuseThrice(c *qt.C, p config.Paths, socket string) {
	c.Helper()
	var issued ipc.IssuedClient
	c.Assert(dial(c, socket).Call(c.Context(), ipc.MethodClientsRegister, ipc.RegisterClientParams{Name: "codex-personal"}, &issued),
		qt.IsNil)
	b, err := os.ReadFile(p.MCPTokenFile("codex-personal"))
	c.Assert(err, qt.IsNil)
	cl, err := local.DialAs(c.Context(), socket, ipc.ClientInfo{Name: "core-test"},
		ipc.Credential{Client: "codex-personal", Token: strings.TrimSuffix(string(b), "\n")}, clock.Real{})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(cl.Close(), qt.IsNil) })
	for range 3 {
		err := cl.Call(c.Context(), ipc.MethodClientsList, ipc.ListClientsParams{}, nil)
		c.Assert(code(err), qt.Equals, ipc.CodeForbidden)
	}
}

// TestAStopWritesTheCountedDenials stops a core right after an MCP client
// was refused three times, well within the second over which the core
// counts the repeats in memory: the stop writes them before it closes
// the store.
func TestAStopWritesTheCountedDenials(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	log := &syncBuffer{}
	opts := core.Options{
		Paths: p, BuildID: buildID, Version: testVersion, Clock: clock.Real{}, IDs: ids.Random(),
		Logger: slog.New(slog.NewTextHandler(log, nil)),
	}
	store := watchDenials(&opts)
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	ready := make(chan string, 1)
	opts.Ready = func(socket string) { ready <- socket }
	r := &running{cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- core.ServeLocal(ctx, opts) }()
	socket := awaitReady(c, ready, r.done)

	refuseThrice(c, p, socket)
	cancel()
	c.Assert(r.wait(c), qt.IsNil)
	c.Assert(store.denials.Load(), qt.Equals, int64(3), qt.Commentf("log:\n%s", log.String()))
}

// TestAHandoffWritesTheCountedDenials drains a core for a handoff right
// after an MCP client was refused three times: the core writes the
// repeats it counts in memory before the exec replaces it.
func TestAHandoffWritesTheCountedDenials(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	lp := newLaunchPath(c, "")
	head := schemaHead(c)
	lp.reports(c, lp.id, head, head)
	var (
		store  *denialStore
		atExec atomic.Int64
	)
	h := startHandoff(c, lp.path, func(opts *core.Options) {
		store = watchDenials(opts)
		exec := opts.Handoff.Exec
		opts.Handoff.Exec = func(path string, args, env []string) error {
			atExec.Store(store.denials.Load())
			return exec(path, args, env)
		}
	})

	refuseThrice(c, h.paths, h.socket)
	r, err := drain(c, h.socket)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.DeepEquals, ipc.DrainResult{State: ipc.StateDraining, Target: lp.id})
	c.Assert(h.wait(c), qt.ErrorIs, errExec)
	c.Assert(h.calls(), qt.HasLen, 1)
	c.Assert(atExec.Load(), qt.Equals, int64(3), qt.Commentf("log:\n%s", h.log.String()))
}
