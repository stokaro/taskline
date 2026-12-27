package core_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/channels"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestServeLocalRunsTheChannels: a core that is given a secret store for
// channels starts the channel runner once it serves and stops it, with
// its consumer leases released, before it returns; a core without one
// runs no channels.
func TestServeLocalRunsTheChannels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		secrets channels.SecretStore
		runs    bool
	}{
		{"with a secret store", channels.NewMemorySecrets(), true},
		{"without one", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			log := &syncBuffer{}
			ctx, cancel := context.WithCancel(t.Context())
			ready := make(chan string, 1)
			done := make(chan error, 1)
			go func() {
				done <- core.ServeLocal(ctx, core.Options{
					Paths: paths(c), BuildID: buildID, Version: testVersion, Clock: clock.Real{}, IDs: ids.Random(),
					Logger: slog.New(slog.NewTextHandler(log, nil)), Ready: func(socket string) { ready <- socket },
					ChannelSecrets: tc.secrets,
				})
			}()
			awaitReady(c, ready, done)
			cancel()
			c.Assert(<-done, qt.IsNil)

			out := log.String()
			c.Assert(strings.Contains(out, "channel runner started"), qt.Equals, tc.runs)
			c.Assert(strings.Contains(out, "channel runner stopped"), qt.Equals, tc.runs)
			c.Assert(out, qt.Not(qt.Contains), "channel leases not released")
			if tc.runs {
				c.Assert(strings.Index(out, "channel runner stopped") < strings.LastIndex(out, "msg=stopped"), qt.IsTrue,
					qt.Commentf("the runner stops before the core says it stopped:\n%s", out))
			}
		})
	}
}
