package agentstream

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
)

// Inventory advertises installed acquisition capabilities and the optional
// cursor of a durable result waiting for acknowledgement.
type Inventory struct {
	Capabilities []string
	Resume       *pb.Resume
}

// Worker opens one attempt and optionally resumes an existing spool
// from the server's receipt. Cancellation ends any running process.
type Worker interface {
	Inventory() (Inventory, error)
	Open(ctx context.Context, w *pb.Welcome) (Link[pb.ServerEnvelope, pb.AgentEnvelope], error)
}

// Client uses normal host name verification with either system roots
// or a dedicated private CA. There is no plaintext transport option.
type Client struct {
	Host         agents.Host
	Roots        *x509.CertPool
	Clock        clock.Clock
	Worker       Worker
	Capabilities []string
}

type bearer struct{ token agents.Token }

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{authKey: "Bearer " + string(b.token)}, nil
}

func (bearer) RequireTransportSecurity() bool { return true }

func (c Client) dial() (*grpc.ClientConn, error) {
	return grpc.NewClient("passthrough:///"+c.Host.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: c.Roots})),
		grpc.WithPerRPCCredentials(bearer{token: c.Host.Token}),
		grpc.WithDisableServiceConfig(), grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)))
}

// Run retries transient connection loss with jitter. Administrative
// refusals and incompatible protocols require operator intervention.
func (c Client) Run(ctx context.Context) error {
	delay := time.Second
	for ctx.Err() == nil {
		start := c.Clock.Now()
		err := c.Once(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if permanent(err) {
			return err
		}
		if c.Clock.Now().Sub(start) >= time.Minute {
			delay = time.Second
		}
		n, randErr := rand.Int(rand.Reader, big.NewInt(int64(delay/2)))
		if randErr != nil {
			return randErr
		}
		jitter := time.Duration(n.Int64())
		if err := clock.Sleep(ctx, c.Clock, delay/2+jitter); err != nil {
			return err
		}
		delay = min(2*delay, time.Minute)
	}
	return ctx.Err()
}

// Once opens a single stream, including version negotiation and heartbeats.
func (c Client) Once(ctx context.Context) (err error) {
	conn, err := c.dial()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	opened := make(chan received[grpc.BidiStreamingClient[pb.AgentEnvelope, pb.ServerEnvelope]], 1)
	go func() {
		stream, openErr := pb.NewAgentsClient(conn).Connect(run)
		opened <- received[grpc.BidiStreamingClient[pb.AgentEnvelope, pb.ServerEnvelope]]{&stream, openErr}
	}()
	stream, err := first(run, c.Clock, opened)
	if err != nil {
		return err
	}
	return c.exchange(run, *stream)
}

func (c Client) exchange(ctx context.Context, stream grpc.BidiStreamingClient[pb.AgentEnvelope, pb.ServerEnvelope]) error {
	h := &pb.Hello{Protocol: Protocol, AgentId: c.Host.ID, TokenVersion: c.Host.Version, Capabilities: c.Capabilities}
	if c.Worker != nil {
		inventory, err := c.Worker.Inventory()
		if err != nil {
			return errInvalid
		}
		h.Resume = inventory.Resume
		h.Capabilities = inventory.Capabilities
	}
	hello := &pb.AgentEnvelope{Sequence: 1, Body: &pb.AgentEnvelope_Hello{Hello: h}}
	if err := write(ctx, c.Clock, handshake, stream.Send, hello); err != nil {
		return err
	}
	rx := receiver(ctx, stream.Recv)
	response, err := first(ctx, c.Clock, rx)
	if err != nil {
		return err
	}
	w := response.GetWelcome()
	if !compatible(response, h) {
		return errVersion
	}
	f := flow{clock: c.Clock, epoch: response.Epoch, caps: h.Capabilities}
	if !f.resume(w.Resume) {
		return errTimeout
	}
	p := pump[pb.ServerEnvelope, pb.AgentEnvelope]{
		clock: c.Clock, beat: time.Duration(w.HeartbeatMs) * time.Millisecond, rx: rx, tx: stream.Send,
		prepare: f.sendAgent, accept: f.receiveServer,
		heartbeat: func(seq uint64) *pb.AgentEnvelope {
			return &pb.AgentEnvelope{Body: &pb.AgentEnvelope_Heartbeat{Heartbeat: &pb.Heartbeat{Received: seq}}}
		},
	}
	if c.Worker != nil {
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		link, openErr := c.Worker.Open(run, w)
		if openErr != nil {
			return errInvalid
		}
		defer link.shutdown(cancel)
		p.Link = link
	}
	return p.run(ctx)
}

func compatible(response *pb.ServerEnvelope, h *pb.Hello) bool {
	w := response.GetWelcome()
	return w != nil && response.Sequence == 1 && response.Epoch > 0 && w.Protocol == Protocol &&
		w.HeartbeatMs > 0 && w.HeartbeatMs <= 60000 && w.ChunkLimit == ChunkLimit &&
		w.ResultLimit == ResultLimit && resumeOK(h.Resume, w.Resume)
}
