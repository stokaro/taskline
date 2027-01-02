package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core/replica"
	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/buildinfo"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/storage/engine"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// RestoreOptions configure [RestoreStore].
type RestoreOptions struct {
	ServerID string
	Paths    config.Paths
	BuildID  string
	Clock    clock.Clock
	IDs      ids.Source
	// Backup is the file to restore.
	Backup string
}

// RestoreStore replaces the store of the data directory with a backup
// ([sqlite.Restore]) while no core runs. It holds the single-instance lock
// for the whole restore, so a core cannot start meanwhile, and fails with
// [ErrAlreadyRunning] when a core holds it.
func RestoreStore(ctx context.Context, opts RestoreOptions) (ipc.RestoreReport, error) {
	if err := os.MkdirAll(opts.Paths.DataDir, dataDirMode); err != nil {
		return ipc.RestoreReport{}, errx.Wrap("create the data directory", err)
	}
	layout, err := runtime.Locate(opts.Paths.RuntimeBase, opts.Paths.DataDir)
	if err != nil {
		return ipc.RestoreReport{}, err
	}
	lock, err := runtime.Acquire(ctx, layout.Lock, opts.Clock)
	if errors.Is(err, runtime.ErrLocked) {
		return ipc.RestoreReport{}, errx.Classify(errors.New("a core is running for the data directory "+opts.Paths.DataDir+
			"; stop it and restore again"), ErrAlreadyRunning)
	}
	if err != nil {
		return ipc.RestoreReport{}, err
	}
	if origin, readErr := replica.Origin(opts.Paths.DataDir); readErr != nil || origin != "" {
		return ipc.RestoreReport{}, errors.Join(errors.New("restore requires an authority"), readErr, lock.Release())
	}
	if engineErr := engine.RequireSQLite(opts.Paths.DataDir); engineErr != nil {
		return ipc.RestoreReport{}, errors.Join(engineErr, lock.Release())
	}
	binding, guardErr := transfer.Guard(opts.Paths.DataDir, opts.ServerID)
	if guardErr != nil {
		return ipc.RestoreReport{}, errors.Join(guardErr, lock.Release())
	}
	if opts.ServerID != "" && binding.StoreID == "" {
		return ipc.RestoreReport{}, errors.Join(errors.New("restore requires a registered server workspace; use transfer"), lock.Release())
	}
	tokens := tokenFiles{paths: opts.Paths}
	r, err := sqlite.Restore(ctx, opts.Backup, sqlite.Options{
		BeforeRestore: binding.Match,
		Path:          filepath.Join(opts.Paths.DataDir, StoreFile), BuildID: opts.BuildID, Clock: opts.Clock, IDs: opts.IDs,
	}, tokens.current)
	if err == nil {
		err = tokens.removeRevoked(r.Revoked)
	}
	err = errors.Join(err, lock.Release())
	if err != nil {
		return ipc.RestoreReport{}, err
	}
	out := ipc.RestoreReport{
		StoreID: r.Info.StoreID, SchemaVersion: r.Info.SchemaVersion, Recovery: r.Recovery, Tables: exportedTables(r.Manifest),
		RevokedClients: r.Revoked, UnpairedChannels: r.Unpaired, Unmerged: r.Unmerged, SearchIndexRebuilt: r.Info.SearchRebuilt,
	}
	for _, o := range r.Organizations {
		out.Organizations = append(out.Organizations, ipc.OrganizationSetting(o))
	}
	return out, nil
}

// Restore is [RestoreStore] for the running executable, as `taskline store
// restore` runs it.
func Restore(ctx context.Context, paths config.Paths, backup string) (ipc.RestoreReport, error) {
	build, err := buildinfo.Current()
	if err != nil {
		return ipc.RestoreReport{}, err
	}
	return RestoreStore(ctx, RestoreOptions{Paths: paths, BuildID: build.ID, Clock: clock.Real{}, IDs: ids.Random(), Backup: backup})
}
