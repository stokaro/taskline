// Package agentstream provides a TLS-only outbound duplex RPC between
// enrolled collection hosts and one authoritative server.
package agentstream

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/platform/clock"
)

const (
	// Protocol is negotiated before a session may replace another.
	Protocol = 1
	// ChunkLimit bounds a single unacknowledged result fragment.
	ChunkLimit = 64 << 10
	// ResultLimit bounds a complete attempt, including the last chunk.
	ResultLimit = 8 << 20
	maxChunks   = ResultLimit / ChunkLimit
	maxMessage  = ChunkLimit + 4096
	handshake   = 10 * time.Second
	defaultBeat = 10 * time.Second
)

var (
	errUnavailable = status.Error(codes.Unavailable, "agent service unavailable")
	errVersion     = status.Error(codes.FailedPrecondition, "incompatible agent protocol")
	errAuth        = status.Error(codes.Unauthenticated, "enrollment required")
	errInvalid     = status.Error(codes.InvalidArgument, "invalid stream frame")
	errTimeout     = status.Error(codes.DeadlineExceeded, "agent stream timed out")
)

// Link is single-consumer and scoped to one authenticated session. The
// producer transfers ownership of sent frames to the stream. Receive
// handles a bounded local operation and never waits on the peer. Both
// directions continue to receive heartbeats when there is no work.
type Link[I, O any] struct {
	Send    <-chan *O
	Receive func(context.Context, *I) error
	Close   func()
}

// End the scoped work before joining it. A worker can be waiting on
// its connection context even when a normal EOF triggers shutdown.
func (l Link[I, O]) shutdown(cancel func()) {
	cancel()
	if l.Close != nil {
		l.Close()
	}
}

type received[T any] struct {
	msg *T
	err error
}

// Read at most one frame ahead. Returning from a server handler or
// canceling a client RPC unblocks an outstanding Recv in grpc-go.
func receiver[T any](ctx context.Context, read func() (*T, error)) <-chan received[T] {
	out := make(chan received[T])
	go func() {
		for {
			msg, err := read()
			select {
			case out <- received[T]{msg, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

func first[T any](ctx context.Context, clk clock.Clock, rx <-chan received[T]) (*T, error) {
	timer := clk.NewTimer(handshake)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C():
		return nil, errTimeout
	case v := <-rx:
		return v.msg, v.err
	}
}

// One outstanding Send, including on a peer that stops reading. A timed
// out write ends the RPC, which releases the blocked transport operation.
func write[T any](ctx context.Context, clk clock.Clock, timeout time.Duration, send func(*T) error, msg *T) error {
	done := make(chan error, 1)
	go func() { done <- send(msg) }()
	timer := clk.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C():
		return errTimeout
	case err := <-done:
		return err
	}
}

type pump[I, O any] struct {
	Link[I, O]
	clock     clock.Clock
	beat      time.Duration
	rx        <-chan received[I]
	tx        func(*O) error
	accept    func(*I, uint64, uint64) (bool, error)
	prepare   func(*O, uint64) error
	heartbeat func(uint64) *O
	in, out   uint64
}

func (p *pump[I, O]) run(ctx context.Context) error {
	p.in, p.out = 1, 1
	pulse := p.clock.NewTimer(p.beat)
	idle := p.clock.NewTimer(3 * p.beat)
	defer func() { pulse.Stop(); idle.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-idle.C():
			return errTimeout
		case <-pulse.C():
			if err := p.send(ctx, p.heartbeat(p.in)); err != nil {
				return err
			}
			pulse = p.clock.NewTimer(p.beat)
		case v, open := <-p.Send:
			if !open {
				return nil
			}
			if err := p.send(ctx, v); err != nil {
				return err
			}
		case v := <-p.rx:
			if err := p.read(ctx, v); err != nil {
				return err
			}
			idle.Stop()
			idle = p.clock.NewTimer(3 * p.beat)
		}
	}
}

func (p *pump[I, O]) send(ctx context.Context, msg *O) error {
	p.out++
	if msg == nil {
		return errInvalid
	}
	if err := p.prepare(msg, p.out); err != nil {
		return err
	}
	return write(ctx, p.clock, 2*p.beat, p.tx, msg)
}

func (p *pump[I, O]) read(ctx context.Context, v received[I]) error {
	if v.err != nil {
		return v.err
	}
	p.in++
	if v.msg == nil {
		return errInvalid
	}
	heartbeat, err := p.accept(v.msg, p.in, p.out)
	if err != nil || heartbeat {
		return err
	}
	if p.Receive == nil {
		return errInvalid
	}
	// The envelope is valid. A closed local link (including cancellation
	// racing with an in-flight reply) can negotiate a fresh handshake.
	if err := p.Receive(ctx, v.msg); err != nil {
		return errUnavailable
	}
	return nil
}

func resumeOK(request, reply *pb.Resume) bool {
	if reply == nil {
		return true
	}
	return request != nil && validAttempt(request.Attempt) && proto.Equal(request.Attempt, reply.Attempt) &&
		request.NextChunk <= reply.NextChunk && reply.NextChunk <= maxChunks
}

func permanent(err error) bool {
	code := status.Code(err)
	return code == codes.Unauthenticated || code == codes.PermissionDenied ||
		code == codes.FailedPrecondition || code == codes.InvalidArgument ||
		errors.Is(err, context.Canceled)
}
