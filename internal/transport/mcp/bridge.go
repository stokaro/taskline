// Package mcp is the MCP bridge: a Model Context Protocol server over
// stdio that serves Taskline's task tools to a coding agent. It is a thin
// client of the local core: every tool call becomes a request on the
// core's socket, made as the registered MCP client whose token the bridge
// presents, so the core applies that client's scopes and records it on
// every change. The bridge holds no state of its own beyond its sessions
// with the core.
package mcp

import (
	"context"
	crand "crypto/rand"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/go-extras/errx"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ProtocolVersions returns the MCP revisions the bridge speaks, newest
// first. Checked on 2026-11-26 against the specification changelog and
// go-sdk v1.8.0, which serves both eras on one transport:
//
//   - 2026-07-28, the newest stable revision, is preferred. It has no
//     initialize handshake: each request carries its version in _meta,
//     and a client probes with server/discover (SEP-2575).
//   - 2025-11-25 is the newest revision with the initialize handshake.
//   - 2025-06-18 is what the Codex CLI sends in initialize by default
//     (codex-rs/codex-mcp/src/rmcp_client.rs), and the oldest revision
//     with structured tool output.
//
// An initialize for an older revision is answered with 2025-11-25, and the
// client disconnects when it cannot speak it. The bridge uses tools only,
// none of the features 2026-07-28 deprecates (logging, roots, sampling).
func ProtocolVersions() []string { return []string{"2026-07-28", "2025-11-25", "2025-06-18"} }

// MaxMessageSize bounds one inbound MCP message. The largest valid tool
// call, a task with full details, is far smaller; a larger message ends
// the connection.
const MaxMessageSize = 1 << 20

// The core accepts a fixed number of connections from all its clients, so
// a bridge bounds its own: one session watches for the end of the
// client's sessions, at most maxCalls carry calls at the same time, and
// at most maxIdle of those stay open between calls, each for idleTimeout
// after its last call. A tool call beyond maxCalls waits for a free
// session.
const (
	maxSessions = 8
	maxCalls    = maxSessions - 1
	maxIdle     = 4
	idleTimeout = time.Minute
)

// After the core ends the watch session, the bridge opens a new one: at
// once when the session lived stableSession or longer, as it does when
// the owner changes the client. Each dial that fails, and each session
// that ends sooner, doubles the wait before the next dial, from minRedial
// to maxRedial.
const (
	minRedial     = 100 * time.Millisecond
	maxRedial     = 30 * time.Second
	stableSession = 10 * time.Second
)

// ErrUnauthenticated classifies a failure of [Config.Dial] that means the
// core does not accept the MCP client: the client is not registered or
// revoked, or its token file is missing, unsafe or holds an old token.
// Only the owner can repair it, so the agent is told not to retry.
var ErrUnauthenticated = errx.NewSentinel("the MCP client is not accepted")

// Session is one authenticated session with the local core. A
// [*local.Client] is one.
type Session interface {
	Call(ctx context.Context, method string, params, result any) error
	Hello() ipc.HelloResult
	// Wait blocks until the core ends the session or ctx is done. The
	// bridge never runs it while a call does.
	Wait(ctx context.Context) error
	Close() error
}

// Config configures [Serve].
type Config struct {
	// Client is the name of the MCP client, which the bridge's error
	// messages name.
	Client string
	// Dial opens a new session with the core as the MCP client. It should
	// read the token file each time, so a rotated token takes effect
	// without a restart, and classify a refused client with
	// [ErrUnauthenticated].
	Dial func(ctx context.Context) (Session, error)
	// IDs generates the idempotency key of a mutating call that has none.
	IDs ids.Source
	// Version is the version the bridge reports in initialize.
	Version string
	// Logger receives the bridge's diagnostics. It must not write to the
	// MCP transport; for stdio that means standard error.
	Logger *slog.Logger
	// Clock times the retries of the watch session and closes idle
	// sessions; nil means the real clock.
	Clock clock.Clock
	// Rand draws the random part of each wait before a retry; nil means a
	// ChaCha8 source seeded from crypto/rand. Serve uses it from one
	// goroutine only.
	Rand rand.Source
	// Zone returns the IANA name of the local time zone, in which a
	// snooze without an end ends at 09:00 tomorrow. Nil means the zone is
	// unknown, and such a snooze fails.
	Zone func() (string, error)
}

// Serve runs the bridge on transport until the client disconnects or ctx
// ends. It opens a session with the core first, so a core that is not
// running or a client it does not accept fails at once, before the agent
// sees any tool.
//
// The tool list follows the client's scopes without the agent asking for
// it. The core ends every session of an MCP client when the owner changes
// the client's scopes or token or revokes it. The bridge keeps one session
// that carries no calls and only waits for that end; it then opens a new
// session, adopts the tool list of its hello, and the SDK sends
// notifications/tools/list_changed when the list differs.
func Serve(ctx context.Context, cfg Config, transport mcpsdk.Transport) error {
	b := &bridge{
		cfg: cfg, log: cfg.Logger, clock: cfg.Clock, slots: make(chan struct{}, maxCalls), idled: make(chan struct{}, 1),
	}
	if b.log == nil {
		b.log = slog.New(slog.DiscardHandler)
	}
	if b.clock == nil {
		b.clock = clock.Real{}
	}
	retries := cfg.Rand
	if retries == nil {
		var seed [32]byte
		if _, err := crand.Read(seed[:]); err != nil {
			return errx.Wrap("seed the retries", err)
		}
		retries = rand.NewChaCha8(seed)
	}
	s, n, err := b.dial(ctx)
	if err != nil {
		return err
	}
	b.server = mcpsdk.NewServer(&mcpsdk.Implementation{Name: "taskline", Title: "Taskline", Version: cfg.Version},
		&mcpsdk.ServerOptions{
			// An admin client stays one: no change of scopes grants or
			// takes the admin scope, so the instructions of the first
			// session hold for the bridge's life.
			Instructions: instructionsFor(s.Hello().Methods),
			Logger:       b.log,
			// Only tools: no logging, prompts or resources. The list
			// changes when the owner changes the client's scopes, and the
			// bridge announces it (see Serve).
			Capabilities:              &mcpsdk.ServerCapabilities{Tools: &mcpsdk.ToolCapabilities{ListChanged: true}},
			SupportedProtocolVersions: ProtocolVersions(),
		})
	b.server.AddSendingMiddleware(holdEarlyListChanged)
	b.adopt(s, n)
	watchCtx, stopWatching := context.WithCancel(ctx)
	var watching sync.WaitGroup
	watching.Go(func() { b.watch(watchCtx, s, &retry{rand: retries}) })
	watching.Go(func() { b.reap(watchCtx) })
	defer func() {
		stopWatching()
		watching.Wait()
		b.closeIdle(ctx)
	}()
	err = b.server.Run(ctx, transport)
	if clientGone(err) {
		return nil
	}
	return err
}

// clientGone reports whether err only says that the client went away
// while the bridge still had something to write, such as an answer after
// the agent closed its end of standard output, or the end of a 2026-07-28
// notification stream. That is how a session ends. A write to a closed
// standard output fails with EPIPE only while SIGPIPE is notified, which
// `taskline mcp` arranges.
func clientGone(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) || errors.Is(err, syscall.EPIPE) || errors.Is(err, mcpsdk.ErrConnectionClosed)
}

// holdEarlyListChanged drops notifications/tools/list_changed for a
// session that the client has not started: no initialize yet or, under
// 2026-07-28, no request yet. The go-sdk v1.8.0 server sends the
// notification to such a session on its shared channel, where a client
// that is still starting does not expect it, and where a 2026-07-28
// client, which takes notifications only on a subscriptions/listen
// stream, never does. A client reads the whole tool list once it has
// started, so it misses nothing.
func holdEarlyListChanged(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if method == "notifications/tools/list_changed" {
			if ss, ok := req.GetSession().(*mcpsdk.ServerSession); ok && ss.InitializeParams() == nil {
				return nil, nil
			}
		}
		return next(ctx, method, req)
	}
}

func instructions() string {
	return "Taskline keeps the user's tasks. Use tasks_list and tasks_get to read them, tasks_search to find them, " +
		"tasks_create and tasks_complete to change them. Use context_get to read where the work on a task or a group stopped, " +
		"and context_park to save that note when you stop. Every change is recorded as made by this MCP client. " +
		"Every answer and error of a change carries its idempotency_key. When you retry a change after an error " +
		"or a timeout, send the same idempotency_key again, so the change happens once."
}

type bridge struct {
	cfg    Config
	log    *slog.Logger
	clock  clock.Clock
	server *mcpsdk.Server
	// slots holds a token for every call that holds a session.
	slots chan struct{}
	// idled wakes reap when a session goes idle while none is.
	idled chan struct{}

	mu sync.Mutex
	// idle holds the sessions between calls, the least recently used
	// first.
	idle []idleSession
	// dials counts the dials started; a dial's number is the count before
	// it, so the first is 0. adopted is the number of the session whose
	// hello the tools come from.
	dials, adopted uint64
	tools          []string
	workspace      string
}

// idleSession is a session between calls, and the time its last call
// ended.
type idleSession struct {
	s     Session
	since time.Time
}

// dial opens a session with the core and returns it with its number.
func (b *bridge) dial(ctx context.Context) (Session, uint64, error) {
	b.mu.Lock()
	n := b.dials
	b.dials++
	b.mu.Unlock()
	s, err := b.cfg.Dial(ctx)
	return s, n, err
}

// adopt takes the tool list and the default workspace from the hello of
// the session numbered n. The core checks the scopes on every call; the
// list only keeps the agent from offering a tool that would be refused.
//
// A hello describes the client as the core knew it when the dial started
// or later. A dial that started before the one whose hello was adopted
// may carry an older list, as when a call's dial reads the client before
// the owner changes it and returns after the watch adopted the change, so
// its hello is ignored.
func (b *bridge) adopt(s Session, n uint64) {
	h := s.Hello()
	want := toolsFor(h.Methods)
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < b.adopted {
		return
	}
	b.adopted = n
	if len(h.Workspaces) > 0 {
		b.workspace = h.Workspaces[0].ID
	}
	var gone []string
	for _, name := range b.tools {
		if !slices.ContainsFunc(want, func(t tool) bool { return t.def.Name == name }) {
			gone = append(gone, name)
		}
	}
	b.server.RemoveTools(gone...)
	names := make([]string, 0, len(want))
	for _, t := range want {
		names = append(names, t.def.Name)
		if !slices.Contains(b.tools, t.def.Name) {
			b.server.AddTool(t.def, b.handler(t))
		}
	}
	if !slices.Equal(names, b.tools) {
		b.log.Info("advertise tools", slog.Any("tools", names))
	}
	b.tools = names
}

// watch waits on s, a session that carries no calls, until the core ends
// it: the owner changed the client, or the core stopped. It then closes
// the idle sessions, which the core ended too, opens a new session and
// adopts its tool list, and waits on that one, until ctx ends. The retry
// paces the dials across sessions, so a core that ends every session at
// once is not dialed in a loop.
func (b *bridge) watch(ctx context.Context, s Session, r *retry) {
	for {
		opened := b.clock.Now()
		err := s.Wait(ctx)
		b.close(ctx, s)
		if ctx.Err() != nil {
			return
		}
		b.log.InfoContext(ctx, "the core ended the session; open a new one", slog.String("reason", err.Error()))
		b.closeIdle(ctx)
		if b.clock.Now().Sub(opened) >= stableSession {
			r.delay = 0
		}
		var n uint64
		if s, n = b.redial(ctx, r); s == nil {
			return
		}
		b.adopt(s, n)
	}
}

// redial opens a session, waiting as r says before each dial, until it
// succeeds or ctx ends; then it returns nil.
func (b *bridge) redial(ctx context.Context, r *retry) (Session, uint64) {
	wait := r.next()
	for {
		if wait > 0 {
			b.log.InfoContext(ctx, "wait before opening a session with the core", slog.Duration("retry_in", wait))
			if clock.Sleep(ctx, b.clock, wait) != nil {
				return nil, 0
			}
		}
		s, n, err := b.dial(ctx)
		if err == nil {
			return s, n
		}
		if ctx.Err() != nil {
			return nil, 0
		}
		b.log.WarnContext(ctx, "open a session with the core", slog.String("error", err.Error()))
		wait = r.next()
	}
}

// retry paces the dials of the watch session. Its delay is none after a
// session that lived stableSession or longer, and each dial doubles it,
// from minRedial to maxRedial. A wait is the delay less a random part of
// up to half of it, so bridges that lost the same core do not dial it in
// step.
type retry struct {
	delay time.Duration
	rand  rand.Source
}

// next returns the wait before the next dial and doubles the delay.
func (r *retry) next() time.Duration {
	d := r.delay
	r.delay = min(max(2*d, minRedial), maxRedial)
	if d == 0 {
		return 0
	}
	// The top 53 bits of a draw, over 2^53, are a fraction in [0, 1).
	return d - time.Duration(float64(d/2)*float64(r.rand.Uint64()>>11)/(1<<53))
}

func (b *bridge) defaultWorkspace() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.workspace
}

// call sends one request to the core on an idle session or a new one.
//
// An idle session may have been ended by the core since its last call: the
// core restarted, or the owner changed the client, and then the other
// idle sessions are gone too. A call that finds its session gone closes
// the idle sessions and is sent once more on a new session; the request
// carries a fixed idempotency key, so a change it already made is not
// made twice. A call whose credential the core refuses, because the owner
// rotated the token, does the same: every idle session carries that
// credential, and a new session reads the token file again. So does a
// call that the core turns away unrun with temporarily_unavailable,
// because it drains to restart with a new build: its sessions are about
// to end, and a new session waits for the new build (local.Connect).
func (b *bridge) call(ctx context.Context, method string, params, result any) error {
	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	defer func() { <-b.slots }()
	for first := true; ; first = false {
		s := b.takeIdle()
		reused := s != nil
		if !reused {
			var (
				n   uint64
				err error
			)
			if s, n, err = b.dial(ctx); err != nil {
				return err
			}
			b.adopt(s, n)
		}
		err := s.Call(ctx, method, params, result)
		if !b.after(ctx, s, err, first && reused, first) {
			return err
		}
	}
}

// after keeps the session s of a call that ended with err, or closes it,
// and reports whether the call is sent again on a new session. A call is
// sent again once at most (first): when its session was idle and the core
// had closed it (gone), when the core refused its credential, or when the
// core turned it away because it drains.
func (b *bridge) after(ctx context.Context, s Session, err error, gone, first bool) (again bool) {
	ce, answered := errors.AsType[*local.CallError](err)
	switch {
	case err == nil, errors.Is(err, local.ErrRequestTooLarge):
		// A request too large was not sent, and sending it again cannot
		// help.
		b.put(ctx, s)
		return false
	case !answered:
		// Any other failure leaves the session unusable.
		b.close(ctx, s)
		again = gone && ctx.Err() == nil && sessionGone(err)
	default:
		// The codes are if conditions, not switch cases, so that coverage
		// profiles, and the mutation ratchet, see them.
		code := ce.Code()
		if code != ipc.CodeUnauthenticated && code != ipc.CodeTemporarilyUnavailable {
			b.put(ctx, s)
			return false
		}
		// The core refused the credential, or it did not run the call
		// because it drains, to stop or to restart with a new build.
		b.close(ctx, s)
		again = first && ctx.Err() == nil
		if again {
			b.log.InfoContext(ctx, "the core turned the call away; send it on a new session",
				slog.String("code", string(code)), slog.String("reason", ce.Err.Message))
		}
	}
	if again {
		// The core ended the idle sessions too, they carry the refused
		// credential, or the core is about to end them.
		b.closeIdle(ctx)
	}
	return again
}

// sessionGone reports whether err says that the core closed the
// connection, as opposed to a request that ran out of time.
func sessionGone(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// takeIdle returns the most recently used idle session, or nil. Taking the
// newest leaves the older ones unused, so reap closes them once a burst of
// calls is over.
func (b *bridge) takeIdle() Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	last := len(b.idle) - 1
	if last < 0 {
		return nil
	}
	s := b.idle[last].s
	b.idle = b.idle[:last]
	return s
}

func (b *bridge) put(ctx context.Context, s Session) {
	b.mu.Lock()
	if len(b.idle) < maxIdle {
		b.idle = append(b.idle, idleSession{s: s, since: b.clock.Now()})
		s = nil
		if len(b.idle) == 1 {
			select {
			case b.idled <- struct{}{}:
			default:
			}
		}
	}
	b.mu.Unlock()
	if s != nil {
		b.close(ctx, s)
	}
}

// reap closes each idle session that no call used for idleTimeout, until
// ctx ends.
func (b *bridge) reap(ctx context.Context) {
	for {
		now := b.clock.Now()
		b.mu.Lock()
		stale := 0
		for stale < len(b.idle) && now.Sub(b.idle[stale].since) >= idleTimeout {
			stale++
		}
		expired := slices.Clone(b.idle[:stale])
		b.idle = slices.Delete(b.idle, 0, stale)
		var wait time.Duration
		if len(b.idle) > 0 {
			wait = idleTimeout - now.Sub(b.idle[0].since)
		}
		b.mu.Unlock()
		for _, e := range expired {
			b.close(ctx, e.s)
		}
		if wait == 0 {
			// No session is idle: wait for one.
			select {
			case <-b.idled:
				continue
			case <-ctx.Done():
				return
			}
		}
		if clock.Sleep(ctx, b.clock, wait) != nil {
			return
		}
	}
}

func (b *bridge) close(ctx context.Context, s Session) {
	if err := s.Close(); err != nil {
		b.log.DebugContext(ctx, "close a session with the core", slog.String("error", err.Error()))
	}
}

func (b *bridge) closeIdle(ctx context.Context) {
	b.mu.Lock()
	idle := b.idle
	b.idle = nil
	b.mu.Unlock()
	for _, e := range idle {
		b.close(ctx, e.s)
	}
}
