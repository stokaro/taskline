package agentstream

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/netutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
)

const authKey = "authorization"

// Coordinator supplies jobs after admission. The reply to a resume is
// the authoritative checkpoint from a still-eligible attempt, or nil.
type Coordinator interface {
	Attach(session *agents.Session, hello *pb.Hello) (Link[pb.AgentEnvelope, pb.ServerEnvelope], *pb.Resume, error)
}

// Server owns a dedicated TLS listener. Its registry is the same one
// used by the local administrative command handler.
type Server struct {
	pb.UnimplementedAgentsServer
	Registry    *agents.Registry
	Coordinator Coordinator
	Clock       clock.Clock
	Interval    time.Duration
}

// Serve stops all active RPCs before returning.
func (s *Server) Serve(ctx context.Context, listener net.Listener, cert tls.Certificate) error {
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}})),
		grpc.WaitForHandlers(true), grpc.MaxConcurrentStreams(4), grpc.MaxRecvMsgSize(maxMessage), grpc.MaxSendMsgSize(maxMessage),
		grpc.MaxHeaderListSize(8<<10), grpc.ConnectionTimeout(handshake),
	)
	pb.RegisterAgentsServer(srv, s)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(netutil.LimitListener(listener, 64)) }()
	select {
	case <-ctx.Done():
		srv.Stop()
		err := <-done
		if errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	case err := <-done:
		srv.Stop()
		return err
	}
}

func readHello(ctx context.Context, m *pb.AgentEnvelope) (*pb.Hello, agents.Token, error) {
	values := metadata.ValueFromIncomingContext(ctx, authKey)
	if len(values) != 1 || !strings.HasPrefix(values[0], "Bearer ") {
		return nil, "", errAuth
	}
	h := m.GetHello()
	if h.GetResume().GetDeadlineUnixMs() != 0 {
		return nil, "", errInvalid
	}
	if h == nil || m.Sequence != 1 || m.Epoch != 0 || len(h.Capabilities) > 32 || !resumeOK(h.Resume, h.Resume) {
		return nil, "", errInvalid
	}
	if h.Protocol != Protocol {
		return nil, "", errVersion
	}
	for i, capability := range h.Capabilities {
		if !slices.Contains(domain.AcquisitionCapabilities(), domain.AcquisitionCapability(capability)) ||
			slices.Contains(h.Capabilities[:i], capability) {
			return nil, "", errInvalid
		}
	}
	return h, agents.Token(strings.TrimPrefix(values[0], "Bearer ")), nil
}

// Connect is the sole RPC on the worker endpoint.
func (s *Server) Connect(stream grpc.BidiStreamingServer[pb.AgentEnvelope, pb.ServerEnvelope]) error {
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	rx := receiver(ctx, stream.Recv)
	frame, err := first(ctx, s.Clock, rx)
	if err != nil {
		return err
	}
	hello, secret, err := readHello(ctx, frame)
	if err != nil {
		return err
	}
	session, err := s.Registry.Admit(ctx, hello.AgentId, secret, hello.TokenVersion)
	if err != nil {
		if errors.Is(err, agents.ErrDenied) {
			return errAuth
		}
		return errUnavailable
	}
	defer session.Close()
	err = s.exchange(session, hello, rx, stream.Send)
	switch {
	case errors.Is(context.Cause(session.Context()), agents.ErrClosed):
		return errUnavailable
	case errors.Is(context.Cause(session.Context()), agents.ErrDenied), errors.Is(context.Cause(session.Context()), agents.ErrReplaced):
		return errAuth
	case errors.Is(err, io.EOF):
		return nil
	default:
		return err
	}
}

func (s *Server) exchange(session *agents.Session, h *pb.Hello,
	rx <-chan received[pb.AgentEnvelope], tx func(*pb.ServerEnvelope) error,
) error {
	beat := s.Interval
	if beat < time.Millisecond || beat > time.Minute {
		beat = defaultBeat
	}
	welcome := &pb.Welcome{Protocol: Protocol, HeartbeatMs: beat.Milliseconds(), ChunkLimit: ChunkLimit, ResultLimit: ResultLimit}
	f := flow{session: session, epoch: session.Identity().Epoch, caps: slices.Clone(h.Capabilities), clock: s.Clock}
	p := pump[pb.AgentEnvelope, pb.ServerEnvelope]{
		clock: s.Clock, beat: beat, rx: rx, tx: tx, accept: f.receiveAgent, prepare: f.sendServer,
		heartbeat: func(seq uint64) *pb.ServerEnvelope {
			return &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Heartbeat{Heartbeat: &pb.Heartbeat{Received: seq}}}
		},
	}
	if s.Coordinator != nil {
		link, resume, err := s.Coordinator.Attach(session, h)
		if err != nil {
			return errInvalid
		}
		defer link.shutdown(session.Close)
		if !resumeOK(h.Resume, resume) {
			return errInvalid
		}
		welcome.Resume = resume
		if !f.resume(resume) {
			return errTimeout
		}
		p.Link = link
	}
	frame := &pb.ServerEnvelope{Epoch: f.epoch, Sequence: 1, Body: &pb.ServerEnvelope_Welcome{Welcome: welcome}}
	if err := write(session.Context(), s.Clock, handshake, tx, frame); err != nil {
		return err
	}
	return p.run(session.Context())
}
