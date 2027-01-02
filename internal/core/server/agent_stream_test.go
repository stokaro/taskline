package server_test

import (
	"context"
	"crypto/x509"
	"net"
	"os"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/stokaro/taskline/api/agent/v1"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/agentstream"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

type online chan struct{}

func (online) Inventory() (agentstream.Inventory, error) {
	return agentstream.Inventory{Capabilities: []string{"delta"}}, nil
}

func (o online) Open(context.Context, *pb.Welcome) (agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope], error) {
	close(o)
	return agentstream.Link[pb.ServerEnvelope, pb.AgentEnvelope]{}, nil
}

func TestAgentStreamRevocation(t *testing.T) {
	c := qt.New(t)
	cfg, _ := setup(t)
	_, err := cfg.Directory.Issue("init")
	c.Assert(err, qt.IsNil)
	cfg.AgentAddress = "bad"
	c.Assert(cfg.Check(), qt.IsNotNil)
	cfg.AgentAddress = "127.0.0.1:0"
	addr := make(chan string, 1)
	cfg.AgentReady = func(a net.Addr) { addr <- a.String() }
	_, stop := serve(t, cfg)
	defer stop()
	// The server announces the agent listener before HTTP readiness.
	// Once serve returns no further listener startup is pending.
	var address string
	select {
	case address = <-addr:
	default:
		t.Fatal("HTTP started before the configured agent listener")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	host, err := cfg.Dial(ctx)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(host.Close(), qt.IsNil) }()
	const id = "e3ea5ca7-50ee-47c0-8333-60fdb633da9c"
	manageHost := func(action string, rev int64) ipc.AgentResult {
		params := ipc.AgentParams{WorkspaceID: host.Hello().Workspaces[0].ID, ID: id, Action: action, Expected: rev}
		if action == "create" {
			params.Name = "Agent"
		}
		var result ipc.AgentResult
		c.Assert(host.Call(ctx, ipc.MethodAgentsManage, params, &result), qt.IsNil)
		return result
	}
	cert, err := os.ReadFile(cfg.Cert)
	c.Assert(err, qt.IsNil)
	client := agentstream.Client{Host: agents.Host{ID: id, Address: address}, Clock: clock.Real{}, Roots: x509.NewCertPool()}
	first := manageHost("create", 0)
	client.Host.Token = first.Issued
	client.Host.Version = 1
	c.Assert(client.Once(ctx), qt.IsNotNil)
	c.Assert(manageHost("status", 0).Agents[0].State, qt.Equals, "awaiting_connection")
	c.Assert(client.Roots.AppendCertsFromPEM(cert), qt.IsTrue)
	for _, op := range []struct {
		action string
		rev    int64
	}{{"reset", 1}, {"disable", 2}, {"delete", 4}} {
		done := make(chan error, 1)
		ready := make(online)
		client.Worker = ready
		go func(cl agentstream.Client) { done <- cl.Run(ctx) }(client)
		select {
		case <-ready:
		case failure := <-done:
			t.Fatalf("admission failed: %v", failure)
		case <-ctx.Done():
			t.Fatal("admission timed out")
		}
		active := manageHost("status", 0).Agents[0]
		c.Assert(active.State, qt.Equals, "connected")
		wrong := client
		wrong.Host.Version++
		wrong.Worker = nil
		c.Assert(status.Code(wrong.Once(ctx)), qt.Equals, codes.Unauthenticated)
		c.Assert(manageHost("status", 0).Agents[0].Epoch, qt.Equals, active.Epoch)
		changed := manageHost(op.action, op.rev)
		c.Assert(status.Code(<-done), qt.Equals, codes.Unauthenticated)
		c.Assert(changed.Agents[0].Epoch > active.Epoch, qt.IsTrue)
		client.Worker = nil
		c.Assert(status.Code(client.Once(ctx)), qt.Equals, codes.Unauthenticated)
		if op.action == "reset" {
			client.Host.Token = changed.Issued
			client.Host.Version++
		}
		if op.action == "disable" {
			manageHost("enable", 3)
		}
	}
}
