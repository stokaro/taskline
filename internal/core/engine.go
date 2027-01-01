package core

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/stokaro/taskline/internal/core/transfer"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/storage/engine"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// ConvertStore holds the authority lock for every offline step, including
// the read of the activation receipt. No UI or network endpoint can switch it.
func ConvertStore(ctx context.Context, dir, server, build, action, config string) (result engine.Report, err error) {
	lock, err := runtime.TryLock(filepath.Join(dir, runtime.LockName))
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	binding, err := transfer.Guard(dir, server)
	if err != nil {
		return result, err
	}
	cmd := engine.Command{Options: sqlite.Options{
		Path: filepath.Join(dir, StoreFile), BuildID: build, Clock: clock.Real{}, IDs: ids.Random(),
		HighWaterMark: filepath.Join(dir, HighWaterFile),
	}, Server: server, Store: binding.StoreID, Epoch: binding.Epoch, Config: config}
	return cmd.Run(ctx, action)
}
