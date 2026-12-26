package sqlite

import (
	"database/sql"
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
// runtime.Goexit, which leaves the files as a killed process would. The
// live store is left as a crashed core leaves it, with a commit only in
// its write-ahead log. After a crash at any step the store opens, as the
// old store with that commit before the rename and as the backup after
// it, and the next restore removes the staging directory the crash left
// and completes.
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
			commitInLog(c, live)
			s, err = Open(boundedPlan(t), opts(filepath.Join(c.TempDir(), "other.sqlite")))
			c.Assert(err, qt.IsNil)
			backupID := s.Info().StoreID
			backup := filepath.Join(c.TempDir(), "backup.sqlite")
			_, err = s.Backup(boundedPlan(t), backup)
			c.Assert(err, qt.IsNil)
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
				_, restoreErr := Restore(boundedPlan(t), backup, o, nil)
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
			if !tc.restored {
				var name string
				c.Assert(s.reader.QueryRowContext(boundedPlan(t), `SELECT name FROM workspaces`).Scan(&name), qt.IsNil)
				c.Assert(name, qt.Equals, "In the log", qt.Commentf("the commit in the log survives"))
			}
			c.Assert(s.Close(), qt.IsNil)

			r, err := Restore(boundedPlan(t), backup, opts(live), nil)
			c.Assert(err, qt.IsNil)
			c.Assert(r.Info.StoreID, qt.Equals, backupID)
			c.Assert(staging(c, dir), qt.IsFalse)
		})
	}
}

// TestRestoreMergesTheLogOfACrashedCore: a restore over a store that a
// crashed core left with a commit in its log merges the log into it, so
// the recovery copy holds the commit without the log, and reports no
// unmerged log.
func TestRestoreMergesTheLogOfACrashedCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	opts := func(path string) Options {
		return Options{Path: path, BuildID: "sha256:synthetic", Clock: clock.Real{}, IDs: ids.NewSequence(path)}
	}
	live := filepath.Join(c.TempDir(), "taskline.sqlite")
	s, err := Open(boundedPlan(t), opts(live))
	c.Assert(err, qt.IsNil)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	_, err = s.Backup(boundedPlan(t), backup)
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	commitInLog(c, live)

	r, err := Restore(boundedPlan(t), backup, opts(live), nil)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Unmerged, qt.Equals, "")
	if fi, statErr := os.Stat(r.Recovery + "-wal"); statErr == nil {
		c.Assert(fi.Size(), qt.Equals, int64(0), qt.Commentf("the log was merged before the copy"))
	}
	db, err := sql.Open("sqlite", fileURI(r.Recovery, readOnly()))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	var name string
	c.Assert(db.QueryRowContext(boundedPlan(t), `SELECT name FROM workspaces`).Scan(&name), qt.IsNil)
	c.Assert(name, qt.Equals, "In the log")
}

// commitInLog leaves the store at path as a core that crashed leaves it:
// with a commit that only its write-ahead log holds. The files are copied
// while the connection that wrote the commit is open, before its close
// merges the log, and put back after it.
func commitInLog(c *qt.C, path string) {
	c.Helper()
	db, err := sql.Open("sqlite", fileURI(path, nil))
	c.Assert(err, qt.IsNil)
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(boundedPlan(c), `PRAGMA wal_autocheckpoint = 0`)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(boundedPlan(c), `UPDATE workspaces SET name = 'In the log'`)
	c.Assert(err, qt.IsNil)
	saved := c.TempDir()
	for _, suffix := range []string{"", "-wal"} {
		c.Assert(copyFile(path+suffix, filepath.Join(saved, "store"+suffix)), qt.IsNil)
	}
	c.Assert(db.Close(), qt.IsNil)
	for _, suffix := range []string{"", "-wal"} {
		c.Assert(os.Rename(filepath.Join(saved, "store"+suffix), path+suffix), qt.IsNil)
	}
	fi, err := os.Stat(path + "-wal")
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Size() > 0, qt.IsTrue, qt.Commentf("the log holds frames"))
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

// TestPrunePreRestore keeps the newest recovery copies and leaves nothing
// of an older one, its write-ahead log and shared-memory index included.
// Other files of the directory stay.
func TestPrunePreRestore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	copies := []string{
		"pre-restore-20261103T080000.000000Z.sqlite", "pre-restore-20261101T080000.000000Z.sqlite",
		"pre-restore-20261104T080000.000000Z.sqlite", "pre-restore-20261102T080000.000000Z.sqlite",
	}
	files := []string{"daily-20261101.sqlite", "pre-restore-notes.txt"}
	for _, name := range copies {
		files = append(files, name, name+"-wal", name+"-shm")
	}
	for _, name := range files {
		c.Assert(os.WriteFile(filepath.Join(dir, name), []byte("synthetic"), fileMode), qt.IsNil)
	}
	left := func() []string {
		entries, err := os.ReadDir(dir)
		c.Assert(err, qt.IsNil)
		var names []string
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), "-wal") && !strings.HasSuffix(e.Name(), "-shm") {
				names = append(names, e.Name())
				continue
			}
			_, err := os.Stat(filepath.Join(dir, e.Name()[:len(e.Name())-len("-wal")]))
			c.Assert(err, qt.IsNil, qt.Commentf("%s outlived its store", e.Name()))
		}
		return names
	}
	c.Assert(prunePreRestore(dir, len(copies)), qt.IsNil)
	c.Assert(left(), qt.HasLen, len(copies)+2)
	c.Assert(prunePreRestore(dir, 1), qt.IsNil)
	c.Assert(left(), qt.DeepEquals, []string{
		"daily-20261101.sqlite", "pre-restore-20261104T080000.000000Z.sqlite", "pre-restore-notes.txt",
	})
}
