package server

import (
	"context"
	"os"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local"
)

func TestCanceledSnapshotDiscardsPrivateDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	cfg := Config{Directory: Directory(dir)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// The local client must observe cancellation before any wire activity.
	_, err := cfg.snapshot(ctx, new(local.Client))
	c.Assert(err, qt.ErrorIs, context.Canceled)
	remaining, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(remaining, qt.HasLen, 0)
}
