package sqlite_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// The reports of a rebuilt search index: the finding of FTS5's integrity
// check over a damaged block, and the difference between the index and
// the tasks that the comparison at rank 1 finds.
const (
	damagedIndex = `the integrity check found: fts5: corruption found reading blob \d+ from table "task_search"`
	differentIdx = `the index did not match the tasks: .+`
)

// damageSearchIndex overwrites the newest block of the search index in the
// store at path, as a stray write would. FTS5's integrity check, which
// PRAGMA integrity_check runs, reports it; the b-tree of task_search_data
// and every other table stay sound.
func damageSearchIndex(c *qt.C, path string) {
	c.Helper()
	f := &fixture{c: c, path: path}
	f.exec(`UPDATE task_search_data SET block = x'0000000000000000' WHERE id = (SELECT max(id) FROM task_search_data)`)
	findings := column[string](c, f.raw(), `PRAGMA integrity_check`)
	c.Assert(findings, qt.HasLen, 1)
	c.Assert(findings[0], qt.Matches, `fts5: corruption found reading blob \d+ from table "task_search"`)
}

// searchTitles returns the titles of the tasks of s that the query finds.
func searchTitles(c *qt.C, f *fixture, s *sqlite.Store, query string) []string {
	c.Helper()
	hits, err := f.service(s).SearchTasks(bounded(c), application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		application.SearchTasks{Workspace: s.Info().Workspace, Query: query})
	c.Assert(err, qt.IsNil)
	out := []string{}
	for i := range hits {
		out = append(out, hits[i].Entity.Task.Record().Title)
	}
	return out
}

// seedSearch gives the store at f three tasks with words to search for.
func seedSearch(c *qt.C, f *fixture, s *sqlite.Store) {
	c.Helper()
	for _, title := range []string{"Renew the lease", "Call the plumber", "Pay the lease deposit"} {
		commitTask(c, f, s, title)
	}
}

// TestRebuildWorksOverADamagedIndex: the FTS5 rebuild deletes what the
// index held without reading it, so it makes a damaged index whole again.
func TestRebuildWorksOverADamagedIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seedSearch(c, f, s)
	c.Assert(s.Close(), qt.IsNil)
	damageSearchIndex(c, f.path)

	f.exec(`INSERT INTO task_search (task_search) VALUES ('rebuild')`)
	c.Assert(column[string](c, f.raw(), `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})
	checkIndex(c, f)
}

// TestOpenRebuildsADamagedSearchIndex: a store whose search index fails
// the integrity check, and nothing else does, opens with the index
// rebuilt from the tasks and says so; search finds the tasks, and the
// next open has nothing to rebuild. Check, which repairs nothing, reports
// the damage.
func TestOpenRebuildsADamagedSearchIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seedSearch(c, f, s)
	c.Assert(s.Info().SearchRebuilt, qt.Equals, "")
	c.Assert(s.Close(), qt.IsNil)
	damageSearchIndex(c, f.path)

	repaired := f.open()
	c.Assert(repaired.Info().SearchRebuilt, qt.Matches, damagedIndex)
	c.Assert(column[string](c, f.raw(), `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})
	checkIndex(c, f)
	c.Assert(searchTitles(c, f, repaired, "lease"), qt.DeepEquals, []string{"Renew the lease", "Pay the lease deposit"})
	c.Assert(repaired.Close(), qt.IsNil)
	clean := f.open()
	c.Assert(clean.Info().SearchRebuilt, qt.Equals, "")

	damageSearchIndex(c, f.path)
	err := clean.Check(bounded(t))
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, `integrity check failed: fts5: corruption found reading blob \d+ from table "task_search"`)
}

// TestOpenRefusesOtherDamageNextToTheSearchIndex: a finding that is not
// about the search index classifies the store as corrupt even when the
// index is damaged as well, and the index is not rebuilt then.
func TestOpenRefusesOtherDamageNextToTheSearchIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seedSearch(c, f, s)
	c.Assert(s.Close(), qt.IsNil)
	damageSearchIndex(c, f.path)
	// Redefining an index behind SQLite's back leaves its entries out of
	// step with its definition, which integrity_check reports.
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	for _, q := range []string{
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_schema SET sql = 'CREATE INDEX tasks_working ON tasks (workspace_id, id, created_at)
		      WHERE archived_at IS NULL AND deleted_at IS NULL'
		  WHERE name = 'tasks_working'`,
	} {
		_, err = conn.ExecContext(bounded(t), q)
		c.Assert(err, qt.IsNil)
	}
	c.Assert(conn.Close(), qt.IsNil)

	_, err = sqlite.Open(bounded(t), f.options(nil))
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, `integrity check failed: (.*; )?fts5: corruption found reading blob \d+ from table "task_search"(; .*)?`)
	c.Assert(err, qt.ErrorMatches, `.*index tasks_working.*`)
	findings := column[string](c, f.raw(), `PRAGMA integrity_check`)
	c.Assert(strings.Join(findings, "\n"), qt.Matches, `(?s).*fts5: corruption found reading blob.*`,
		qt.Commentf("the index is left as it was"))
}

// TestBackupRebuildsADamagedSearchIndexInTheCopy: a backup of a store whose
// search index is damaged succeeds and says so: the copy has the index
// rebuilt and passes every check, and the store keeps its own damage until
// it opens again. Any other problem of the copy still fails the backup.
func TestBackupRebuildsADamagedSearchIndexInTheCopy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seedSearch(c, f, s)
	damageSearchIndex(c, f.path)

	dst := filepath.Join(c.TempDir(), "copy.sqlite")
	b, err := s.Backup(bounded(t), dst)
	c.Assert(err, qt.IsNil)
	c.Assert(b.SearchRebuilt, qt.Matches, damagedIndex)
	header, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(header[18:20], qt.DeepEquals, []byte{1, 1}, qt.Commentf("the backup is still a single file"))
	copied := &fixture{c: c, path: dst, clock: f.clock, ids: f.ids}
	c.Assert(column[string](c, copied.raw(), `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})
	checkIndex(c, copied)
	opened := copied.open()
	c.Assert(opened.Info().SearchRebuilt, qt.Equals, "", qt.Commentf("the copy's index is whole"))
	c.Assert(searchTitles(c, copied, opened, "plumber"), qt.DeepEquals, []string{"Call the plumber"})
	assertCorrupt(c, s.Check(bounded(t)))

	// A plain connection has foreign keys off, as any tool would.
	f.exec(`UPDATE workspace_members SET principal_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'`)
	dir := filepath.Join(c.TempDir(), "backups")
	_, err = s.Backup(bounded(t), filepath.Join(dir, "copy.sqlite"))
	assertCorrupt(c, err)
	c.Assert(err, qt.ErrorMatches, "foreign key check failed: a row of workspace_members references a missing principals")
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
}

// TestRestoreRebuildsADamagedSearchIndex: a backup whose search index is
// damaged is restored with the index rebuilt from its tasks, and the
// restore says so; the restored store finds its tasks.
func TestRestoreRebuildsADamagedSearchIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	seedSearch(c, f, s)
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	backUp(c, s, backup)
	c.Assert(s.Close(), qt.IsNil)
	damageSearchIndex(c, backup)

	m, err := sqlite.VerifyRestore(bounded(t), backup, c.TempDir(), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(m.Tables["tasks"].Rows, qt.Equals, 3)
	r, err := sqlite.Restore(bounded(t), backup, f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Info.SearchRebuilt, qt.Matches, damagedIndex)
	checkIndex(c, f)
	restored := f.open()
	c.Assert(restored.Info().SearchRebuilt, qt.Equals, "")
	c.Assert(searchTitles(c, f, restored, "lease"), qt.DeepEquals, []string{"Renew the lease", "Pay the lease deposit"})
}

// TestUpgradeRebuildsAnIndexThatNamesTheWrongTasks: a later migration that
// rebuilds tasks without keeping the rowids renumbers the tasks after a
// gap that a purge left, so the index names the wrong tasks, which no
// integrity check of SQLite reports. The upgrade compares the index with
// the tasks, rebuilds it and says so, and search finds the right tasks.
func TestUpgradeRebuildsAnIndexThatNamesTheWrongTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)
	s := f.open()
	svc := f.service(s)
	actor := application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"}
	ws := s.Info().Workspace
	var purged domain.Task
	for _, title := range []string{"Alpha report", "Bravo report", "Charlie report", "Delta report"} {
		res, err := svc.CreateTask(bounded(t), actor, application.CreateTask{Workspace: ws, Key: f.key(), ID: f.taskID(), Title: title})
		c.Assert(err, qt.IsNil)
		if title == "Bravo report" {
			purged = res.Task()
		}
	}
	_, err := svc.TransitionTask(bounded(t), actor, application.TransitionTask{
		Workspace: ws, Key: f.key(), ID: purged.ID(), ExpectedRevision: purged.Revision(),
		Transition: domain.Transition{Action: domain.ActionDelete},
	})
	c.Assert(err, qt.IsNil)
	f.clock.advance(window + time.Minute)
	r, err := svc.PurgeDeleted(bounded(t), s.Info().Owner, window)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Tasks, qt.Equals, 1)
	c.Assert(s.Close(), qt.IsNil)
	db := f.raw()
	c.Assert(column[string](c, db, `SELECT rowid || ' ' || title FROM tasks ORDER BY rowid`), qt.DeepEquals,
		[]string{"1 Alpha report", "3 Charlie report", "4 Delta report"}, qt.Commentf("the purge leaves a gap"))

	// The rebuild copies the rows aside, drops tasks, which drops its
	// indexes and triggers, and creates it again without copying the
	// rowids; the other tables keep their references to the tasks.
	table := column[string](c, db, `SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'tasks'`)
	rest := column[string](c, db, `SELECT sql FROM sqlite_schema
		WHERE tbl_name = 'tasks' AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY type, name`)
	c.Assert(rest, qt.HasLen, 12, qt.Commentf("six indexes and six triggers"))
	rebuild := "PRAGMA defer_foreign_keys = ON;\nCREATE TABLE tasks_copy AS SELECT * FROM tasks;\nDROP TABLE tasks;\n" +
		table[0] + ";\nINSERT INTO tasks SELECT * FROM tasks_copy;\nDROP TABLE tasks_copy;\n" + strings.Join(rest, ";\n") + ";\n"

	upgraded, err := sqlite.Open(bounded(t), f.options(withLater(c, "rebuild_tasks", rebuild)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SearchRebuilt, qt.Matches, differentIdx)
	c.Assert(column[string](c, db, `SELECT rowid || ' ' || title FROM tasks ORDER BY rowid`), qt.DeepEquals,
		[]string{"1 Alpha report", "2 Charlie report", "3 Delta report"}, qt.Commentf("the migration renumbered the tasks"))
	checkIndex(c, f)
	for _, word := range []string{"alpha", "charlie", "delta"} {
		c.Assert(searchTitles(c, f, upgraded, word), qt.DeepEquals, []string{strings.ToUpper(word[:1]) + word[1:] + " report"})
	}
	c.Assert(searchTitles(c, f, upgraded, "bravo"), qt.DeepEquals, []string{})
}

// withLater returns the built-in migrations followed by a later one, the
// next version after them, with the statements sql.
func withLater(c *qt.C, name, sql string) []migrations.Migration {
	c.Helper()
	fsys := fstest.MapFS{fmt.Sprintf("%04d_%s.sql", newest(c)+1, name): &fstest.MapFile{Data: []byte(sql)}}
	for _, m := range builtIn(c) {
		fsys[m.File] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	migs, err := migrations.Load(fsys)
	c.Assert(err, qt.IsNil)
	return migs
}

// TestUpgradeRebuildsADamagedSearchIndex: a damaged search index stops
// neither the backup before an upgrade nor the check after each
// migration. The upgrade rebuilds the index in its transaction and says
// so, and the backup holds the old schema with the index rebuilt.
func TestUpgradeRebuildsADamagedSearchIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)
	s := f.open()
	seedSearch(c, f, s)
	c.Assert(s.Close(), qt.IsNil)
	damageSearchIndex(c, f.path)

	upgraded, err := sqlite.Open(bounded(t), f.options(withLater(c, "later", `CREATE TABLE later (x INTEGER) STRICT;`)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	info := upgraded.Info()
	c.Assert(info.SchemaVersion, qt.Equals, newest(c)+1)
	c.Assert(info.SearchRebuilt, qt.Matches, damagedIndex)
	checkIndex(c, f)
	c.Assert(searchTitles(c, f, upgraded, "plumber"), qt.DeepEquals, []string{"Call the plumber"})
	backup := &fixture{c: c, path: info.Backup}
	c.Assert(column[string](c, backup.raw(), `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})
	c.Assert(column[int](c, backup.raw(), `SELECT count(*) FROM schema_migrations`), qt.DeepEquals, []int{newest(c)})
}
