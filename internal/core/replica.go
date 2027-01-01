package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/stokaro/taskline/internal/core/replica"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/secrets"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

// ConnectReplica provisions a new device cache. The credential enters on
// stdin, never through an argument, a preferences file or the journal.
func ConnectReplica(ctx context.Context, dir, origin, server string, in io.Reader) error {
	return connectReplica(ctx, dir, origin, server, in, defaultSecrets)
}

func connectReplica(ctx context.Context, dir, origin, server string, in io.Reader, open func() (secrets.Store, error)) error {
	if !filepath.IsAbs(dir) || server == "" {
		return errors.New("pass an absolute cache directory and server ID")
	}
	build, err := buildinfo.Current()
	if err != nil {
		return err
	}
	store, err := open()
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(in, 256))
	if err != nil || len(raw) >= 256 {
		return errors.New("read the owner credential from standard input")
	}
	cfg := replica.Config{Dir: dir, Origin: origin, BuildID: build.ID, Clock: clock.Real{}}
	token := strings.TrimSpace(string(raw))
	api, err := remote.NewClient(origin, token, nil)
	if err != nil {
		return err
	}
	defer api.Close()
	cfg.Peer = api
	return provision(ctx, cfg, server, store, token)
}

func deviceRef(dir, origin string) secrets.Ref {
	digest := sha256.Sum256([]byte(filepath.Clean(dir) + "\x00" + origin))
	return secrets.Ref("replica/" + hex.EncodeToString(digest[:]))
}

func provision(ctx context.Context, cfg replica.Config, id string, keys secrets.Store, token string) (err error) {
	if mkdirErr := os.MkdirAll(cfg.Dir, privfile.DirMode); mkdirErr != nil {
		return mkdirErr
	}
	lock, err := runtime.TryLock(filepath.Join(cfg.Dir, runtime.LockName))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	cfg.Enroll = func(ctx context.Context) error {
		return keys.Put(ctx, deviceRef(cfg.Dir, cfg.Origin), secrets.NewValue([]byte(token)))
	}
	engine, err := replica.Connect(ctx, cfg, id)
	if err != nil {
		return err
	}
	return engine.Close()
}

func (opts *Options) device(ctx context.Context, origin string) (*remote.Client, error) {
	if opts.ServerID != "" {
		return nil, errors.New("a replica cannot serve an authority")
	}
	if opts.Secrets == nil {
		return nil, secrets.ErrUnavailable
	}
	key, err := opts.Secrets.Get(ctx, deviceRef(opts.Paths.DataDir, origin))
	if errors.Is(err, secrets.ErrNotFound) || errors.Is(err, secrets.ErrUnavailable) {
		return nil, secrets.ErrUnavailable
	}
	if err != nil {
		return nil, err
	}
	return remote.NewClient(origin, string(key.Reveal()), nil)
}

func serveWorkspace(ctx context.Context, opts Options, ep *runtime.Endpoint) (target string, abandoned, err error) {
	if opts.StartLog != nil {
		finish := opts.StartLog()
		defer finish()
	}
	origin, err := replica.Origin(opts.Paths.DataDir)
	if err != nil {
		return "", nil, err
	}
	if origin == "" {
		return serve(ctx, opts, ep)
	}
	api, err := opts.device(ctx, origin)
	if err != nil && !errors.Is(err, secrets.ErrUnavailable) {
		return "", nil, err
	}
	cfg := replica.Config{Origin: origin, Dir: opts.Paths.DataDir, BuildID: opts.BuildID, Clock: opts.Clock}
	if api != nil {
		defer api.Close()
		cfg.Peer = api
	}
	engine, err := replica.Open(ctx, cfg)
	if err != nil {
		return "", nil, fmt.Errorf("open device cache: %w", err)
	}
	return runDevice(ctx, opts, ep, engine)
}

func runDevice(ctx context.Context, opts Options, ep *runtime.Endpoint, engine *replica.Engine) (target string, abandoned, err error) {
	defer func() { err = errors.Join(err, engine.Close()) }()
	boot, err := bootID(opts.IDs)
	if err != nil {
		return "", nil, err
	}
	lo, hi, err := sqlite.SchemaRange()
	if err != nil {
		return "", nil, err
	}
	if markerErr := runtime.RemoveMarker(ep.Layout); markerErr != nil {
		return "", nil, markerErr
	}
	d := &decider{
		handoff: opts.Handoff, layout: ep.Layout, buildID: opts.BuildID, schema: hi,
		maint: opts.Maintenance, clock: opts.Clock, log: opts.Logger,
	}
	srv := local.NewServer(local.Config{
		Replica: engine, Actor: engine.Owner(), Clock: opts.Clock, Logger: opts.Logger, Boot: boot, Drainer: d, DrainGrace: opts.DrainGrace,
		Server: ipc.ServerInfo{BuildID: opts.BuildID, PID: os.Getpid()},
		Store:  ipc.StoreInfo{StoreID: engine.StoreID(), SchemaVersion: hi, MinSchema: lo, MaxSchema: hi},
	})
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { engine.Run(run); close(done) }()
	if opts.Ready != nil {
		opts.Ready(ep.Socket)
	}
	err = srv.Serve(ctx, ep.Listener())
	cancel()
	<-done
	return srv.Target(), srv.Abandoned(), err
}
