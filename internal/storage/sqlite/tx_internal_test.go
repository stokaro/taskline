package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestEndedTransactionsAreForgotten is a white-box test: a transaction is
// registered with the store only so that Close can cancel it, and one that
// stayed registered after it ended would change nothing that the API
// shows, since canceling an ended context does nothing; the store would
// only keep every transaction it ever ran. The test counts the registered
// transactions while each kind runs and after it ended.
func TestEndedTransactionsAreForgotten(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
		IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	running := func() int {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.running)
	}

	tests := []struct {
		name   string
		update bool
		fail   error
	}{
		{name: "a committed update", update: true},
		{name: "a failed update", update: true, fail: errRollBack},
		{name: "a view"},
		{name: "a failed view", fail: errRollBack},
	}
	for _, tc := range tests {
		during := -1
		inside := func() error {
			during = running()
			return tc.fail
		}
		var err error
		if tc.update {
			err = s.Update(boundedPlan(t), func(context.Context, application.Tx) error { return inside() })
		} else {
			err = s.View(boundedPlan(t), func(context.Context, application.ReadTx) error { return inside() })
		}
		if tc.fail != nil {
			c.Assert(err, qt.ErrorIs, tc.fail, qt.Commentf("%s", tc.name))
		} else {
			c.Assert(err, qt.IsNil, qt.Commentf("%s", tc.name))
		}
		c.Assert(during, qt.Equals, 1, qt.Commentf("%s is registered while it runs", tc.name))
		c.Assert(running(), qt.Equals, 0, qt.Commentf("%s is forgotten once it ended", tc.name))
	}
}

// TestCloseDoesNotWaitForever is a white-box test: a connection that never
// comes back, which the store's API cannot produce, holds Close up for
// closeWait and no longer.
func TestCloseDoesNotWaitForever(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		s, err := Open(boundedPlan(t), Options{
			Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
			IDs: ids.NewSequence(c.Name()),
		})
		c.Assert(err, qt.IsNil)
		conn, err := s.reader.Conn(t.Context())
		c.Assert(err, qt.IsNil)

		began := clock.Real{}.Now()
		c.Assert(s.Close(), qt.IsNil)
		c.Assert(clock.Real{}.Now().Sub(began), qt.Equals, closeWait)
		c.Assert(conn.Close(), qt.IsNil)
	})
}
