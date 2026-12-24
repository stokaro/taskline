package sqlite_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// dailyNames lists the daily backups in dir.
func dailyNames(c *qt.C, dir string) []string {
	c.Helper()
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "daily-") && strings.HasSuffix(e.Name(), ".sqlite") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestDailyBackup: the first call makes a backup, restores it in
// isolation and records it as the last verified restore; a call within a
// day makes none. A day later the next backup is made, and a backup older
// than seven days is pruned once the new one has passed. A backup dated
// after now does not count. Nothing of the restore check stays behind,
// and the temporary files a crash left are removed.
func TestDailyBackup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	_, want := export(c, s)
	dir := filepath.Join(filepath.Dir(f.path), "backups")

	first, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(filepath.Base(first.Path), qt.Matches, `daily-\d{8}T\d{6}\.\d{6}Z\.sqlite`)
	c.Assert(first.Verified.Backup, qt.Equals, filepath.Base(first.Path))
	c.Assert(first.Verified.Manifest.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the restore check read the data back"))
	c.Assert(first.Pruned, qt.HasLen, 0)
	record, err := sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(record, qt.DeepEquals, first.Verified)
	fi, err := os.Stat(filepath.Join(dir, sqlite.VerifiedRecord))
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))

	f.clock.advance(23 * time.Hour)
	again, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(again.Path, qt.Equals, "", qt.Commentf("the newest backup is less than a day old"))

	for _, name := range []string{".backup-1.sqlite", ".backup-1.sqlite-wal", "." + sqlite.VerifiedRecord + "-1"} {
		c.Assert(os.WriteFile(filepath.Join(dir, name), nil, 0o600), qt.IsNil, qt.Commentf("left by a crash"))
	}
	future := "daily-20300101T000000.000000Z.sqlite"
	copyFile(c, first.Path, filepath.Join(dir, future))
	old := "daily-20261101T000000.000000Z.sqlite"
	copyFile(c, first.Path, filepath.Join(dir, old))
	f.clock.advance(time.Hour)
	next, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(next.Path, qt.Not(qt.Equals), "")
	c.Assert(next.Pruned, qt.DeepEquals, []string{old})
	names := dailyNames(c, dir)
	c.Assert(names, qt.DeepEquals, []string{filepath.Base(first.Path), filepath.Base(next.Path), future})
	record, err = sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(record.Backup, qt.Equals, filepath.Base(next.Path))

	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	for _, e := range entries {
		c.Assert(e.Name()[0] != '.', qt.IsTrue, qt.Commentf("left behind: %s", e.Name()))
	}
	c.Assert(s.Close(), qt.IsNil)
}

// dailyAt returns the time in the name of a daily backup.
func dailyAt(c *qt.C, path string) time.Time {
	c.Helper()
	at, err := time.Parse("daily-20060102T150405.000000Z.sqlite", filepath.Base(path))
	c.Assert(err, qt.IsNil)
	return at
}

// TestDailyBackupOnTheDay: a backup is due a day after the last one to the
// microsecond, and one that is seven days old stays one more day.
func TestDailyBackupOnTheDay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	dir := filepath.Join(filepath.Dir(f.path), "backups")
	first, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	due := dailyAt(c, first.Path).Add(24 * time.Hour)
	week := "daily-" + due.Add(-7*24*time.Hour).Format("20060102T150405.000000Z") + ".sqlite"
	copyFile(c, first.Path, filepath.Join(dir, week))

	f.clock.advance(due.Sub(f.clock.Now()) - time.Millisecond) // the clock moves by a millisecond before it tells the time
	next, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(dailyAt(c, next.Path).Equal(due), qt.IsTrue, qt.Commentf("%s, want %s", next.Path, due))
	c.Assert(next.Pruned, qt.HasLen, 0)
	c.Assert(s.Close(), qt.IsNil)
}

// TestDailyBackupWithoutItsRecord: a verified backup that cannot be
// recorded is an error, and what was written of the record is removed.
func TestDailyBackupWithoutItsRecord(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	dir := filepath.Join(filepath.Dir(f.path), "backups")
	c.Assert(os.MkdirAll(filepath.Join(dir, sqlite.VerifiedRecord, "inside"), 0o700), qt.IsNil)
	_, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.ErrorMatches, "write the record of the last verified restore: .*")
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	for _, e := range entries {
		c.Assert(e.Name()[0] != '.', qt.IsTrue, qt.Commentf("left behind: %s", e.Name()))
	}
	c.Assert(s.Close(), qt.IsNil)
}

// TestDailyBackupThatFailsItsRestoreCheck: a backup whose data the
// restore check refuses is removed, and the record and the older backups,
// however old, stay.
func TestDailyBackupThatFailsItsRestoreCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Fine")
	dir := filepath.Join(filepath.Dir(f.path), "backups")
	first, err := s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.IsNil)

	f.exec(`UPDATE tasks SET title = 'Pad' || char(1) || 'ding'`)
	f.clock.advance(8 * 24 * time.Hour)
	_, err = s.DailyBackup(bounded(t), dir, f.options(nil))
	c.Assert(err, qt.ErrorMatches, `verify the restore of .*daily-.*: .*the title contains a control character`)
	c.Assert(dailyNames(c, dir), qt.DeepEquals, []string{filepath.Base(first.Path)})
	record, err := sqlite.ReadVerifiedRestore(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(record, qt.DeepEquals, first.Verified)
	c.Assert(s.Close(), qt.IsNil)
}

// TestVerifyRestoreLeavesNothing: a restore check removes the staging
// directory an interrupted one left, and its own, and refuses a file that
// is not a backup.
func TestVerifyRestoreLeavesNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(s.Close(), qt.IsNil)
	dir := c.TempDir()
	c.Assert(os.MkdirAll(filepath.Join(dir, ".verify-1", "inside"), 0o700), qt.IsNil)

	m, err := sqlite.VerifyRestore(bounded(t), backup, dir, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(m.StoreID, qt.Equals, s.Info().StoreID)
	_, err = sqlite.VerifyRestore(bounded(t), filepath.Join(dir, "missing.sqlite"), dir, f.options(nil))
	c.Assert(err, qt.ErrorMatches, `verify the restore of .*missing\.sqlite: read the backup: .*`)
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
}
