package server

import (
	"context"
	"os"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// Keep the runtime path below the Darwin Unix socket path limit.
func pushRuntimeDir(c *qt.C) string {
	c.Helper()
	dir, err := os.MkdirTemp("/tmp", "tlw")
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(os.RemoveAll(dir), qt.IsNil) })
	return dir
}

func TestWebPushReadsOnlyFromAnActiveWorkspace(t *testing.T) {
	c := qt.New(t)
	cfg := Config{Directory: Directory(t.TempDir()), Runtime: pushRuntimeDir(c)}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, err := cfg.due(ctx)
	c.Assert(err, qt.IsNotNil)
	ready := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- core.ServeLocal(ctx, core.Options{
			Paths: cfg.paths(), BuildID: "push-test", Version: "test", Clock: clock.Real{}, IDs: ids.Random(),
			Ready: func(string) { ready <- struct{}{} },
		})
	}()
	select {
	case <-ctx.Done():
		c.Fatal(ctx.Err())
	case serveErr := <-done:
		c.Fatalf("stopped before serving: %v", serveErr)
	case <-ready:
	}
	alerts, err := cfg.notifications().Alerts(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(alerts, qt.HasLen, 0)
	cancel()
	c.Assert(<-done, qt.IsNil)
}
