package server

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
	"github.com/stokaro/taskline/internal/transport/remote"
)

func (cfg Config) access() (remote.Access, error) {
	a, err := cfg.Directory.Access()
	if err != nil {
		return remote.Access{}, err
	}
	b, err := transfer.Guard(cfg.paths().DataDir, a.ServerID)
	if err != nil {
		return remote.Access{}, err
	}
	a.Epoch = b.Epoch
	return a, nil
}

// snapshot is available to the native owner's authenticated device.
// Restore into an isolated copy to fence grants, drop transient guides,
// remove channel pairing material and verify all canonical rows.
func (cfg Config) snapshot(ctx context.Context, client *local.Client) (snap remote.Snapshot, err error) {
	dir, err := os.MkdirTemp(string(cfg.Directory), ".snapshot-")
	if err != nil {
		return remote.Snapshot{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	src := filepath.Join(dir, "source.sqlite")
	var backup ipc.BackupResult
	if callErr := client.Call(ctx, ipc.MethodStoreBackup, ipc.StoreFileParams{Path: src}, &backup); callErr != nil {
		return remote.Snapshot{}, callErr
	}
	path := filepath.Join(dir, "replica.sqlite")
	opts := sqlite.Options{Path: path, Clock: clock.Real{}, IDs: ids.Random(), BuildID: client.Hello().Server.BuildID}
	result, err := sqlite.Restore(ctx, src, opts, nil)
	if err != nil {
		return remote.Snapshot{}, err
	}
	if compactErr := sqlite.CompactReplica(ctx, path); compactErr != nil {
		return remote.Snapshot{}, compactErr
	}
	seq, ok := result.Manifest.ChangeSeqs[result.Info.Workspace.String()]
	if !ok || len(result.Manifest.ChangeSeqs) != 1 {
		return remote.Snapshot{}, errors.New("expected a single workspace")
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return remote.Snapshot{}, err
	}
	return remote.Snapshot{Body: &temporary{ReadCloser: f, dir: dir}, Seq: seq}, nil
}

type temporary struct {
	io.ReadCloser
	dir string
}

func (t *temporary) Close() error { return errors.Join(t.ReadCloser.Close(), os.RemoveAll(t.dir)) }
