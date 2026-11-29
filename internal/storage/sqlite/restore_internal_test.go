package sqlite

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// TestRestoreSurvivesACrashAtEachStep is a white-box test: no caller can
// kill a restore at a chosen step, so the test stops it there with
// Options.crash: the restore runs on a goroutine that the step ends with
// runtime.Goexit, which leaves the files as a killed process would. After a
// crash at any step the store opens, as the old store before the rename
// and as the backup after it, and the next restore removes the staging
// file the crash left and completes.
func TestRestoreSurvivesACrashAtEachStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		step     string
		restored bool
	}{
		{"checked", false},
		{"kept", false},
		{"unlogged", false},
		{"renamed", true},
	} {
		t.Run(tc.step, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			opts := func(path string) Options {
				return Options{Path: path, BuildID: "sha256:synthetic", Clock: clock.Real{}, IDs: ids.NewSequence(path)}
			}
			dir := c.TempDir()
			live := filepath.Join(dir, "taskline.sqlite")
			s, err := Open(boundedPlan(t), opts(live))
			c.Assert(err, qt.IsNil)
			oldID := s.Info().StoreID
			c.Assert(s.Close(), qt.IsNil)
			s, err = Open(boundedPlan(t), opts(filepath.Join(c.TempDir(), "other.sqlite")))
			c.Assert(err, qt.IsNil)
			backupID := s.Info().StoreID
			backup := filepath.Join(c.TempDir(), "backup.sqlite")
			c.Assert(s.Backup(boundedPlan(t), backup), qt.IsNil)
			c.Assert(s.Close(), qt.IsNil)

			o := opts(live)
			o.crash = func(step string) {
				if step == tc.step {
					runtime.Goexit()
				}
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, restoreErr := Restore(boundedPlan(t), backup, o)
				c.Errorf("the restore ended (%v) instead of stopping at %s", restoreErr, tc.step)
			}()
			<-done
			c.Assert(staging(c, dir), qt.Equals, !tc.restored, qt.Commentf("a crash before the rename leaves the staging file"))

			s, err = Open(boundedPlan(t), opts(live))
			c.Assert(err, qt.IsNil)
			want := oldID
			if tc.restored {
				want = backupID
			}
			c.Assert(s.Info().StoreID, qt.Equals, want)
			c.Assert(s.Close(), qt.IsNil)

			r, err := Restore(boundedPlan(t), backup, opts(live))
			c.Assert(err, qt.IsNil)
			c.Assert(r.Info.StoreID, qt.Equals, backupID)
			c.Assert(staging(c, dir), qt.IsFalse)
		})
	}
}

// staging reports whether dir holds a staging file of a restore.
func staging(c *qt.C, dir string) bool {
	c.Helper()
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagingPrefix) {
			return true
		}
	}
	return false
}
