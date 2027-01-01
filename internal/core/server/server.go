package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"time"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/diagnostics"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/transport/agentstream"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
	"github.com/stokaro/taskline/internal/webpush"
)

// Config requires a private data directory, a canonical HTTPS origin and a TLS certificate.
type Config struct {
	Directory    Directory
	Runtime      string
	Origin       string
	Address      string
	AgentAddress string
	AgentReady   func(net.Addr)
	Coordinator  agentstream.Coordinator
	AgentBudgets string
	Cert         string
	Key          string
	ProviderKey  string
	Assets       http.Handler
	Ready        func(addr net.Addr)
}

func (cfg Config) paths() config.Paths {
	return config.Paths{DataDir: cfg.Directory.path("workspace"), RuntimeBase: cfg.Runtime}
}

// Dial opens the private core on this host. It never starts another writer.
func (cfg Config) Dial(ctx context.Context) (*local.Client, error) {
	p := cfg.paths()
	layout, err := runtime.Locate(p.RuntimeBase, p.DataDir)
	if err != nil {
		return nil, err
	}
	if err := runtime.Verify(layout); err != nil {
		return nil, err
	}
	return local.Dial(ctx, layout.Socket, ipc.ClientInfo{Name: "taskline-server"}, clock.Real{})
}

func (cfg Config) handler(push *webpush.Service) (*remote.API, error) {
	if !filepath.IsAbs(string(cfg.Directory)) || !filepath.IsAbs(cfg.Runtime) {
		return nil, errors.New("specify absolute data and runtime directories")
	}
	if _, err := netip.ParseAddrPort(cfg.Address); err != nil {
		return nil, errors.New("specify a listener IP address and port")
	}
	if cfg.AgentAddress != "" {
		if _, err := netip.ParseAddrPort(cfg.AgentAddress); err != nil {
			return nil, errors.New("specify an agent listener IP address and port")
		}
	}
	assets := cfg.Assets
	if assets == nil {
		assets = http.HandlerFunc(browserAsset)
	}
	return remote.New(remote.Options{
		Origin: cfg.Origin, Clock: clock.Real{},
		Push: push.Handle, Access: cfg.access, Dial: cfg.Dial, Assets: assets, Snapshot: cfg.snapshot,
	})
}

// Check verifies configuration without opening the workspace or a network listener.
func (cfg Config) Check() error {
	if _, err := cfg.handler(cfg.notifications()); err != nil {
		return err
	}
	if _, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key); err != nil {
		return err
	}
	if _, err := cfg.budgets(); err != nil {
		return err
	}
	_, _, err := cfg.host()
	return err
}

func (cfg Config) host() (string, secrets.Store, error) {
	access, err := cfg.Directory.Access()
	if err != nil {
		return "", nil, err
	}
	provider, err := secrets.OpenServer(string(cfg.Directory), access.ServerID, cfg.ProviderKey)
	return access.ServerID, provider, err
}

// Journal scopes private operational observations to this installation.
func (cfg Config) Journal(id string) diagnostics.Journal {
	return diagnostics.Journal{Dir: cfg.Directory.path("diagnostics"), Server: id}
}

// Serve starts exactly one core, then accepts HTTPS. Shutdown drains HTTP
// before stopping the core. Unexpected loss of the core closes HTTPS.
func (cfg Config) Serve(ctx context.Context) error {
	push := cfg.notifications()
	handler, err := cfg.handler(push)
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(cfg.Cert, cfg.Key)
	if err != nil {
		return err
	}
	serverID, provider, err := cfg.host()
	if err != nil {
		return err
	}
	build, err := buildinfo.Current()
	if err != nil {
		return err
	}
	run, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	done := make(chan error, 1)
	ready := make(chan struct{}, 1)
	opts := core.Options{
		ServerID: serverID, Secrets: provider,
		Agents: new(agents.Registry), AgentDirectory: cfg.Directory.path("agents"),
		Paths: cfg.paths(), BuildID: build.ID, Version: "0.4.0", Clock: clock.Real{}, IDs: ids.Random(),
		Ready: func(string) { ready <- struct{}{} },
	}
	if jobsErr := initJobs(&cfg, &opts); jobsErr != nil {
		return jobsErr
	}
	events := diagnostics.NewRecorder(opts.Clock)
	opts.Logger = slog.New(events)
	opts.StartLog = func() func() { return cfg.Journal(serverID).Start(events) }
	go func() { done <- core.ServeLocal(run, opts); close(done) }()
	select {
	case <-ctx.Done():
		stop()
		return errors.Join(ctx.Err(), <-done)
	case err = <-done:
		return err
	case <-ready:
	}
	pushDone := make(chan struct{})
	go func() { defer close(pushDone); push.Run(run) }()
	err = cfg.serveNetwork(ctx, cert, handler, opts.Agents, done)
	stop()
	<-pushDone
	return errors.Join(err, <-done)
}

func (cfg Config) serveNetwork(ctx context.Context, cert tls.Certificate, handler http.Handler,
	registry *agents.Registry, done chan error,
) (err error) {
	var lc net.ListenConfig
	var agentsDone chan error
	if cfg.AgentAddress != "" {
		worker, listenErr := lc.Listen(ctx, "tcp", cfg.AgentAddress)
		if listenErr != nil {
			return listenErr
		}
		run, stop := context.WithCancel(ctx)
		agentsDone = make(chan error, 1)
		server := agentstream.Server{Registry: registry, Clock: clock.Real{}, Coordinator: cfg.Coordinator}
		go func() { agentsDone <- server.Serve(run, worker, cert); close(agentsDone) }()
		defer func() { stop(); err = errors.Join(err, <-agentsDone) }()
		if cfg.AgentReady != nil {
			cfg.AgentReady(worker.Addr())
		}
	}
	srv := newHTTPServer(handler, cert)
	listener, err := lc.Listen(ctx, "tcp", cfg.Address)
	if err != nil {
		return err
	}
	serving := make(chan error, 1)
	go func() { serving <- srv.ServeTLS(listener, "", "") }()
	if cfg.Ready != nil {
		cfg.Ready(listener.Addr())
	}
	select {
	case <-ctx.Done():
		return drain(ctx, srv, serving)
	case err = <-agentsDone:
		// A stopped worker listener ends the service. In-flight web requests
		// get the same bounded shutdown even if the worker failed first.
		return errors.Join(err, drain(ctx, srv, serving))
	case err = <-serving:
		err = errors.Join(err, srv.Close())
	case err = <-done:
		return errors.Join(err, srv.Close(), <-serving)
	}
	return err
}

func newHTTPServer(handler http.Handler, cert tls.Certificate) *http.Server {
	return &http.Server{
		Handler: handler, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
	}
}

func drain(ctx context.Context, srv *http.Server, serving <-chan error) error {
	grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), srv.WriteTimeout)
	defer cancel()
	err := srv.Shutdown(grace)
	if err != nil {
		err = errors.Join(err, srv.Close())
	}
	if serveErr := <-serving; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}
