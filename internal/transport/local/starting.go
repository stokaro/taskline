package local

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// StartingMessage is the message of the answer a starting core gives.
const StartingMessage = "the core is starting: it is opening its store, which can take a while when it migrates it; retry"

// StartingConfig configures [AnswerStarting].
type StartingConfig struct {
	Clock clock.Clock
	// Logger receives one entry per refused connection. Nil discards.
	Logger *slog.Logger
	// Peer checks every connection before it is answered, as
	// [Config.Peer] does; nil checks the effective user of this process.
	Peer func(net.Conn) error
	// MaxConnections caps the connections being answered at once; one
	// over the cap is closed unanswered. Zero means
	// [DefaultMaxConnections].
	MaxConnections int
	// Boot names this start of the core in the request IDs of the answers,
	// "<Boot>-starting-<n>", as [Config.Boot] does for the server's. Empty
	// gives "starting-<n>".
	Boot string
}

// Acceptor is the part of a listener that [AnswerStarting] uses: Accept,
// and SetDeadline, whose deadline in the past wakes a waiting Accept
// without closing the listener. A [*net.UnixListener] and a
// [*runtime.Listener] have both.
type Acceptor interface {
	Accept() (net.Conn, error)
	SetDeadline(t time.Time) error
}

// Starting answers the connections of a core that listens but does not
// serve yet, because it is opening or migrating its store.
type Starting struct {
	l        Acceptor
	cfg      StartingConfig
	log      *slog.Logger
	seq      atomic.Uint64
	stopping atomic.Bool
	conns    sync.WaitGroup
	done     chan struct{}
}

// AnswerStarting answers each connection on l that passes the peer check
// with one retryable temporarily_unavailable error ([StartingMessage])
// under a null id, and closes it, until [Starting.Stop]. A client learns
// at once that the core is starting instead of waiting for an answer to
// hello until its own deadline (docs/api-and-mcp.md, "Handoff"). Like a
// connection over the server's cap, it answers without reading: the
// client reads the answer even when its own write fails. An accept that
// fails ends the answering early, and later connections wait in the
// listen backlog for the server, as they would without AnswerStarting.
func AnswerStarting(ctx context.Context, l Acceptor, cfg StartingConfig) *Starting {
	s := &Starting{l: l, cfg: cfg, log: cfg.Logger, done: make(chan struct{})}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.cfg.Peer == nil {
		uid := os.Geteuid()
		s.cfg.Peer = func(conn net.Conn) error { return runtime.CheckPeer(conn, uid) }
	}
	if s.cfg.MaxConnections <= 0 {
		s.cfg.MaxConnections = DefaultMaxConnections
	}
	go func() {
		defer close(s.done)
		s.accept(ctx)
	}()
	return s
}

// Stop stops answering and returns once every answered connection is
// closed. The listener stays open for the server, and connections that
// arrive from then on wait in its backlog.
func (s *Starting) Stop() error {
	s.stopping.Store(true)
	// A deadline in the past wakes the waiting accept without closing
	// the listener.
	err := s.l.SetDeadline(time.Unix(1, 0))
	<-s.done
	s.conns.Wait()
	return errors.Join(err, s.l.SetDeadline(time.Time{}))
}

func (s *Starting) accept(ctx context.Context) {
	slots := make(chan struct{}, s.cfg.MaxConnections)
	for {
		conn, err := s.l.Accept()
		if err != nil {
			if !s.stopping.Load() {
				s.log.WarnContext(ctx, "stop answering connections while the core starts", slog.String("error", err.Error()))
			}
			return
		}
		s.answer(ctx, conn, slots)
	}
}

// answer answers conn on its own goroutine, or closes it at the cap.
func (s *Starting) answer(ctx context.Context, conn net.Conn, slots chan struct{}) {
	select {
	case slots <- struct{}{}:
	default:
		s.close(ctx, conn)
		return
	}
	s.conns.Go(func() {
		defer func() { <-slots }()
		if err := s.cfg.Peer(conn); err != nil {
			s.log.WarnContext(ctx, "refuse a connection", slog.String("error", err.Error()))
			s.close(ctx, conn)
			return
		}
		w := &writer{conn: conn, clock: s.cfg.Clock, log: s.log}
		rid := "starting-" + strconv.FormatUint(s.seq.Add(1), 10)
		if s.cfg.Boot != "" {
			rid = s.cfg.Boot + "-" + rid
		}
		w.send(retryable(failure(null(), ipc.RPCCommandFailed, rid, StartingMessage, ipc.CodeTemporarilyUnavailable)))
		w.close()
	})
}

func (s *Starting) close(ctx context.Context, conn net.Conn) {
	if err := conn.Close(); err != nil {
		s.log.DebugContext(ctx, "close a connection", slog.String("error", err.Error()))
	}
}
