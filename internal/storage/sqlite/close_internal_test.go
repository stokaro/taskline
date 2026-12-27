package sqlite

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// Check the idle case before the parallel store tests. A leaked writer
// during Open or a Close that waits out the rollback deadline on every
// idle pool would stall hundreds of fixtures. The bubble lets us check
// that neither operation waits, without a wall-clock timing assertion.
func TestCloseIdleStoreDoesNotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		s, err := Open(boundedPlan(t), Options{
			Path: filepath.Join(c.TempDir(), "taskline.sqlite"), BuildID: "sha256:synthetic", Clock: clock.Real{},
			IDs: ids.NewSequence(c.Name()),
		})
		c.Assert(err, qt.IsNil)
		c.Assert(s.reader.Stats().Idle, qt.Equals, 1)
		c.Assert(s.writer.Stats().Idle, qt.Equals, 1)

		began := clock.Real{}.Now()
		c.Assert(s.Close(), qt.IsNil)
		c.Assert(s.reader.Stats().OpenConnections, qt.Equals, 0)
		c.Assert(s.writer.Stats().OpenConnections, qt.Equals, 0)
		c.Assert(clock.Real{}.Now(), qt.Equals, began)
	})
}
