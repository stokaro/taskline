package sqlite_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestOpenCreatesTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s := f.open()
	info := s.Info()
	_, err := uuid.Parse(info.StoreID)
	c.Assert(err, qt.IsNil)
	c.Assert(info.AuthorityLineage, qt.Equals, info.StoreID, qt.Commentf("in P1 the lineage is the store identity"))
	c.Assert(info.AuthorityEpoch, qt.Equals, int64(1))
	c.Assert(info.SchemaVersion, qt.Equals, len(builtIn(c)))
	c.Assert(info.Owner.IsZero(), qt.IsFalse)
	c.Assert(info.Workspace.IsZero(), qt.IsFalse)
	c.Assert(info.Backup, qt.Equals, "")

	ws, err := f.service(s).Workspaces(bounded(t), application.Actor{Principal: info.Owner})
	c.Assert(err, qt.IsNil)
	c.Assert(len(ws), qt.Equals, 1)
	c.Assert(ws[0], qt.Equals, info.Workspace)

	var build, kind, role string
	err = f.raw().QueryRowContext(bounded(t), `
		SELECT s.last_migrated_build, w.kind, m.role
		  FROM store_metadata AS s, workspaces AS w JOIN workspace_members AS m ON m.workspace_id = w.id`).
		Scan(&build, &kind, &role)
	c.Assert(err, qt.IsNil)
	c.Assert([]string{build, kind, role}, qt.DeepEquals, []string{"sha256:synthetic-build", "local", "owner"})
}

func TestReopenKeepsTheIdentity(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	first, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	want := first.Info()
	c.Assert(first.Close(), qt.IsNil)

	again := f.open()
	c.Assert(again.Info(), qt.Equals, want)
}

func TestFilesAreOwnerOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s := f.open()
	f.insert(s, f.newTask(s, "Make the WAL exist"))
	for _, suffix := range []string{"", "-wal", "-shm"} {
		fi, err := os.Stat(f.path + suffix)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", suffix))
		c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600), qt.Commentf("%s", suffix))
	}
}

func TestOpenRefusesUnsafeFiles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(c *qt.C, path string)
		msg   string
	}{{
		name: "readable by others",
		setup: func(c *qt.C, path string) {
			c.Assert(os.WriteFile(path, nil, 0o600), qt.IsNil)
			setMode(c, path, 0o644)
		},
		msg: `.* is accessible to other users \(mode -rw-r--r--\); restrict it with chmod 600`,
	}, {
		name: "symbolic link",
		setup: func(c *qt.C, path string) {
			target := filepath.Join(filepath.Dir(path), "target.sqlite")
			c.Assert(os.WriteFile(target, nil, 0o600), qt.IsNil)
			c.Assert(os.Symlink(target, path), qt.IsNil)
		},
		msg: `open the database file: .*`,
	}, {
		name: "directory",
		setup: func(c *qt.C, path string) {
			c.Assert(os.Mkdir(path, 0o700), qt.IsNil)
		},
		msg: `open the database file: .*`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)

			tc.setup(c, f.path)
			_, err := sqlite.Open(bounded(t), f.options(nil))
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

func TestOpenHandlesPathsThatNeedEscaping(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	dir := filepath.Join(c.TempDir(), "Application Support", "odd ?name #1 %20")
	c.Assert(os.MkdirAll(dir, 0o700), qt.IsNil)
	f.path = filepath.Join(dir, "taskline.sqlite")
	s := f.open()
	f.insert(s, f.newTask(s, "Escaped"))
	_, err := os.Stat(f.path)
	c.Assert(err, qt.IsNil, qt.Commentf("the database must be created at the literal path"))
}

func TestSchemaRange(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	lo, hi, err := sqlite.SchemaRange()
	c.Assert(err, qt.IsNil)
	all, err := migrations.All()
	c.Assert(err, qt.IsNil)
	c.Assert([]int{lo, hi}, qt.DeepEquals, []int{1, len(all)})
}

func builtIn(c *qt.C) []migrations.Migration {
	c.Helper()
	migs, err := migrations.All()
	c.Assert(err, qt.IsNil)
	return migs
}

// newest returns the version of the newest built-in migration: the schema
// version of a store this build has upgraded.
func newest(c *qt.C) int {
	c.Helper()
	migs := builtIn(c)
	return migs[len(migs)-1].Version
}

// firstMigration returns the first built-in migration alone, the base of
// the upgrade tests (newUpgradeFixture).
func firstMigration(c *qt.C) []migrations.Migration {
	c.Helper()
	return builtIn(c)[:1]
}

// withExtra returns the first built-in migration followed by extra ones.
func withExtra(c *qt.C, extra map[string]string) []migrations.Migration {
	c.Helper()
	fsys := fstest.MapFS{}
	for _, m := range firstMigration(c) {
		fsys[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	for name, sql := range extra {
		fsys[name] = &fstest.MapFile{Data: []byte(sql)}
	}
	migs, err := migrations.Load(fsys)
	c.Assert(err, qt.IsNil)
	return migs
}

func TestUpgradeBacksUpFirst(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	f.insertAtSchema1(f.newTask(s, "Survives the upgrade"))
	c.Assert(s.Close(), qt.IsNil)

	// A later build upgrades the store.
	const upgrader = "sha256:synthetic-upgrade"
	opts := f.options(withExtra(c, map[string]string{
		"0002_add_notes.sql": "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL) STRICT;",
	}))
	opts.BuildID = upgrader
	upgraded, err := sqlite.Open(bounded(t), opts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	info := upgraded.Info()
	c.Assert(info.SchemaVersion, qt.Equals, 2)
	c.Assert(info.Backup, qt.Matches, `.*/backups/pre-migration-1-to-2-\d{8}T\d{6}\.\d{6}Z\.sqlite`)
	c.Assert(filepath.Dir(filepath.Dir(info.Backup)), qt.Equals, filepath.Dir(f.path))

	// The backup is a complete store at the old version.
	backup := &fixture{c: c, path: info.Backup, clock: f.clock, ids: f.ids, base: f.base}
	var versions, tasks int
	c.Assert(backup.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM schema_migrations`).Scan(&versions), qt.IsNil)
	c.Assert(backup.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM tasks`).Scan(&tasks), qt.IsNil)
	c.Assert([]int{versions, tasks}, qt.DeepEquals, []int{1, 1})
	fi, err := os.Stat(info.Backup)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))

	// The history names the build that applied each migration, and the
	// metadata the build that migrated last.
	var name, by, last string
	c.Assert(f.raw().QueryRowContext(bounded(t),
		`SELECT name, applied_by_build FROM schema_migrations WHERE version = 2`).Scan(&name, &by), qt.IsNil)
	c.Assert(f.raw().QueryRowContext(bounded(t),
		`SELECT last_migrated_build FROM store_metadata WHERE singleton = 1`).Scan(&last), qt.IsNil)
	c.Assert([]string{name, by, last}, qt.DeepEquals, []string{"add_notes", upgrader, upgrader})
}

func TestOpenRefusesANewerSchema(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	later := map[string]string{"0002_later.sql": "CREATE TABLE later (x INTEGER) STRICT;"}
	newer, err := sqlite.Open(bounded(t), f.options(withExtra(c, later)))
	c.Assert(err, qt.IsNil)
	c.Assert(newer.Close(), qt.IsNil)

	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrIncompatible)
	c.Assert(err, qt.ErrorMatches, "the store has schema version 2, but this build supports at most 1")
}

func TestOpenRefusesAChangedMigration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	f.open()
	edited := builtIn(c)
	edited[0].SQL += "\n-- edited after release\n"
	edited[0].Sum = strings.Repeat("0", 64)
	_, err := sqlite.Open(bounded(t), f.options(edited))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "migration 0001_initial.sql differs from the one recorded in the store")
}

func TestOpenRefusesAHistoryGap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	f.exec(`UPDATE schema_migrations SET version = 7 WHERE version = 1`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "the migration history has a gap before version 7")
}

func TestAFailedMigrationLeavesNoTrace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)

	_, err = sqlite.Open(bounded(t), f.options(withExtra(c, map[string]string{
		"0002_broken.sql": "CREATE TABLE half (x INTEGER) STRICT; INSERT INTO missing VALUES (1);",
	})))
	c.Assert(err, qt.ErrorMatches, "apply migration 0002_broken.sql: .*")

	var tables, versions int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM sqlite_schema WHERE name = 'half'`).Scan(&tables), qt.IsNil)
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM schema_migrations`).Scan(&versions), qt.IsNil)
	c.Assert([]int{tables, versions}, qt.DeepEquals, []int{0, 1}, qt.Commentf("the migration and its history row roll back together"))

	again := f.open()
	c.Assert(again.Info().SchemaVersion, qt.Equals, 1, qt.Commentf("the old build still opens the store"))
}

func TestOpenRefusesANewerDataFormat(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	f.exec(`UPDATE store_metadata SET min_writer_format = 2`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrIncompatible)
	c.Assert(err, qt.ErrorMatches, "the store needs data format 2, but this build supports 1")

	f.exec(`UPDATE store_metadata SET min_writer_format = 1, min_reader_format = 3`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorMatches, "the store needs data format 3, but this build supports 1")
}

func TestOpenRefusesAStoreWithoutExactlyOneOwner(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	f.exec(`DELETE FROM workspace_members`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "the store has 0 local owner memberships, want 1")
}

func TestOpenDetectsForeignKeyViolations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	// A plain connection has foreign keys off, as any tool would.
	f.exec(`UPDATE workspace_members SET principal_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "foreign key check failed: a row of workspace_members references a missing principals")
}

type failingIDs struct{}

func (failingIDs) NewUUID() (uuid.UUID, error) { return uuid.Nil(), errors.New("no entropy") }

func TestBootstrapFailureCreatesNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	opts := f.options(nil)
	opts.IDs = failingIDs{}
	_, err := sqlite.Open(bounded(t), opts)
	c.Assert(err, qt.ErrorMatches, "generate the store identity: no entropy")

	var n int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM store_metadata`).Scan(&n), qt.IsNil)
	c.Assert(n, qt.Equals, 0)
	f.open()
}

func TestOpenReportsAMissingDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	f.path = filepath.Join(c.TempDir(), "missing", "taskline.sqlite")
	_, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
}

func TestCanceledOpen(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	ctx, cancel := context.WithCancel(bounded(t))
	cancel()
	_, err := sqlite.Open(ctx, f.options(nil))
	c.Assert(err, qt.ErrorIs, context.Canceled)
}

func TestCloseCheckpointsTheWAL(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	f.insert(s, f.newTask(s, "Written to the WAL"))
	// A read leaves an idle connection in the reader pool too.
	_, err = f.service(s).ListTasks(bounded(t), application.Actor{Principal: s.Info().Owner},
		application.ListTasks{Workspace: s.Info().Workspace})
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)

	// The last connection to close checkpoints and removes the WAL; a
	// connection left open would keep it.
	_, err = os.Stat(f.path + "-wal")
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
}

func TestOpenRefusesAMalformedOwnerWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	// The schema refuses this ID, so only a tool that turns the CHECK
	// constraints off can store it. The integrity check on open finds it
	// before the owner is read.
	const bad = "--------------4----8----------------"
	f.exec(`PRAGMA ignore_check_constraints = ON;
		UPDATE workspaces SET id = '` + bad + `';
		UPDATE workspace_members SET workspace_id = '` + bad + `';`)
	_, err = sqlite.Open(bounded(t), f.options(nil))
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, "integrity check failed: CHECK constraint failed in workspaces")
}

// TestOpenRefusesARelativePath cannot run in parallel: it changes the
// working directory to prove that nothing is created there.
func TestOpenRefusesARelativePath(t *testing.T) {
	c := qt.New(t)
	f := newFixture(c)
	t.Chdir(c.TempDir())

	opts := f.options(nil)
	opts.Path = "taskline.sqlite"
	_, err := sqlite.Open(bounded(t), opts)
	c.Assert(err, qt.ErrorMatches, `the store path "taskline.sqlite" is not absolute`)
	entries, err := os.ReadDir(".")
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
}

// schema reports the recorded migration versions and whether table exists.
func (f *fixture) schema(table string) (versions int, exists bool) {
	f.c.Helper()
	db := f.raw()
	f.c.Assert(db.QueryRowContext(bounded(f.c), `SELECT count(*) FROM schema_migrations`).Scan(&versions), qt.IsNil)
	var n int
	f.c.Assert(db.QueryRowContext(bounded(f.c), `SELECT count(*) FROM sqlite_schema WHERE name = ?`, table).Scan(&n), qt.IsNil)
	return versions, n == 1
}

func (f *fixture) backups() []string {
	f.c.Helper()
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(f.path), "backups"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	f.c.Assert(err, qt.IsNil)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// closedStore creates a store at schema version 1 and closes it.
func (f *fixture) closedStore() {
	f.c.Helper()
	s, err := sqlite.Open(bounded(f.c), f.options(nil))
	f.c.Assert(err, qt.IsNil)
	f.c.Assert(s.Close(), qt.IsNil)
}

var addNotes = map[string]string{"0002_add_notes.sql": "CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT NOT NULL) STRICT;"}

func TestOpenReadsTheDataFormatBeforeMigrating(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	f.exec(`UPDATE store_metadata SET min_writer_format = 2`)
	_, err := sqlite.Open(bounded(t), f.options(withExtra(c, addNotes)))
	c.Assert(err, qt.ErrorIs, sqlite.ErrIncompatible)
	c.Assert(err, qt.ErrorMatches, "the store needs data format 2, but this build supports 1")
	versions, notes := f.schema("notes")
	c.Assert(versions, qt.Equals, 1)
	c.Assert(notes, qt.IsFalse, qt.Commentf("a store this build cannot use is not migrated"))
	c.Assert(f.backups(), qt.HasLen, 0)
}

// TestAMigrationThatBreaksAConstraintIsNotRecorded runs migrations that
// commit cleanly as far as SQLite is concerned at statement level but leave
// a constraint broken. The deferred foreign key would also fail the commit;
// the ignored CHECK constraint would not, and only the check before the
// history row keeps it out.
func TestAMigrationThatBreaksAConstraintIsNotRecorded(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		file string
		sql  string
		msg  string
	}{{
		name: "foreign key",
		file: "0002_orphan.sql",
		sql: `PRAGMA defer_foreign_keys = ON;
			CREATE TABLE notes (id INTEGER PRIMARY KEY) STRICT;
			INSERT INTO workspace_members (workspace_id, principal_id, role, state, created_at)
			SELECT id, 'ffffffff-ffff-4fff-bfff-ffffffffffff', 'owner', 'active', created_at FROM workspaces;`,
		msg: "migration 0002_orphan.sql leaves the store inconsistent: " +
			"foreign key check failed: a row of workspace_members references a missing principals",
	}, {
		name: "check constraint",
		file: "0002_unchecked.sql",
		sql: `CREATE TABLE notes (id INTEGER PRIMARY KEY) STRICT;
			PRAGMA ignore_check_constraints = ON;
			UPDATE workspaces SET name = '';
			PRAGMA ignore_check_constraints = OFF;`,
		msg: "migration 0002_unchecked.sql leaves the store inconsistent: integrity check failed: CHECK constraint failed in workspaces",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newUpgradeFixture(c)

			f.closedStore()
			_, err := sqlite.Open(bounded(t), f.options(withExtra(c, map[string]string{tc.file: tc.sql})))
			c.Assert(err, qt.ErrorMatches, tc.msg)
			c.Assert(err, qt.Not(qt.ErrorIs), sqlite.ErrCorrupt, qt.Commentf("the store itself is intact"))

			versions, notes := f.schema("notes")
			c.Assert(versions, qt.Equals, 1)
			c.Assert(notes, qt.IsFalse)
			again := f.open()
			c.Assert(again.Info().SchemaVersion, qt.Equals, 1, qt.Commentf("the previous version stays in place"))
		})
	}
}

// TestAMigrationWhoseBuildIsNotRecordedRollsBack has a migration install a
// trigger that refuses the update of last_migrated_build, which runs in
// the migration's transaction after its history row. The store must not
// keep a migration without the build that applied it.
func TestAMigrationWhoseBuildIsNotRecordedRollsBack(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	_, err := sqlite.Open(bounded(t), f.options(withExtra(c, map[string]string{
		"0002_keep_build.sql": `CREATE TABLE notes (id INTEGER PRIMARY KEY) STRICT;
			CREATE TRIGGER keep_build BEFORE UPDATE OF last_migrated_build ON store_metadata
			BEGIN SELECT RAISE(ABORT, 'the build stays'); END;`,
	})))
	c.Assert(err, qt.ErrorMatches, "record the migrating build: .*the build stays.*")

	versions, notes := f.schema("notes")
	c.Assert(versions, qt.Equals, 1)
	c.Assert(notes, qt.IsFalse)
	again := f.open()
	c.Assert(again.Info().SchemaVersion, qt.Equals, 1, qt.Commentf("the previous version stays in place"))
}

func TestAFailedBackupStopsTheMigration(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	dir := filepath.Join(filepath.Dir(f.path), "backups")
	c.Assert(os.Mkdir(dir, 0o500), qt.IsNil)
	c.Cleanup(func() { setMode(c, dir, 0o700) })
	_, err := sqlite.Open(bounded(t), f.options(withExtra(c, addNotes)))
	c.Assert(err, qt.ErrorMatches, "back up before migrating: create the backup file: .*")
	versions, notes := f.schema("notes")
	c.Assert(versions, qt.Equals, 1)
	c.Assert(notes, qt.IsFalse)
}

// TestUpgradeKeepsThreeVersionsOfBackups plants older pre-migration
// backups, some with times after the clock's, as a clock that moved
// backward would leave them. Of each version only the newest backup stays,
// the one just made for its own version; of the other versions, the two
// whose newest backup was taken last. Files that are not pre-migration
// backups are never touched.
func TestUpgradeKeepsThreeVersionsOfBackups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	dir := filepath.Join(filepath.Dir(f.path), "backups")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	planted := []string{
		// The backup made now holds a later state of version 1.
		"pre-migration-1-to-2-20990101T000000.000000Z.sqlite",
		// Version 7 ranks by its newest backup, before version 9, even
		// though its older copy is older than version 9's backup.
		"pre-migration-5-to-6-20940101T000000.000000Z.sqlite",
		"pre-migration-5-to-6-20950101T000000.000000Z.sqlite",
		"pre-migration-7-to-8-20100101T000000.000000Z.sqlite",
		"pre-migration-7-to-8-20900101T000000.000000Z.sqlite",
		"pre-migration-9-to-10-20800101T000000.000000Z.sqlite",
		"pre-migration-1-to-2-2099.sqlite",
		"notes.txt",
	}
	for _, name := range planted {
		c.Assert(os.WriteFile(filepath.Join(dir, name), nil, 0o600), qt.IsNil)
	}
	// Counted as a backup, the directory would rank first and push out
	// version 7.
	c.Assert(os.Mkdir(filepath.Join(dir, "pre-migration-3-to-4-20970101T000000.000000Z.sqlite"), 0o700), qt.IsNil)

	s, err := sqlite.Open(bounded(t), f.options(withExtra(c, addNotes)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	// ReadDir lists the names in byte order.
	c.Assert(f.backups(), qt.DeepEquals, []string{
		"notes.txt",
		filepath.Base(s.Info().Backup),
		"pre-migration-1-to-2-2099.sqlite",
		"pre-migration-3-to-4-20970101T000000.000000Z.sqlite",
		"pre-migration-5-to-6-20950101T000000.000000Z.sqlite",
		"pre-migration-7-to-8-20900101T000000.000000Z.sqlite",
	})
}

// backupVersions returns the backups as their version pairs, such as
// "1-to-2", in name order.
func (f *fixture) backupVersions() []string {
	f.c.Helper()
	var out []string
	for _, name := range f.backups() {
		m := backupName.FindStringSubmatch(name)
		f.c.Assert(m, qt.IsNotNil, qt.Commentf("%s is not a pre-migration backup", name))
		out = append(out, m[1])
	}
	return out
}

var backupName = regexp.MustCompile(`^pre-migration-(\d+-to-\d+)-\d{8}T\d{6}\.\d{6}Z\.sqlite$`)

// TestAFailedUpgradeLeavesTheVersionBeforeIt runs an upgrade whose first
// migration succeeds and whose second fails. The upgrade is one
// transaction, so every attempt leaves the store at version 1, which the
// build before the upgrade still opens. Each attempt backs up version 1,
// and the newest copy replaces the older one.
func TestAFailedUpgradeLeavesTheVersionBeforeIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	upgrade := withExtra(c, map[string]string{
		"0002_add_notes.sql": addNotes["0002_add_notes.sql"],
		"0003_broken.sql":    "INSERT INTO missing VALUES (1);",
	})
	var last string
	for attempt := range 3 {
		_, err := sqlite.Open(bounded(t), f.options(upgrade))
		c.Assert(err, qt.ErrorMatches, "apply migration 0003_broken.sql: .*")
		versions, notes := f.schema("notes")
		c.Assert(versions, qt.Equals, 1, qt.Commentf("attempt %d", attempt+1))
		c.Assert(notes, qt.IsFalse, qt.Commentf("the first migration rolls back with the second"))
		c.Assert(f.backupVersions(), qt.DeepEquals, []string{"1-to-3"})
		c.Assert(f.backups()[0] > last, qt.IsTrue, qt.Commentf("the newest copy of version 1 replaces the older one"))
		last = f.backups()[0]
	}
	c.Assert(f.open().Info().SchemaVersion, qt.Equals, 1, qt.Commentf("the build before the upgrade opens the store"))
}

func TestUpgradesKeepThreeVersionsOfBackups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	extra := map[string]string{}
	for v := 2; v <= 5; v++ {
		n := strconv.Itoa(v)
		extra["000"+n+"_step_"+n+".sql"] = "CREATE TABLE step_" + n + " (id INTEGER PRIMARY KEY) STRICT;"
		s, err := sqlite.Open(bounded(t), f.options(withExtra(c, extra)))
		c.Assert(err, qt.IsNil)
		c.Assert(s.Info().SchemaVersion, qt.Equals, v)
		c.Assert(s.Close(), qt.IsNil)
	}
	c.Assert(f.backupVersions(), qt.DeepEquals, []string{"2-to-3", "3-to-4", "4-to-5"})
}

// TestRepeatedAttemptsKeepOneBackupPerVersion fails the same upgrade
// again and again; each attempt backs up the same version, and only the
// newest copy stays.
func TestRepeatedAttemptsKeepOneBackupPerVersion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newUpgradeFixture(c)

	f.closedStore()
	broken := withExtra(c, map[string]string{"0002_broken.sql": "INSERT INTO missing VALUES (1);"})
	var last string
	for range 5 {
		_, err := sqlite.Open(bounded(t), f.options(broken))
		c.Assert(err, qt.ErrorMatches, "apply migration 0002_broken.sql: .*")
		c.Assert(f.backupVersions(), qt.DeepEquals, []string{"1-to-2"})
		got := f.backups()[0]
		c.Assert(got > last, qt.IsTrue, qt.Commentf("%s replaces %s", got, last))
		last = got
	}
}
