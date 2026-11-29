package core_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/config"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/secrets"
)

// TestServeLocalRunsTheChannelsWithASecretStore checks that a core given
// a secret store, as Run gives it the keychain, runs the notification
// channels over the channel part of that store, and that a core without
// one runs none.
func TestServeLocalRunsTheChannelsWithASecretStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		store secrets.Store
		want  string
	}{
		{"with a secret store", &secrets.Memory{}, "running the notification channels"},
		{"without one", nil, "no notification channels run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			log := &syncBuffer{}
			serveWith(c, paths(c), core.Options{
				Secrets: tc.store, Logger: slog.New(slog.NewTextHandler(log, nil)),
				// No adapters, so no test reaches a provider.
				ChannelAdapters: []channels.Adapter{},
			})
			c.Assert(log.String(), qt.Contains, tc.want)
			other := map[bool]string{true: "no notification channels run", false: "running the notification channels"}
			c.Assert(strings.Contains(log.String(), other[tc.store != nil]), qt.IsFalse)
		})
	}
}

// serveWith runs a core with opts over p until the test ends, and returns
// once it serves.
func serveWith(c *qt.C, p config.Paths, opts core.Options) {
	c.Helper()
	ctx, cancel := context.WithCancel(c.Context())
	ready := make(chan string, 1)
	done := make(chan error, 1)
	opts.Paths, opts.BuildID, opts.Version, opts.Clock, opts.IDs = p, buildID, testVersion, clock.Real{}, ids.Random()
	opts.Ready = func(socket string) { ready <- socket }
	go func() { done <- core.ServeLocal(ctx, opts) }()
	c.Cleanup(func() {
		cancel()
		c.Check(<-done, qt.IsNil)
	})
	awaitReady(c, ready, done)
}
