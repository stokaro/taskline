package agentstream_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/agentstream"
)

const (
	workerID  = "00000000-0000-4000-8000-000000000001"
	connID    = "00000000-0000-4000-8000-000000000002"
	profileID = "00000000-0000-4000-8000-000000000003"
)

func scope() agents.Grant {
	return agents.Grant{Connection: connID, Profile: profileID, Resource: "team/alpha", Capability: "delta"}
}

func attempt() *pb.Attempt {
	return &pb.Attempt{JobId: "00000000-0000-4000-8000-000000000004", AttemptId: "00000000-0000-4000-8000-000000000005", Fence: 1}
}

func offer() *pb.ServerEnvelope {
	g := scope()
	j := &pb.Job{
		Attempt: attempt(), ProfileId: g.Profile, ConnectionId: g.Connection, Capability: g.Capability, Resource: g.Resource,
		Revision: 1, DeadlineUnixMs: clock.Real{}.Now().Add(time.Minute).UnixMilli(),
	}
	return &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Job{Job: j}}
}

func piece(index uint32) *pb.AgentEnvelope {
	b := []byte("synthetic planning information")
	d := sha256.Sum256(b)
	chunk := &pb.ResultChunk{Attempt: attempt(), Index: index, Data: b, Sha256: d[:]}
	return &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Chunk{Chunk: chunk}}
}

func accept() *pb.AgentEnvelope {
	return &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Acceptance{Acceptance: &pb.Acceptance{Attempt: attempt(), Accepted: true}}}
}

func ack(next uint32) *pb.ServerEnvelope {
	return &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Ack{Ack: &pb.Acknowledgement{Attempt: attempt(), NextChunk: next}}}
}

type attachment struct {
	session *agents.Session
	closed  chan struct{}
	tx      chan *pb.ServerEnvelope
	rx      chan *pb.AgentEnvelope
}

type coordinator chan attachment

func (d coordinator) Attach(s *agents.Session, h *pb.Hello) (agentstream.Link[pb.AgentEnvelope, pb.ServerEnvelope], *pb.Resume, error) {
	a := attachment{
		session: s, closed: make(chan struct{}),
		tx: make(chan *pb.ServerEnvelope, 2), rx: make(chan *pb.AgentEnvelope, 4),
	}
	d <- a
	link := agentstream.Link[pb.AgentEnvelope, pb.ServerEnvelope]{Send: a.tx, Receive: func(ctx context.Context, m *pb.AgentEnvelope) error {
		select {
		case a.rx <- m:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	link.Close = func() { <-s.Context().Done(); close(a.closed) }
	if h.Resume != nil && proto.Equal(h.Resume.Attempt, attempt()) {
		return link, &pb.Resume{Attempt: attempt(), NextChunk: 1, DeadlineUnixMs: clock.Real{}.Now().Add(time.Minute).UnixMilli()}, nil
	}
	return link, nil, nil
}

type fixture struct {
	server   *agentstream.Server
	dial     agentstream.Client
	sessions coordinator
	stop     func()
}

func start(t *testing.T, interval time.Duration) fixture {
	t.Helper()
	c := qt.New(t)
	seed := httptest.NewTLSServer(http.NotFoundHandler())
	defer seed.Close()
	pool := x509.NewCertPool()
	pool.AddCert(seed.Certificate())
	var r agents.Registry
	c.Assert(r.Bind(filepath.Join(t.TempDir(), "state"), "server", 1, clock.Real{}), qt.IsNil)
	t.Cleanup(r.Close)
	enrollment, err := r.Manage(t.Context(), "owner", agents.Command{
		Action: "create", ID: workerID, Name: "Host", Grants: []agents.Grant{scope()},
	})
	c.Assert(err, qt.IsNil)
	ctx, cancel := context.WithCancel(t.Context())
	var network net.ListenConfig
	listener, err := network.Listen(ctx, "tcp", "127.0.0.1:0")
	c.Assert(err, qt.IsNil)
	sessions := make(coordinator, 8)
	srv := &agentstream.Server{Registry: &r, Clock: clock.Real{}, Interval: interval, Coordinator: sessions}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, listener, seed.TLS.Certificates[0]) }()
	stop := sync.OnceFunc(func() { cancel(); c.Check(<-done, qt.IsNil) })
	t.Cleanup(stop)
	host := agents.Host{Address: listener.Addr().String(), ID: workerID, Token: enrollment.Issued, Version: 1}
	client := agentstream.Client{Host: host, Clock: clock.Real{}, Roots: pool, Capabilities: []string{"delta"}}
	return fixture{server: srv, dial: client, sessions: sessions, stop: stop}
}

type wire = grpc.BidiStreamingClient[pb.AgentEnvelope, pb.ServerEnvelope]

func (f fixture) open(t *testing.T, h *pb.Hello) wire {
	t.Helper()
	c := qt.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	conn, err := grpc.NewClient("passthrough:///"+f.dial.Host.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: f.dial.Roots, MinVersion: tls.VersionTLS13})))
	c.Assert(err, qt.IsNil)
	t.Cleanup(func() { cancel(); c.Check(conn.Close(), qt.IsNil) })
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+string(f.dial.Host.Token))
	s, err := pb.NewAgentsClient(conn).Connect(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(s.Send(&pb.AgentEnvelope{Sequence: 1, Body: &pb.AgentEnvelope_Hello{Hello: h}}), qt.IsNil)
	return s
}

func hello() *pb.Hello {
	return &pb.Hello{Protocol: agentstream.Protocol, AgentId: workerID, TokenVersion: 1, Capabilities: []string{"delta"}}
}

func send(t *testing.T, s wire, epoch int64, seq uint64, m *pb.AgentEnvelope) {
	t.Helper()
	m.Epoch, m.Sequence = epoch, seq
	qt.Assert(t, s.Send(m), qt.IsNil)
}

func take[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("no frame received")
	}
	var zero T
	return zero
}

func TestStreamNetworkLoss(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 10*time.Second)
	s := f.open(t, hello())
	welcome, err := s.Recv()
	c.Assert(err, qt.IsNil)
	a := take(t, f.sessions)
	a.tx <- offer()
	job, err := s.Recv()
	c.Assert(err, qt.IsNil)
	c.Assert(job.GetJob().ConnectionId, qt.Equals, connID)
	send(t, s, welcome.Epoch, 2, accept())
	send(t, s, welcome.Epoch, 3, piece(0))
	c.Assert(take(t, a.rx).GetAcceptance().Accepted, qt.IsTrue)
	c.Assert(take(t, a.rx).GetChunk().Index, qt.Equals, uint32(0))
	// Disconnect before the sender learns of the durable checkpoint.
	c.Assert(s.CloseSend(), qt.IsNil)
	_, err = s.Recv()
	c.Assert(err, qt.IsNotNil)
	c.Assert(a.session.Context().Err(), qt.ErrorIs, context.Canceled)
	h := hello()
	h.Resume = &pb.Resume{Attempt: attempt()}
	s = f.open(t, h)
	resumed, err := s.Recv()
	c.Assert(err, qt.IsNil)
	c.Assert(resumed.Epoch > welcome.Epoch, qt.IsTrue)
	c.Assert(resumed.GetWelcome().Resume.NextChunk, qt.Equals, uint32(1))
	b := take(t, f.sessions)
	send(t, s, resumed.Epoch, 2, piece(1))
	c.Assert(take(t, b.rx).GetChunk().Index, qt.Equals, uint32(1))
	b.tx <- ack(2)
	next, err := s.Recv()
	c.Assert(err, qt.IsNil)
	c.Assert(next.GetAck().NextChunk, qt.Equals, uint32(2))
	send(t, s, resumed.Epoch, 3, piece(1))
	c.Assert(take(t, b.rx).GetChunk().Index, qt.Equals, uint32(1))
	b.tx <- ack(2)
	repeated, err := s.Recv()
	c.Assert(err, qt.IsNil)
	c.Assert(repeated.GetAck().NextChunk, qt.Equals, uint32(2))
	_, err = f.server.Registry.Manage(t.Context(), "owner", agents.Command{Action: "reset", ID: workerID, Expected: 1})
	c.Assert(err, qt.IsNil)
	_, err = s.Recv()
	c.Assert(status.Code(err), qt.Equals, codes.Unauthenticated)
	c.Assert(b.session.Commit(scope(), func(context.Context) error { return nil }), qt.ErrorIs, agents.ErrDenied)
}

func TestStreamProtocolLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 10*time.Second)
	bad := hello()
	bad.Protocol++
	_, err := f.open(t, bad).Recv()
	c.Assert(status.Code(err), qt.Equals, codes.FailedPrecondition)
	bad = hello()
	bad.Capabilities = []string{"unknown"}
	_, err = f.open(t, bad).Recv()
	c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
	for _, fault := range []string{"epoch", "seq", "hash", "window", "size", "wrong-job"} {
		s := f.open(t, hello())
		frame, readErr := s.Recv()
		c.Assert(readErr, qt.IsNil)
		a := take(t, f.sessions)
		a.tx <- offer()
		_, readErr = s.Recv()
		c.Assert(readErr, qt.IsNil)
		send(t, s, frame.Epoch, 2, accept())
		take(t, a.rx)
		m := piece(0)
		code := codes.InvalidArgument
		seq := uint64(3)
		switch fault {
		case "epoch":
			frame.Epoch++
		case "seq":
			seq++
		case "hash":
			m.GetChunk().Sha256[0]++
		case "wrong-job":
			m.GetChunk().Attempt.Fence++
		case "size":
			m.GetChunk().Data = make([]byte, 2*agentstream.ChunkLimit)
			code = codes.ResourceExhausted
		case "window":
			send(t, s, frame.Epoch, seq, m)
			take(t, a.rx)
			seq++
			m = piece(1)
		}
		send(t, s, frame.Epoch, seq, m)
		_, readErr = s.Recv()
		c.Assert(status.Code(readErr), qt.Equals, code, qt.Commentf("%s", fault))
		c.Assert(len(a.rx), qt.Equals, 0)
	}
}

type worker struct {
	tx chan *pb.AgentEnvelope
	rx chan *pb.ServerEnvelope
}

func (worker) Inventory() (agentstream.Inventory, error) {
	return agentstream.Inventory{Capabilities: []string{"delta"}}, nil
}

func (w worker) Open(run context.Context, _ *pb.Welcome) (agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope], error) {
	return agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope]{
		Send: w.tx, Close: func() { <-run.Done() },
		Receive: func(ctx context.Context, v *pb.ServerEnvelope) error {
			select {
			case w.rx <- v:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, nil
}

func TestStreamReconnectAndCancellation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 500*time.Millisecond)
	w := worker{tx: make(chan *pb.AgentEnvelope, 2), rx: make(chan *pb.ServerEnvelope, 2)}
	f.dial.Worker = w
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.dial.Run(ctx) }()
	a := take(t, f.sessions)
	close(a.tx)
	b := take(t, f.sessions)
	c.Assert(b.session.Identity().Epoch > a.session.Identity().Epoch, qt.IsTrue)
	// Leave the connection idle for several heartbeat periods.
	c.Assert(clock.Sleep(ctx, clock.Real{}, 2*time.Second), qt.IsNil)
	b.tx <- offer()
	c.Assert(take(t, w.rx).GetJob().ProfileId, qt.Equals, profileID)
	w.tx <- accept()
	c.Assert(take(t, b.rx).GetAcceptance().Accepted, qt.IsTrue)
	w.tx <- piece(0)
	c.Assert(take(t, b.rx).GetChunk().Index, qt.Equals, uint32(0))
	b.tx <- ack(1)
	c.Assert(take(t, w.rx).GetAck().NextChunk, qt.Equals, uint32(1))
	b.tx <- &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Cancel{Cancel: &pb.Cancellation{Attempt: attempt()}}}
	c.Assert(take(t, w.rx).GetCancel(), qt.IsNotNil)
	w.tx <- &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Status{Status: &pb.Status{Attempt: attempt(), Code: pb.Status_CANCELED}}}
	c.Assert(take(t, b.rx).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	b.tx <- &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Status{Status: &pb.Status{Attempt: attempt(), Code: pb.Status_CANCELED}}}
	c.Assert(take(t, w.rx).GetStatus().Code, qt.Equals, pb.Status_CANCELED)
	cancel()
	c.Assert(take(t, done), qt.ErrorIs, context.Canceled)
}

func TestStreamIdleAndLate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 150*time.Millisecond)
	s := f.open(t, hello())
	_, err := s.Recv()
	c.Assert(err, qt.IsNil)
	a := take(t, f.sessions)
	// A host that stops processing frames releases its session.
	take(t, a.session.Context().Done())
	for err == nil {
		_, err = s.Recv()
	}
	c.Assert(status.Code(err), qt.Equals, codes.DeadlineExceeded)
	for _, changed := range []string{"deadline", "scope"} {
		s = f.open(t, hello())
		_, err = s.Recv()
		c.Assert(err, qt.IsNil)
		b := take(t, f.sessions)
		job := offer()
		expected := codes.InvalidArgument
		if changed == "deadline" {
			expected = codes.DeadlineExceeded
			job.GetJob().DeadlineUnixMs = 1
		} else {
			job.GetJob().Resource = "unrelated"
		}
		b.tx <- job
		_, err = s.Recv()
		c.Assert(status.Code(err), qt.Equals, expected)
	}
}

func TestStreamCrossingCancel(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 10*time.Second)
	s := f.open(t, hello())
	frame, err := s.Recv()
	c.Assert(err, qt.IsNil)
	a := take(t, f.sessions)
	a.tx <- offer()
	_, err = s.Recv()
	c.Assert(err, qt.IsNil)
	send(t, s, frame.Epoch, 2, accept())
	take(t, a.rx)
	a.tx <- &pb.ServerEnvelope{Body: &pb.ServerEnvelope_Cancel{Cancel: &pb.Cancellation{Attempt: attempt()}}}
	canceled, err := s.Recv()
	c.Assert(err, qt.IsNil)
	c.Assert(canceled.GetCancel(), qt.IsNotNil)
	send(t, s, frame.Epoch, 3, piece(0))
	_, err = s.Recv()
	c.Assert(status.Code(err), qt.Equals, codes.DeadlineExceeded)
	c.Assert(len(a.rx), qt.Equals, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.dial.Run(ctx) }()
	b := take(t, f.sessions)
	stale := offer()
	stale.GetJob().DeadlineUnixMs = 1
	b.tx <- stale
	renewed := take(t, f.sessions)
	c.Assert(renewed.session.Identity().Epoch > b.session.Identity().Epoch, qt.IsTrue)
	cancel()
	c.Assert(take(t, done), qt.ErrorIs, context.Canceled)
}

func TestStreamStopsHandlers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 10*time.Second)
	s := f.open(t, hello())
	_, err := s.Recv()
	c.Assert(err, qt.IsNil)
	a := take(t, f.sessions)
	f.stop()
	select {
	case <-a.closed:
	default:
		t.Fatal("server returned with an active handler")
	}
}

func TestStreamUnavailableRegistry(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := start(t, 10*time.Second)
	bad := hello()
	bad.Resume = &pb.Resume{Attempt: attempt(), DeadlineUnixMs: 1}
	_, err := f.open(t, bad).Recv()
	c.Assert(status.Code(err), qt.Equals, codes.InvalidArgument)
	s := f.open(t, hello())
	_, err = s.Recv()
	c.Assert(err, qt.IsNil)
	f.server.Registry.Close()
	_, err = s.Recv()
	c.Assert(status.Code(err), qt.Equals, codes.Unavailable)
	c.Assert(status.Code(f.dial.Once(t.Context())), qt.Equals, codes.Unavailable)
}
