package core

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core/replica"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

type cachePeer struct {
	hello remote.Hello
	image []byte
}

func (p *cachePeer) Hello(context.Context) (remote.Hello, error) { return p.hello, nil }
func (p *cachePeer) Download(_ context.Context, _ remote.Hello, w io.Writer) (int64, error) {
	_, err := w.Write(p.image)
	return 0, err
}

func (*cachePeer) Call(_ context.Context, _ remote.Hello, cmd remote.Command) (jsontext.Value, error) {
	if cmd.Method != ipc.MethodChangesList {
		return nil, remote.ErrAccess
	}
	return json.Marshal(ipc.ListChangesResult{Epoch: "feed"})
}

func deviceOrigin(c *qt.C) *cachePeer {
	c.Helper()
	dir := c.TempDir()
	from, err := sqlite.Open(c.Context(), sqlite.Options{
		Path: filepath.Join(dir, StoreFile), Clock: clock.Real{}, IDs: ids.Random(), BuildID: "fixture",
	})
	c.Assert(err, qt.IsNil)
	c.Assert(from.RegisterServer(c.Context()), qt.IsNil)
	info := from.Info()
	path := filepath.Join(dir, "image.sqlite")
	_, err = from.Backup(c.Context(), path)
	c.Assert(err, qt.IsNil)
	c.Assert(from.Close(), qt.IsNil)
	image, err := os.ReadFile(filepath.Clean(path))
	c.Assert(err, qt.IsNil)
	return &cachePeer{image: image, hello: remote.Hello{
		ServerID: "server", Epoch: info.AuthorityEpoch, Write: true, Core: ipc.HelloResult{
			Store: ipc.StoreInfo{StoreID: info.StoreID}, Methods: ipc.Methods(),
			Supported: ipc.Supported(), Workspaces: []ipc.Workspace{{ID: info.Workspace.String()}},
		},
	}}
}

func TestDeviceEnrollmentInput(t *testing.T) {
	c := qt.New(t)
	dir := t.TempDir()
	const origin = "https://127.0.0.1:1"
	open := func() (secrets.Store, error) { return new(secrets.Memory), nil }
	read := func(raw string) error {
		return connectReplica(t.Context(), dir, origin, "server", strings.NewReader(raw), open)
	}
	c.Assert(ConnectReplica(t.Context(), dir, origin, "", strings.NewReader("x")), qt.ErrorMatches, "pass an absolute.*")
	c.Assert(read(strings.Repeat("x", 256)), qt.ErrorMatches, "read the owner credential.*")
	c.Assert(read(strings.Repeat(" ", 255)), qt.ErrorIs, remote.ErrAccess)
	c.Assert(connectReplica(t.Context(), dir, origin, "server", strings.NewReader("x"), func() (secrets.Store, error) {
		return nil, secrets.ErrUnavailable
	}), qt.ErrorIs, secrets.ErrUnavailable)
	lock, err := runtime.TryLock(filepath.Join(dir, runtime.LockName))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })
	c.Assert(read("synthetic\n"), qt.IsNotNil)
}

// The per-test directory on macOS can exceed the Unix socket path limit.
func deviceRuntimeDir(c *qt.C) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tld")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	return dir
}

func TestDeviceOpensItsOwnCacheOffline(t *testing.T) {
	c := qt.New(t)
	peer := deviceOrigin(c)
	dir := filepath.Join(t.TempDir(), "device")
	rt := deviceRuntimeDir(c)
	cfg := replica.Config{Dir: dir, Origin: "https://127.0.0.1:1", Clock: clock.Real{}, BuildID: "test", Peer: peer}
	keys := new(secrets.Memory)
	opts := Options{
		Paths: config.Paths{DataDir: dir, RuntimeBase: rt}, BuildID: cfg.BuildID, Version: "test", Clock: cfg.Clock, IDs: ids.Random(),
	}
	_, err := opts.device(t.Context(), cfg.Origin)
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	opts.Secrets = keys
	_, err = opts.device(t.Context(), cfg.Origin)
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	c.Assert(provision(t.Context(), cfg, "other", keys, "unused"), qt.ErrorIs, remote.ErrAuthority)
	c.Assert(provision(t.Context(), cfg, peer.hello.ServerID, keys, "synthetic"), qt.IsNil)
	client, err := opts.device(t.Context(), cfg.Origin)
	c.Assert(err, qt.IsNil)
	client.Close()
	_, err = opts.device(t.Context(), "https://other.example")
	c.Assert(err, qt.ErrorIs, secrets.ErrUnavailable)
	// Stop an unexpected listener immediately if the authority guard regresses.
	refused := opts
	refused.ServerID = "server"
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	refused.Ready = func(string) { cancel() }
	c.Assert(ServeLocal(ctx, refused), qt.ErrorMatches, "a replica cannot serve an authority")
	c.Assert(ctx.Err(), qt.IsNil)
	for _, store := range []secrets.Store{nil, keys} {
		opts.Secrets = store
		serveDevice(c, opts, peer.hello, cfg.Origin)
	}
}

func serveDevice(c *qt.C, opts Options, h remote.Hello, origin string) {
	c.Helper()
	ctx, cancel := context.WithTimeout(c.Context(), time.Minute)
	defer cancel()
	ready := make(chan string, 1)
	opts.Ready = func(socket string) { ready <- socket }
	done := make(chan error, 1)
	go func() { done <- ServeLocal(ctx, opts) }()
	select {
	case <-ctx.Done():
		c.Fatal(ctx.Err())
	case err := <-done:
		c.Fatalf("stopped before serving: %v", err)
	case socket := <-ready:
		client, err := local.Dial(ctx, socket, ipc.ClientInfo{Name: "device-test"}, clock.Real{})
		c.Assert(err, qt.IsNil)
		c.Assert(client.Hello().Store.StoreID, qt.Equals, h.Core.Store.StoreID)
		var status ipc.ReplicaStatus
		c.Assert(client.Call(ctx, ipc.MethodReplicaStatus, ipc.ReplicaParams{WorkspaceID: h.Core.Workspaces[0].ID}, &status), qt.IsNil)
		c.Assert(status.Origin, qt.Equals, origin)
		c.Assert(status.Pending, qt.Equals, 0)
		c.Assert(client.Close(), qt.IsNil)
	}
	cancel()
	c.Assert(<-done, qt.IsNil)
}

func TestRegisteredConversionHoldsOwnerLock(t *testing.T) {
	c := qt.New(t)
	dir := filepath.Join(t.TempDir(), "authority")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	opts := Options{
		Paths: config.Paths{DataDir: dir}, ServerID: "ac790051-988f-4f5c-bb29-94603e010da2", Clock: clock.Real{},
		Agents: new(agents.Registry), AgentDirectory: filepath.Join(dir, "agents"),
	}
	storage := sqlite.Options{Path: filepath.Join(dir, StoreFile), BuildID: "test", Clock: opts.Clock, IDs: ids.Random()}
	db, err := openAuthority(t.Context(), opts, storage)
	c.Assert(err, qt.IsNil)
	c.Assert(closeAuthority(opts, db), qt.IsNil)
	read := func(server string) error {
		status, readErr := ConvertStore(t.Context(), dir, server, storage.BuildID, "status", "")
		if readErr == nil {
			c.Assert(status.Phase, qt.Equals, "sqlite")
		}
		return readErr
	}
	c.Assert(read(opts.ServerID), qt.IsNil)
	c.Assert(read("other"), qt.IsNotNil)
	lock, err := runtime.TryLock(filepath.Join(dir, runtime.LockName))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(lock.Release(), qt.IsNil) })
	c.Assert(read(opts.ServerID), qt.IsNotNil)
}

func TestOnlyAuthorityDerivesTheSameIDsAsAnOfflineDevice(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	var desktop, server Options
	var localCfg, remoteCfg application.Config
	desktop.bindAuthority(&localCfg, sqlite.Info{})
	c.Assert(localCfg.ReplicaIDs, qt.IsNil)
	server.ServerID = "primary"
	server.bindAuthority(&remoteCfg, sqlite.Info{})
	c.Assert(remoteCfg.ReplicaIDs, qt.IsNotNil)
	const key = "job-identity"
	offline := replica.PlanIDs(key)
	online := remoteCfg.ReplicaIDs(key)
	for range 3 {
		expected, err := offline.NewUUID()
		c.Assert(err, qt.IsNil)
		actual, err := online.NewUUID()
		c.Assert(err, qt.IsNil)
		c.Assert(actual, qt.Equals, expected)
	}
}
