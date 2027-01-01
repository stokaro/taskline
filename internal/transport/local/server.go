package local

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/connectors/mcpaccess"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Service is the part of the command layer the protocol exposes.
type Service interface {
	AuthorizeAgentAdmin(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) error
	Workspaces(ctx context.Context, actor application.Actor) ([]domain.WorkspaceID, error)
	CreateTask(ctx context.Context, actor application.Actor, cmd application.CreateTask) (application.MutationResult, error)
	UpdateTask(ctx context.Context, actor application.Actor, cmd application.UpdateTask) (application.MutationResult, error)
	CompleteTask(ctx context.Context, actor application.Actor, cmd application.CompleteTask) (application.MutationResult, error)
	TransitionTask(ctx context.Context, actor application.Actor, cmd application.TransitionTask) (application.MutationResult, error)
	ListTasks(ctx context.Context, actor application.Actor, q application.ListTasks) (application.TaskPage, error)
	SearchTasks(ctx context.Context, actor application.Actor, q application.SearchTasks) ([]application.SearchHit, error)
	GetTaskDetail(ctx context.Context, actor application.Actor, q application.GetTask) (application.TaskDetail, error)
	MoveTask(ctx context.Context, actor application.Actor, cmd application.MoveTask) (application.MutationResult, error)
	AssignTaskOrganization(
		ctx context.Context, actor application.Actor, cmd application.AssignTaskOrganization,
	) (application.MutationResult, error)
	ListChanges(ctx context.Context, actor application.Actor, q application.ListChanges) (application.ChangePage, error)
	ClientService
	GroupService
	ContextService
	ContextItemService
	ContextChangeService
	ReviewService
	ContactService
	ReminderService
	ChannelService
	SourceService
	CredentialService
	FlowService
}

// ClientService manages and authenticates registered MCP clients.
type ClientService interface {
	AuthenticateClient(ctx context.Context, name, token string) (application.Actor, application.Client, error)
	RegisterClient(ctx context.Context, actor application.Actor, cmd application.RegisterClient) (application.IssuedClient, error)
	ListClients(ctx context.Context, actor application.Actor) ([]application.Client, error)
	SetClientScopes(ctx context.Context, actor application.Actor, name string, scopes domain.Scopes) (application.Client, error)
	RotateClient(ctx context.Context, actor application.Actor, name string) (application.IssuedClient, error)
	RevokeClient(ctx context.Context, actor application.Actor, name string) (application.Client, error)
}

// Server limits (docs/api-and-mcp.md, "Local transport"). A connection may
// have connInflight requests running; the server stops reading from a
// connection that reaches the limit. One response write may take
// writeTimeout, so a peer that stops reading cannot hold a request slot
// forever.
const (
	connInflight = 8
	writeTimeout = 10 * time.Second
	// DefaultMaxConnections is the default of [Config.MaxConnections].
	DefaultMaxConnections = 64
	// DefaultHelloTimeout is the default of [Config.HelloTimeout].
	DefaultHelloTimeout = 10 * time.Second
	// DefaultDrainGrace is the default of [Config.DrainGrace]: the longest
	// deadline a request may ask for, [ipc.MaxTimeout], plus writeTimeout,
	// the longest its answer may then take to write. So the handler of
	// every request that honors its context returns within it, and the
	// answer of one such request has time to be written. Answers that
	// wait behind it for a client that reads slowly may be lost when the
	// grace passes, but their requests are not abandoned.
	DefaultDrainGrace = ipc.MaxTimeout + writeTimeout
)

// ErrAbandoned classifies the error of [Server.Abandoned], and is the
// cause of the context of a request the server stopped waiting for.
var ErrAbandoned = errx.NewSentinel("the server stopped waiting for requests that did not end")

// errAbandoned cancels the context of a request that a drain abandons.
var errAbandoned = errx.ClassifyNew("the request did not end within the drain grace", ErrAbandoned)

// An accept that fails for lack of descriptors, buffers or memory is retried
// after a delay that starts at acceptDelayMin and doubles up to
// acceptDelayMax, so a shortage neither stops the server nor makes it spin.
const (
	acceptDelayMin = 5 * time.Millisecond
	acceptDelayMax = time.Second
)

// Config configures a [Server].
type Config struct {
	Agents  *agents.Registry
	Replica Replica
	Service Service
	// Actor is the principal of a connection whose hello carries no MCP
	// client credential. The socket is owner-only (mode 0600 in a 0700
	// directory) and Peer checks the user of each connection, so a peer
	// runs as the local owner's OS user. A client credential narrows a
	// session to that client's scopes; it is not a boundary against
	// software of the same OS user, which can connect without one.
	Actor  application.Actor
	Server ipc.ServerInfo
	Store  ipc.StoreInfo
	Clock  clock.Clock
	// Zones loads the time zones of deadlines, to check the members of an
	// update whose identifiers do not parse; the command layer checks every
	// other request. Without it such an update with a date or datetime
	// deadline fails.
	Zones domain.Zones
	// Logger receives one entry per failed request, rejected frame and
	// refused connection. Nil discards.
	Logger *slog.Logger
	// Peer checks every connection that [Server.Serve] accepts, before it
	// is served; an error refuses the connection. Nil checks that the
	// peer runs as the effective user of this process, as the kernel
	// reports it for a Unix socket ([runtime.CheckPeer]).
	// [Server.ServeConn] serves the connection it is given unchecked.
	Peer func(net.Conn) error
	// MaxConnections caps the connections that [Server.Serve] serves at
	// once. A connection accepted at the cap gets one retryable
	// temporarily_unavailable error and is closed, so a client learns at
	// once that the core is busy instead of waiting in the listen backlog
	// until its own deadline. Zero means [DefaultMaxConnections].
	MaxConnections int
	// HelloTimeout is how long a connection may take to complete hello.
	// The server then answers with an error and closes it, so a peer that
	// never negotiates cannot hold a connection. Zero means
	// [DefaultHelloTimeout].
	HelloTimeout time.Duration
	// DrainGrace bounds how long a draining server waits for the requests
	// that run. A handler that honors its context ends within its request
	// deadline, at most [ipc.MaxTimeout], and its answer is written, or
	// its connection closed, within 10 s more; one that does not, such as
	// a loop that never looks at its context, must not keep the server
	// from stopping. Once DrainGrace has passed since the drain began, the
	// server cancels the requests that still run, which rolls back a
	// write transaction each holds unless it was already committing,
	// closes their connections without an answer and stops waiting for
	// them: [Server.Serve] returns. It logs the methods and request IDs of
	// those whose handlers have not returned, and [Server.Abandoned] names
	// them; an answer that waits for a client that reads slowly is lost,
	// but its request is not abandoned. Zero means [DefaultDrainGrace].
	DrainGrace time.Duration
	// Corrupt lists the error classes that mean stored data is corrupt.
	// An error of such a class is answered as internal and logged, even
	// when it also has a class the client could act on, such as a
	// validation error raised while a damaged record was decoded.
	Corrupt []error
	// Boot identifies this start of the server: request IDs are
	// "<Boot>-<n>" with a counter n, so they stay unique across restarts
	// when Boot does. The core sets a random value. Empty gives the bare
	// counter.
	Boot string
	// Drainer decides the drain requests. Nil honors every drain, so the
	// server drains and [Server.Serve] returns.
	Drainer Drainer
	// Subscribe starts the change notifications of changes.subscribe,
	// such as [application.Hub.Subscribe] does. Nil leaves the method and
	// the notifications out.
	Subscribe SubscribeFunc
	// StoreOps runs store.backup and store.export. Nil leaves the methods
	// out.
	StoreOps StoreOperations
	// ChannelSecrets keeps the provider tokens of the notification
	// channels, as the channel runner does. Nil means the core keeps no
	// channel secrets: channels.add, channels.set_token, channels.test and
	// channels.remove then fail with secret_unavailable and change
	// nothing, and the other channels methods work.
	ChannelSecrets ChannelSecrets
	// SourceTokens stores a source token independently of database state.
	// Nil means the core cannot store new source tokens.
	SourceTokens SourceTokenStore
	// MCP controls private connections for the local owner only.
	MCP      *mcpaccess.Manager
	MCPCheck func(context.Context, application.Actor, domain.SourceConnection, mcpaccess.Scope) error
	// SourceWake nudges the existing scheduler after a refresh is committed.
	// An outstanding nudge covers the whole queue. Nil keeps polling only.
	SourceWake chan<- struct{}
	// Analysis connects the selected-note operation to the core's dispatcher.
	Assistant Assistant
	Analysis  NoteAnalyzer
}

// StoreOperations writes a copy of the store to a new file for the owner:
// a backup, which is a store, or an export, which is a JSON document
// (docs/migrations-and-sync.md §4, §5). The implementation decides who
// may run them, from the actor.
type StoreOperations interface {
	Backup(ctx context.Context, actor application.Actor, path string) (ipc.BackupResult, error)
	Export(ctx context.Context, actor application.Actor, path string) (ipc.ExportResult, error)
}

// Drainer decides whether the server honors a drain request
// (docs/architecture.md §5). The server makes one decision at a time, and
// the drain requests that come while it is made share it. It stops asking
// once it drains: from then on every drain request gets the same draining
// answer.
type Drainer interface {
	// DecideDrain returns a decision with Refusal set to keep the server
	// running, or without one to make it drain. An error is answered as
	// internal and keeps the server running. ctx carries the values of
	// the request that started the decision but not its deadline, so
	// DecideDrain bounds its own work.
	DecideDrain(ctx context.Context) (DrainDecision, error)
}

// DrainDecision is a [Drainer]'s answer to a drain request.
type DrainDecision struct {
	// Refusal, when set, keeps the server running and says why.
	Refusal *ipc.DrainRefusal
	// Target is the build ID that the server hands off to once it has
	// drained, reported in the answer.
	Target string
}

// Server answers the local protocol.
//
// A change the owner makes to an MCP client (its scopes, its token or its
// revocation) ends that client's sessions: the server answers the
// requests it has read and closes the connections. A bridge learns of the
// change from the closed connection, and the session it opens next
// reflects the change in its hello.
type Server struct {
	cfg Config
	log *slog.Logger
	seq atomic.Uint64

	mu       sync.Mutex
	draining bool
	// inflight counts the requests that run, with a drain decision being
	// made; requests holds them.
	inflight int
	requests map[*call]struct{}
	drained  chan struct{}
	// abandoned is closed when the drain grace passes before every
	// request ended; lost holds the requests that were running then.
	abandoned chan struct{}
	lost      []*call
	// target is the build ID of an honored drain request.
	target string
	// deciding is the drain decision being made, which every drain
	// request that comes meanwhile shares.
	deciding *drainDecision

	// sessions are the connections being served.
	sessionsMu sync.Mutex
	sessions   map[*session]struct{}

	// channelOps holds one token while a request changes a channel or its
	// secrets ([Server.lockChannels]).
	channelOps chan struct{}
}

// NewServer returns a server for cfg.
func NewServer(cfg Config) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if cfg.Peer == nil {
		uid := os.Geteuid()
		cfg.Peer = func(conn net.Conn) error { return runtime.CheckPeer(conn, uid) }
	}
	if cfg.MaxConnections <= 0 {
		cfg.MaxConnections = DefaultMaxConnections
	}
	if cfg.HelloTimeout <= 0 {
		cfg.HelloTimeout = DefaultHelloTimeout
	}
	if cfg.DrainGrace <= 0 {
		cfg.DrainGrace = DefaultDrainGrace
	}
	return &Server{
		cfg: cfg, log: log, requests: map[*call]struct{}{}, drained: make(chan struct{}), abandoned: make(chan struct{}),
		sessions: map[*session]struct{}{}, channelOps: make(chan struct{}, 1),
	}
}

// call is a request that runs: its method, its request ID, its place in
// the order of requests, and the cancellation of its context.
type call struct {
	method string
	id     string
	seq    uint64
	cancel context.CancelCauseFunc
	// answering is set, under s.mu, once the handler returned and only
	// the write of its answer remains.
	answering bool
}

// nextID returns a new request ID for the log, the error data and the
// command layer ([application.WithRequestID]).
func (s *Server) nextID() string {
	_, id := s.next()
	return id
}

// next returns the number of a new request and its request ID.
func (s *Server) next() (uint64, string) {
	seq := s.seq.Add(1)
	n := strconv.FormatUint(seq, 10)
	if s.cfg.Boot == "" {
		return seq, n
	}
	return seq, s.cfg.Boot + "-" + n
}

// Drain makes the server refuse new requests with a retryable draining
// error while the running ones finish. It is idempotent.
func (s *Server) Drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startDrain()
}

// startDrain makes the server drain. The first time, it starts the grace
// after which the server stops waiting for the requests that still run
// ([Config.DrainGrace]). The caller holds s.mu.
func (s *Server) startDrain() {
	if !s.draining {
		s.draining = true
		go s.awaitGrace(s.cfg.Clock.NewTimer(s.cfg.DrainGrace))
	}
	s.checkDrained()
}

// awaitGrace abandons the requests that still run when t fires before
// the server has drained.
func (s *Server) awaitGrace(t clock.Timer) {
	defer t.Stop()
	select {
	case <-s.drained:
	case <-t.C():
		s.abandon()
	}
}

// abandon stops waiting for the requests that run. It cancels their
// contexts with [ErrAbandoned], which rolls back a write transaction they
// hold unless it was already committing, and closes drained, so the
// connections close without their answers and Serve returns. It logs and
// reports each request whose handler has not returned; one whose answer
// is still being written loses its answer, but its handler ended. A
// grace that passes after the server drained does nothing.
func (s *Server) abandon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.drained:
		return
	default:
	}
	for r := range s.requests {
		r.cancel(errAbandoned)
		if !r.answering {
			s.lost = append(s.lost, r)
		}
	}
	slices.SortFunc(s.lost, func(a, b *call) int {
		return cmp.Or(cmp.Compare(a.seq, b.seq), strings.Compare(a.method, b.method))
	})
	// The log comes before drained closes, so it is written before Serve
	// returns and the process exits. Writing it under s.mu costs nothing:
	// a log writer that blocks, such as a pipe that nobody reads, holds
	// the stop either way, since drained waits for the entries, and the
	// requests that wait for s.mu meanwhile, which end or are refused,
	// have nothing else to do until drained closes their connections.
	for _, r := range s.lost {
		s.log.Error("abandon a request that did not end within the drain grace",
			slog.String("method", r.method), slog.String("request_id", r.id), slog.Duration("grace", s.cfg.DrainGrace))
	}
	close(s.abandoned)
	close(s.drained)
}

// Abandoned returns an error classified [ErrAbandoned] that names the
// requests the server stopped waiting for when it drained, or nil when
// none was running once [Config.DrainGrace] had passed. A request whose
// handler had returned and whose answer was still being written is not
// named.
func (s *Server) Abandoned() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lost) == 0 {
		return nil
	}
	names := make([]string, len(s.lost))
	for i, r := range s.lost {
		names[i] = r.method + " (request " + r.id + ")"
	}
	return errx.Classify(errors.New("stopped waiting for the requests that did not end within "+s.cfg.DrainGrace.String()+
		" of the drain: "+strings.Join(names, ", ")), ErrAbandoned)
}

// Drained is closed once the server is draining and no request is
// running, or once [Config.DrainGrace] has passed since the drain began,
// whichever comes first. [Server.Abandoned] then names the requests that
// still ran.
func (s *Server) Drained() <-chan struct{} { return s.drained }

// drain answers a drain request. A server that drains already answers as
// before. Otherwise the [Drainer] decides, one decision at a time: a
// request that comes while a decision is being made shares it. The
// decision does not end with the request that started it, so a client
// whose deadline passes first gets [ipc.CodeCanceled], and the others
// still get the decision. A refusal keeps the server running, unless the client
// speaks none of its versions: then the client cannot use it and gets
// incompatible_version.
func (s *Server) drain(ctx context.Context, params jsontext.Value) (ipc.DrainResult, error) {
	// Drain comes before a version is negotiated, so members that this
	// version does not know are ignored, as in hello.
	var p ipc.DrainParams
	if err := decodeHelloParams(params, &p); err != nil {
		return ipc.DrainResult{}, invalidParams(err)
	}
	d := s.decision(ctx)
	select {
	case <-d.done:
	case <-ctx.Done():
		return ipc.DrainResult{}, errx.Wrap("wait for the decision on the drain", context.Cause(ctx))
	}
	if d.err != nil {
		return ipc.DrainResult{}, d.err
	}
	if d.result.Refusal != nil && p.API != nil {
		if _, ok := ipc.Negotiate(*p.API, ipc.Supported()); !ok {
			return ipc.DrainResult{}, s.notReplaced(d.result.Refusal)
		}
	}
	return d.result, nil
}

// drainDecision is the outcome of a drain decision, set before done is
// closed.
type drainDecision struct {
	done   chan struct{}
	result ipc.DrainResult
	err    error
	// call registers the decision while it is made.
	call *call
}

// decision returns the answer of a server that drains already, the
// decision being made, or a new one. A new decision runs on its own
// goroutine with ctx's values but not its deadline, and counts as a
// running request, so the server does not finish draining, and Serve does
// not return, before it ends or the drain abandons it. The drain names it
// "drain decision", with the request ID of the drain request that
// started it.
func (s *Server) decision(ctx context.Context) *drainDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		d := &drainDecision{done: make(chan struct{}), result: ipc.DrainResult{State: ipc.StateDraining, Target: s.target}}
		close(d.done)
		return d
	}
	if s.deciding == nil {
		dctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
		r := &call{method: drainDecisionName, id: application.RequestID(ctx), seq: s.seq.Load(), cancel: cancel}
		s.deciding = &drainDecision{done: make(chan struct{}), call: r}
		s.inflight++
		s.requests[r] = struct{}{}
		go s.decide(dctx, s.deciding)
	}
	return s.deciding
}

// drainDecisionName names a drain decision among the requests that a
// drain abandons.
const drainDecisionName = "drain decision"

// decide asks the Drainer and applies its decision. A server that began
// to drain while the Drainer decided, because it is stopping, stops
// rather than hands off: the answer is draining without a target, which
// Target reports too, whatever the decision.
func (s *Server) decide(ctx context.Context, d *drainDecision) {
	var (
		dd  DrainDecision
		err error
	)
	if s.cfg.Drainer != nil {
		dd, err = s.cfg.Drainer.DecideDrain(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deciding = nil
	s.inflight--
	delete(s.requests, d.call)
	d.call.cancel(nil)
	switch {
	case s.draining:
		d.result = ipc.DrainResult{State: ipc.StateDraining, Target: s.target}
	case err != nil:
		d.err = err
	case dd.Refusal == nil:
		s.target = dd.Target
		s.startDrain()
		d.result = ipc.DrainResult{State: ipc.StateDraining, Target: dd.Target}
	default:
		d.result = ipc.DrainResult{State: ipc.StateRunning, Refusal: dd.Refusal}
	}
	s.checkDrained()
	close(d.done)
}

// Target returns the build ID of the honored drain request that the
// server drained for, or "" when it drains for no such request or does
// not drain.
func (s *Server) Target() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target
}

// notReplaced is the error of a refused drain whose client speaks none of
// the server's versions: the client cannot use this core. A core in
// maintenance hands off once that ends, so the client is told to wait and
// drain again; otherwise it is told to restart the core.
func (s *Server) notReplaced(r *ipc.DrainRefusal) error {
	sup, pid := ipc.Supported(), strconv.Itoa(s.cfg.Server.PID)
	next := "; stop it, for example with: kill " + pid + ", and start the core again"
	if r.Reason == ipc.RefusalMaintenance {
		next = "; wait for the operation to end and drain again"
	}
	return errx.Classify(errors.New("the running core (PID "+pid+") speaks protocol versions "+sup.Min.String()+" to "+
		sup.Max.String()+", which this client does not, and it was not replaced: "+r.Message+next), errNotReplaced)
}

func (s *Server) state() ipc.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return ipc.StateDraining
	}
	return ipc.StateRunning
}

// beginControl registers r, a running hello or drain, which is answered
// while draining too.
func (s *Server) beginControl(r *call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inflight++
	s.requests[r] = struct{}{}
}

// begin registers r, a running request. While draining it fails and
// returns the build ID that the server drains for, if any.
func (s *Server) begin(r *call) (target string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining {
		return s.target, false
	}
	s.inflight++
	s.requests[r] = struct{}{}
	return "", true
}

// drainingMessage is the message of a request turned away while the
// server drains for target, or "" when it is stopping.
func drainingMessage(target string) string {
	if target != "" {
		return "the core is restarting to run a new build; retry on a new connection"
	}
	return "the server is shutting down; retry with a new connection"
}

// answering records that r's handler returned: a drain that passes its
// grace then closes r's connection but does not report r.
func (s *Server) answering(r *call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.answering = true
}

// end unregisters r, a request that ended.
func (s *Server) end(r *call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inflight--
	delete(s.requests, r)
	s.checkDrained()
}

// checkDrained closes drained when it is due. The caller holds s.mu.
func (s *Server) checkDrained() {
	if !s.draining || s.inflight > 0 {
		return
	}
	select {
	case <-s.drained:
	default:
		close(s.drained)
	}
}

// Serve accepts connections until the server has drained, then closes l,
// waits for every connection to end and returns the error of closing l,
// normally nil. When ctx is done the server drains first, so running
// requests still finish, within [Config.DrainGrace]: Serve does not wait
// for the requests that it abandons then, nor for their connections
// ([Server.Abandoned]). An accept that fails for lack of resources is
// retried after a delay; any other accept failure drains and is returned.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	stop := context.AfterFunc(ctx, s.Drain)
	defer stop()
	closed := make(chan error, 1)
	go func() {
		<-s.drained
		closed <- l.Close()
	}()

	var conns sync.WaitGroup
	acceptErr := s.accept(ctx, l, &conns)
	s.await(&conns)
	return errors.Join(acceptErr, <-closed)
}

// await waits for wg, or until the server abandons the requests that
// still run, which may never end.
func (s *Server) await(wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-s.abandoned:
	}
}

// accept serves the connections of l until the server has drained or an
// accept fails for good, which it returns. A connection over the cap is
// turned away.
func (s *Server) accept(ctx context.Context, l net.Listener, conns *sync.WaitGroup) error {
	slots := make(chan struct{}, s.cfg.MaxConnections)
	var delay time.Duration
	for {
		conn, err := l.Accept()
		if err != nil {
			select {
			case <-s.drained:
				return nil
			default:
			}
			if !shortage(err) {
				s.Drain()
				return err
			}
			delay = min(max(2*delay, acceptDelayMin), acceptDelayMax)
			s.log.WarnContext(ctx, "accept a connection",
				slog.String("error", err.Error()), slog.Duration("retry_in", delay))
			s.pause(delay)
			continue
		}
		delay = 0
		select {
		case slots <- struct{}{}:
			conns.Go(func() {
				defer func() { <-slots }()
				if s.admit(ctx, conn) {
					s.ServeConn(ctx, conn)
				}
			})
		default:
			conns.Go(func() {
				if s.admit(ctx, conn) {
					s.turnAway(ctx, conn)
				}
			})
		}
	}
}

// admit runs the peer check on conn and closes a connection that fails it,
// unanswered.
func (s *Server) admit(ctx context.Context, conn net.Conn) bool {
	err := s.cfg.Peer(conn)
	if err == nil {
		return true
	}
	s.log.WarnContext(ctx, "refuse a connection", slog.String("error", err.Error()))
	if err := conn.Close(); err != nil {
		s.log.DebugContext(ctx, "close a refused connection", slog.String("error", err.Error()))
	}
	return false
}

// turnAway answers a connection over the cap with one retryable error,
// under a new request ID that the log entry shares, and closes it. It
// writes without reading: the client may still be sending hello, and
// closing with that frame unread does not lose the answer, which the
// client reads even when its own write fails. Like a served connection,
// it is closed at once when the server has drained.
func (s *Server) turnAway(ctx context.Context, conn net.Conn) {
	w := &writer{conn: conn, clock: s.cfg.Clock, log: s.log}
	stop := s.closeOnDrain(w)
	defer stop()
	r := retryable(failure(null(), ipc.RPCCommandFailed, s.nextID(),
		"the core is at its connection limit ("+strconv.Itoa(s.cfg.MaxConnections)+"); retry later", ipc.CodeTemporarilyUnavailable))
	s.log.WarnContext(ctx, "refuse a connection",
		slog.String("request_id", r.Error.Data.RequestID), slog.String("error", r.Error.Message))
	w.send(r)
}

// closeOnDrain closes w once the server has drained, until stop is called;
// stop closes w too.
func (s *Server) closeOnDrain(w *writer) (stop func()) {
	done := make(chan struct{})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		select {
		case <-s.drained:
		case <-done:
		}
		w.close()
	}()
	return func() {
		close(done)
		<-ended
	}
}

// shortage reports whether an accept failed for lack of descriptors,
// buffers or memory, or because the peer gave up first: conditions the
// server outlives. The accept(2) manual pages of macOS and Linux list each
// of them.
func shortage(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// pause waits for d or until the server has drained.
func (s *Server) pause(d time.Duration) {
	timer := s.cfg.Clock.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C():
	case <-s.drained:
	}
}

// errPeerGone is the cause of the cancellation of a request whose
// connection the peer closed or broke.
var errPeerGone = errors.New("the client closed the connection")

// ServeConn serves one connection. It returns when the peer closes it, the
// peer breaks the framing rules or does not complete hello in time, the
// server ends the session of an MCP client that the owner changed, or the
// server has drained; it closes conn. It waits for the requests of the
// connection, except those that a drain abandons ([Config.DrainGrace]).
//
// The requests of a connection outlive a canceled ctx, because shutdown
// drains instead of abandoning them, but not their peer: when the peer
// closes or breaks the connection, its running requests are canceled, so
// a command the client gave up on is rolled back unless it was already
// committing. The client cannot tell which; sending the command again with
// the same idempotency key returns the stored result if it committed and
// makes the change if it did not. The same holds for a request that a
// drain abandons.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) {
	// The session's requests run under base: it keeps the values of ctx
	// but not its cancellation, and ends when the peer leaves. It is
	// released last, after the requests have finished.
	base, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	sc := &session{
		s: s, conn: conn,
		w: &writer{conn: conn, clock: s.cfg.Clock, log: s.log}, slots: make(chan struct{}, connInflight),
		done: make(chan struct{}),
	}
	s.track(sc)
	defer s.untrack(sc)
	stop := s.closeOnDrain(sc.w)
	defer func() {
		s.await(&sc.running)
		// The session is over and its requests are answered, unless the
		// drain abandoned them. From here no pump starts, and closing the
		// connection ends a write of a pump whose client does not read,
		// which would otherwise hold the session until the write deadline.
		sc.finish()
		stop()
		sc.pumps.Wait()
	}()
	// The notifications end with the reader, before the waits above.
	defer close(sc.done)
	// The deadline holds until hello succeeds.
	if err := conn.SetReadDeadline(s.cfg.Clock.Now().Add(s.cfg.HelloTimeout)); err != nil {
		s.log.DebugContext(ctx, "set the hello deadline", slog.String("error", err.Error()))
		return
	}
	sc.read(base, NewFrameReader(conn, maxFrame))
	if !sc.isEnded() {
		cancel(errPeerGone)
	}
}

func (s *Server) track(sc *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	s.sessions[sc] = struct{}{}
}

func (s *Server) untrack(sc *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	delete(s.sessions, sc)
}

// endClient ends every session that presented the MCP client name in
// hello, after the owner changed the client. A session that is still in
// its hello is ended too: it claims the name before the credential is
// checked, so a hello that read the client before the change cannot
// survive it.
func (s *Server) endClient(ctx context.Context, name string) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	for sc := range s.sessions {
		if sc.claimed() == name {
			sc.end(ctx)
		}
	}
}

type session struct {
	s       *Server
	conn    net.Conn
	w       *writer
	slots   chan struct{}
	running sync.WaitGroup
	// done is closed when the session stops reading; pumps are the
	// goroutines that write its notifications.
	done  chan struct{}
	pumps sync.WaitGroup
	// The fields below are read and written only by the goroutine that
	// reads frames; requests get a copy of actor when they start.
	negotiated bool
	// actor is who the session runs as, set by the first hello.
	actor application.Actor

	// mu guards client, ended, finished and subs, orders the read deadline
	// that ends the session after the one hello clears, and orders the
	// start of a pump before the wait for the pumps.
	mu sync.Mutex
	// client is the MCP client name a first hello presents while it runs,
	// then the name of the client the session acts through, or "" for
	// the owner.
	client string
	// ended is set when the server ends the session.
	ended bool
	// finished is set when ServeConn stops waiting for requests; a pump
	// does not start after it.
	finished bool
	// subs holds the workspaces the session receives notifications of,
	// each with its subscription once changes.subscribe has it.
	subs map[domain.WorkspaceID]Subscription
}

// claim records the MCP client name a hello presents, before the
// credential is checked, so a change to that client that commits while
// the hello runs ends the session. A hello after the first cannot change
// it.
func (c *session) claim(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.negotiated {
		c.client = name
	}
}

// unclaim forgets the name a first hello claimed when that hello fails:
// the session is not that client, and a later hello may negotiate it as
// another client or as the owner.
func (c *session) unclaim() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.negotiated {
		c.client = ""
	}
}

func (c *session) claimed() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.client
}

// end stops reading the session: the requests it has read finish and are
// answered, then ServeConn closes the connection. The read deadline wakes
// a read that waits; the read loop drops whatever a read returns after
// end, because a read that was waiting can still return a frame that
// arrived before it ran again. The session's subscriptions close, so that
// no commit after end reaches it, also while its requests finish.
func (c *session) end(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return
	}
	c.ended = true
	for _, sub := range c.subs {
		if sub != nil {
			sub.Close()
		}
	}
	if err := c.conn.SetReadDeadline(time.Unix(1, 0)); err != nil {
		c.s.log.DebugContext(ctx, "end a session", slog.String("error", err.Error()))
	}
}

func (c *session) isEnded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}

// negotiate marks the session as past its first hello and lifts the hello
// deadline, unless the server has ended the session meanwhile. It records
// client, the name of the MCP client the session authenticated as, or ""
// for the owner.
func (c *session) negotiate(actor application.Actor, client string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.ended {
		if err := c.conn.SetReadDeadline(time.Time{}); err != nil {
			return err
		}
	}
	c.negotiated, c.actor, c.client = true, actor, client
	return nil
}

func (c *session) read(ctx context.Context, frames *FrameReader) {
	for {
		frame, err := frames.Next()
		if c.isEnded() {
			// The frame, if any, is not answered; the peer sees the
			// connection close and retries on a new session.
			return
		}
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
			return
		case errors.Is(err, os.ErrDeadlineExceeded):
			// The code of any request that missed its deadline: the client
			// may retry with a new connection.
			c.w.send(c.s.rejected(ctx, retryable(failure(null(), ipc.RPCInvalidRequest, c.s.nextID(),
				"the session did not complete hello within "+c.s.cfg.HelloTimeout.String(), ipc.CodeCanceled))))
			return
		case err != nil:
			c.reject(ctx, null(), ipc.RPCParseError, err.Error(), ipc.CodeValidationFailed)
			return
		}
		req, err := ParseRequest(frame)
		if err != nil {
			var re *RequestError
			if !errors.As(err, &re) {
				return
			}
			c.reject(ctx, re.ID, re.Code, re.Message, ipc.CodeValidationFailed)
			if re.Fatal {
				return
			}
			continue
		}
		c.dispatch(ctx, req)
	}
}

// reject answers a frame that is not an acceptable request, under a new
// request ID that the log entry shares.
func (c *session) reject(ctx context.Context, id jsontext.Value, code int, message string, mc ipc.Code) {
	c.w.send(c.s.rejected(ctx, failure(id, code, c.s.nextID(), message, mc)))
}

// rejected logs r, the answer to a frame that is not an acceptable
// request, with its request ID, and returns it.
func (s *Server) rejected(ctx context.Context, r ipc.Response) ipc.Response {
	s.log.WarnContext(ctx, "reject a frame", slog.String("request_id", r.Error.Data.RequestID), slog.Int("rpc_code", r.Error.Code),
		slog.String("error", r.Error.Message))
	return r
}

func (c *session) dispatch(ctx context.Context, req ipc.Request) {
	seq, rid := c.s.next()
	switch req.Method {
	case ipc.MethodHello, ipc.MethodDrain:
		// Answered in order, before any later frame is read, so a client
		// may pipeline hello and its first request. The answer does not
		// end with the session.
		cctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
		r := &call{method: req.Method, id: rid, seq: seq, cancel: cancel}
		c.s.beginControl(r)
		defer func() {
			c.s.end(r)
			cancel(nil)
		}()
		resp := c.control(cctx, req, rid)
		c.s.answering(r)
		c.w.send(resp)
		return
	}
	handle := c.handler(req.Method)
	switch {
	case handle == nil:
		c.w.send(failure(req.ID, ipc.RPCMethodNotFound, rid, "this server does not have the method "+strconv.Quote(req.Method),
			ipc.CodeIncompatibleVersion))
		return
	case !c.negotiated:
		c.w.send(failure(req.ID, ipc.RPCInvalidRequest, rid, "send hello before other requests", ipc.CodeIncompatibleVersion))
		return
	}
	rctx, cancel := context.WithCancelCause(application.WithRequestID(ctx, rid))
	r := &call{method: req.Method, id: rid, seq: seq, cancel: cancel}
	// The request counts as running, and its deadline starts, only once
	// it has a slot, so a drain that began meanwhile refuses it.
	c.slots <- struct{}{}
	if target, ok := c.s.begin(r); !ok {
		<-c.slots
		cancel(nil)
		c.w.send(retryable(failure(req.ID, ipc.RPCCommandFailed, rid, drainingMessage(target), ipc.CodeTemporarilyUnavailable)))
		return
	}
	actor := c.actor
	c.running.Go(func() {
		defer func() {
			<-c.slots
			c.s.end(r)
			cancel(nil)
		}()
		tctx, stop := requestContext(rctx, req)
		defer stop()
		result, err := handle(tctx, actor, req.Params)
		result, start := startOf(result)
		resp := c.s.respond(tctx, req, rid, result, err)
		c.s.answering(r)
		c.w.send(resp)
		// A subscription's notifications follow its answer.
		if start != nil && err == nil {
			start()
		}
	})
}

// requestContext returns the context of one request on a session whose
// requests run under base. It ends at the request deadline.
func requestContext(base context.Context, req ipc.Request) (context.Context, context.CancelFunc) {
	timeout := ipc.DefaultTimeout
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	return context.WithTimeout(base, timeout)
}

func (c *session) control(ctx context.Context, req ipc.Request, rid string) ipc.Response {
	ctx, cancel := requestContext(application.WithRequestID(ctx, rid), req)
	defer cancel()
	if req.Method == ipc.MethodDrain {
		// Replacing the core is the owner's decision; an MCP client
		// session cannot make it.
		if c.negotiated && !c.actor.Client.IsZero() {
			return c.s.respond(ctx, req, rid, nil, errClientDrain)
		}
		result, err := c.s.drain(ctx, req.Params)
		return c.s.respond(ctx, req, rid, result, err)
	}
	result, actor, err := c.s.hello(ctx, req.Params, c.claim)
	switch {
	case err != nil:
		c.unclaim()
	case c.negotiated && !sameIdentity(actor, c.actor):
		err = errIdentityChanged
	case c.negotiated:
		// The same client again, possibly with a rotated token.
		c.actor = actor
	default:
		var name string
		if result.Actor.Client != nil {
			name = result.Actor.Client.Name
		}
		err = c.negotiate(actor, name)
	}
	return c.s.respond(ctx, req, rid, result, err)
}

// sameIdentity reports whether two actors are the same principal acting
// through the same client, whatever the token.
func sameIdentity(a, b application.Actor) bool {
	return a.Principal == b.Principal && a.Client == b.Client
}

// respond builds the response to req from a handler's outcome.
func (s *Server) respond(ctx context.Context, req ipc.Request, rid string, result any, err error) ipc.Response {
	if err != nil {
		return s.failed(ctx, req, rid, err)
	}
	b, err := json.Marshal(result, json.Deterministic(true))
	if err != nil {
		return s.failed(ctx, req, rid, err)
	}
	return ipc.Response{JSONRPC: ipc.JSONRPCVersion, ID: req.ID, Result: jsontext.Value(b)}
}

func failure(id jsontext.Value, code int, rid, message string, mc ipc.Code) ipc.Response {
	return ipc.Response{
		JSONRPC: ipc.JSONRPCVersion,
		ID:      id,
		Error:   &ipc.Error{Code: code, Message: message, Data: &ipc.ErrorData{Code: mc, RequestID: rid}},
	}
}

func retryable(r ipc.Response) ipc.Response {
	r.Error.Data.Retryable = true
	return r
}

// writer serializes the responses of one connection.
type writer struct {
	mu    sync.Mutex
	conn  net.Conn
	clock clock.Clock
	log   *slog.Logger
	buf   []byte
	dead  bool
}

// send writes one response. A failed write closes the connection: the peer
// is gone or not reading, and a partial frame cannot be taken back.
func (w *writer) send(r ipc.Response) {
	b, err := json.Marshal(r, json.Deterministic(true))
	if err == nil && len(b)+1 > maxFrame {
		err = ErrFrameTooLarge
	}
	if err != nil {
		r = failure(r.ID, ipc.RPCInternalError, requestID(r), "the response could not be encoded", ipc.CodeInternal)
		if b, err = json.Marshal(r, json.Deterministic(true)); err != nil {
			w.close()
			return
		}
	}
	w.write(b)
}

func requestID(r ipc.Response) string {
	if r.Error != nil && r.Error.Data != nil {
		return r.Error.Data.RequestID
	}
	return ""
}

// close closes the connection. It does not take mu: a send blocked in
// Write holds it, and closing the connection is what ends that write, so a
// drained server does not wait for the write deadline. A send after the
// close fails on the closed connection. A failure to close changes nothing
// for the session, which is over either way, so it is only logged.
func (w *writer) close() {
	if err := w.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		w.log.Debug("close a connection", slog.String("error", err.Error()))
	}
}
