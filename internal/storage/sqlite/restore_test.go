package sqlite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// taskTitles lists the titles of the tasks in the store.
func taskTitles(c *qt.C, path string) []string {
	c.Helper()
	f := &fixture{c: c, path: path}
	return column[string](c, f.raw(), `SELECT title FROM tasks ORDER BY title`)
}

// stagingFiles lists the staging files left in dir.
func stagingFiles(c *qt.C, dir string) []string {
	c.Helper()
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".restore-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// TestRestoreBringsBackTheBackup: a backup restored over a store that
// changed since gives the store the backup's data, checked by the
// manifest of an export, which equals the one taken when the backup was
// made, and a new restore generation, so its feed has a new epoch. The
// replaced store is kept as the recovery copy and still opens with the
// later data. No staging file is left.
func TestRestoreBringsBackTheBackup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seed(c, f, s)
	_, want := export(c, s)
	before := epochOf(c, f, s)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(s.Backup(bounded(t), backup), qt.IsNil)
	commitTask(c, f, s, "Later")
	c.Assert(s.Close(), qt.IsNil)

	r, err := sqlite.Restore(bounded(t), backup, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(r.Manifest.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the restored data is the backed-up data"))
	c.Assert(r.Manifest.ChangeSeqs, qt.DeepEquals, want.ChangeSeqs)
	c.Assert(r.Info.StoreID, qt.Equals, s.Info().StoreID)
	c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"Exported"})
	c.Assert(filepath.Dir(r.Recovery), qt.Equals, filepath.Join(filepath.Dir(f.path), "backups"))
	c.Assert(filepath.Base(r.Recovery), qt.Matches, `pre-restore-\d{8}T\d{6}\.\d{6}Z\.sqlite`)
	c.Assert(taskTitles(c, r.Recovery), qt.DeepEquals, []string{"Exported", "Later"})
	c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)

	restored := f.open()
	c.Assert(epochOf(c, f, restored).Epoch, qt.Not(qt.Equals), before.Epoch)
	_, got := export(c, restored)
	c.Assert(got.Tables, qt.DeepEquals, want.Tables, qt.Commentf("opening the restored store changes no data"))
}

// TestRestoreWithoutAStore: a restore into a data directory without a
// store keeps no recovery copy.
func TestRestoreWithoutAStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(s.Backup(bounded(t), backup), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	empty := newFixture(c)
	r, err := sqlite.Restore(bounded(t), backup, empty.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(r.Recovery, qt.Equals, "")
	c.Assert(empty.open().Info().StoreID, qt.Equals, s.Info().StoreID)
}

// TestRestoreMigratesAnOlderBackup: a backup of an older schema is
// migrated in staging, with the usual pre-migration backup, and restored
// at the newest schema.
func TestRestoreMigratesAnOlderBackup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	old := newUpgradeFixture(c)
	s := old.open()
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	c.Assert(s.Backup(bounded(t), backup), qt.IsNil)
	f := newFixture(c)
	r, err := sqlite.Restore(bounded(t), backup, f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(r.Info.SchemaVersion, qt.Equals, newest(c))
	c.Assert(r.Info.Backup, qt.Matches, `.*/backups/pre-migration-1-to-\d+-.*\.sqlite`)
	c.Assert(f.open().Info().StoreID, qt.Equals, s.Info().StoreID)
}

// TestRestoreRefusesABadBackup: a backup that is missing, not a database,
// not a Taskline store, inconsistent, holding a record the domain refuses
// or of a newer schema is refused before activation: the live store and
// its data stay, and neither a staging file nor a recovery copy is left.
func TestRestoreRefusesABadBackup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// make writes the backup at path.
		make  func(c *qt.C, path string)
		class error
		msg   string
	}{
		{"missing", func(*qt.C, string) {}, nil, `restore .*: read the backup: .*`},
		{"not a database", func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, []byte(strings.Repeat("not SQLite ", 100)), 0o600), qt.IsNil)
		}, sqlite.ErrCorrupt, `restore .*: read the backup: .*`},
		{"empty", func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, nil, 0o600), qt.IsNil)
		}, sqlite.ErrCorrupt, `restore .*: the backup is not a Taskline store`},
		{"inconsistent", func(c *qt.C, path string) {
			backupOf(c, path)
			(&fixture{c: c, path: path}).exec(`UPDATE workspace_members SET principal_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'`)
		}, sqlite.ErrCorrupt, `restore .*: foreign key check failed: .*`},
		{"a record the domain refuses", func(c *qt.C, path string) {
			backupOf(c, path)
			(&fixture{c: c, path: path}).exec(`UPDATE tasks SET title = 'Pad' || char(1) || 'ding'`)
		}, nil, `restore .*: .*the title contains a control character`},
		{"a newer schema", func(c *qt.C, path string) {
			f := &fixture{c: c, path: path, clock: newClock(), ids: newFixture(c).ids}
			fsys := fstest.MapFS{fmt.Sprintf("%04d_later.sql", newest(c)+1): &fstest.MapFile{Data: []byte(`CREATE TABLE later (x INTEGER) STRICT;`)}}
			for _, m := range builtIn(c) {
				fsys[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
			}
			migs, err := migrations.Load(fsys)
			c.Assert(err, qt.IsNil)
			s, err := sqlite.Open(bounded(c), f.options(migs))
			c.Assert(err, qt.IsNil)
			c.Assert(s.Close(), qt.IsNil)
		}, sqlite.ErrIncompatible, `restore .*: the store has schema version \d+, but this build supports at most \d+`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			seed(c, f, s)
			_, want := export(c, s)
			c.Assert(s.Close(), qt.IsNil)
			backup := filepath.Join(c.TempDir(), "backup.sqlite")
			tc.make(c, backup)

			_, err := sqlite.Restore(bounded(t), backup, f.options(nil))
			c.Assert(err, qt.ErrorMatches, tc.msg)
			if tc.class != nil {
				c.Assert(err, qt.ErrorIs, tc.class)
			}
			c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)
			_, err = os.Stat(filepath.Join(filepath.Dir(f.path), "backups"))
			c.Assert(err, qt.ErrorIs, os.ErrNotExist, qt.Commentf("no recovery copy"))
			_, got := export(c, f.open())
			c.Assert(got.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the live store is untouched"))
		})
	}
}

// backupOf writes a backup of a new store with a task at path.
func backupOf(c *qt.C, path string) {
	c.Helper()
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Backed up")
	c.Assert(s.Backup(bounded(c), path), qt.IsNil)
}

// TestRestoreFailsBeforeActivation: when the recovery copy cannot be
// kept, the restore fails and leaves the live store, which holds its
// data, and no staging file. A directory the restore cannot list, write
// or clear of an old staging file fails it before it begins.
func TestRestoreFailsBeforeActivation(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	commitTask(c, f, s, "Live")
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backupOf(c, backup)
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(filepath.Dir(f.path), "backups"), nil, 0o600), qt.IsNil)

	_, err := sqlite.Restore(bounded(t), backup, f.options(nil))
	c.Assert(err, qt.ErrorMatches, `restore .*: create the backup directory: .*`)
	c.Assert(stagingFiles(c, filepath.Dir(f.path)), qt.HasLen, 0)
	c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"Live"})

	dir := filepath.Join(c.TempDir(), "readonly")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	setMode(c, dir, 0o500)
	c.Cleanup(func() { setMode(c, dir, 0o700) })
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(dir, "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids})
	c.Assert(err, qt.ErrorMatches, `create the staging file: .*`)
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(dir, "missing", "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids})
	c.Assert(err, qt.ErrorMatches, `look for staging files: .*`)

	stuck := c.TempDir()
	c.Assert(os.MkdirAll(filepath.Join(stuck, ".restore-1.sqlite", "inside"), 0o700), qt.IsNil)
	_, err = sqlite.Restore(bounded(t), backup,
		sqlite.Options{Path: filepath.Join(stuck, "taskline.sqlite"), BuildID: build, Clock: f.clock, IDs: f.ids})
	c.Assert(err, qt.ErrorMatches, `remove a staging file: .*`)
}
