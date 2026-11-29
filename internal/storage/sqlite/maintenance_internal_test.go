package sqlite

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	qt "github.com/frankban/quicktest"
	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// walDatabase creates a database in WAL mode at path with one table and
// returns a connection pool that keeps it open.
func walDatabase(c *qt.C, path string) *sql.DB {
	c.Helper()
	db, err := sql.Open("sqlite", fileURI(path, url.Values{"_pragma": {"journal_mode(wal)"}}))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	_, err = db.ExecContext(boundedPlan(c), `CREATE TABLE notes (body TEXT) STRICT`)
	c.Assert(err, qt.IsNil)
	return db
}

// sqliteCode returns the SQLite result code that err carries, or 0.
func sqliteCode(err error) int {
	if e, ok := errors.AsType[*msqlite.Error](err); ok {
		return e.Code()
	}
	return 0
}

// TestOnlineBackupReportsAFailedStep is a white-box test: Backup writes to
// a temporary file of its own, so no caller can make the copy step fail.
// A destination opened read-only refuses the first page, and the backup
// reports SQLite's refusal instead of leaving a partial copy unnoticed.
func TestOnlineBackupReportsAFailedStep(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	db := walDatabase(c, filepath.Join(dir, "source.sqlite"))
	dst := filepath.Join(dir, "copy.sqlite")
	c.Assert(os.WriteFile(dst, nil, 0o600), qt.IsNil)

	conn, err := db.Conn(boundedPlan(c))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })
	err = conn.Raw(func(dc any) error { return onlineBackup(boundedPlan(c), dc, fileURI(dst, url.Values{"mode": {"ro"}})) })
	c.Assert(sqliteCode(err), qt.Equals, sqlite3.SQLITE_READONLY, qt.Commentf("%v", err))
}

// TestExportRefusesAnOmittedColumnThatIsGone is a white-box test: the
// export rules are fixed for the schema, so only a rule passed directly
// can name a column the table lacks, as one would after a migration
// renamed the column.
func TestExportRefusesAnOmittedColumnThatIsGone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	db := walDatabase(c, filepath.Join(c.TempDir(), "source.sqlite"))
	_, err := db.ExecContext(boundedPlan(c), `ALTER TABLE notes ADD COLUMN secret TEXT`)
	c.Assert(err, qt.IsNil)
	// The transaction ends in the body: the test's context is canceled
	// before cleanups run, and database/sql then rolls the transaction
	// back on its own, so a rollback in a cleanup could find it done.
	tx, err := db.BeginTx(boundedPlan(c), &sql.TxOptions{ReadOnly: true})
	c.Assert(err, qt.IsNil)
	out := &exportWriter{w: bufio.NewWriter(io.Discard)}
	_, err = exportTable(boundedPlan(c), tx, out, "notes", exportRule{omit: []string{"token_hash"}})
	c.Assert(err, qt.ErrorMatches, "export the table notes: it has no column token_hash to leave out")
	_, err = exportTable(boundedPlan(c), tx, out, "notes", exportRule{omit: []string{"secret"}})
	c.Assert(err, qt.IsNil)
	c.Assert(tx.Rollback(), qt.IsNil)
}

// TestOnlineBackupStopsWithItsContext is a white-box test for the same
// reason: the copy step is not reachable from the API, and a context
// canceled before the copy is the only way to stop it at a known step.
func TestOnlineBackupStopsWithItsContext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	db := walDatabase(c, filepath.Join(dir, "source.sqlite"))
	conn, err := db.Conn(boundedPlan(c))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })
	ctx, cancel := context.WithCancel(boundedPlan(c))
	cancel()
	err = conn.Raw(func(dc any) error { return onlineBackup(ctx, dc, fileURI(filepath.Join(dir, "copy.sqlite"), nil)) })
	c.Assert(err, qt.ErrorIs, context.Canceled)
}

// TestLeavingWALNamesTheCause is a white-box test: the copy that Backup
// switches to the rollback journal is a temporary file of its own, so no
// caller can hold it open. While another connection keeps the copy open
// in WAL mode, SQLite refuses the switch, and the error keeps SQLite's
// busy code rather than a guess at the journal mode.
func TestLeavingWALNamesTheCause(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := filepath.Join(c.TempDir(), "copy.sqlite")
	db := walDatabase(c, path)
	// The connection keeps the copy open in WAL mode while the switch runs.
	conn, err := db.Conn(boundedPlan(c))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(conn.Close(), qt.IsNil) })

	err = toSingleFile(boundedPlan(c), fileURI(path, nil))
	c.Assert(err, qt.ErrorMatches, "leave WAL mode in the backup: .*")
	c.Assert(sqliteCode(err), qt.Equals, sqlite3.SQLITE_BUSY, qt.Commentf("%v", err))
}

// TestSyncPathReportsAMissingFile is a white-box test: the store syncs
// only paths it has just created, so the failure to open one cannot be
// reached through the store's API. The error says that the file is
// missing, not merely that the sync failed.
func TestSyncPathReportsAMissingFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	err := syncPath(filepath.Join(c.TempDir(), "missing"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	c.Assert(err, qt.ErrorMatches, "sync .*/missing: .*")
}

// TestPublishFallsBackToACopy is a white-box test: no test machine has a
// file system without hard links at hand, so the test passes publish a
// link that fails as exFAT, FAT and SMB do. Publish then copies the file
// into a new one with mode 0600, and still never replaces a file; any
// other failure of the link is returned as it is.
func TestPublishFallsBackToACopy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	tmp := filepath.Join(dir, ".tmp")
	c.Assert(os.WriteFile(tmp, []byte("finished"), 0o600), qt.IsNil)
	unsupported := func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.ENOTSUP} }

	dst := filepath.Join(dir, "published")
	c.Assert(publish(tmp, dst, unsupported), qt.IsNil)
	b, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, "finished")
	fi, err := os.Stat(dst)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))

	c.Assert(publish(tmp, dst, unsupported), qt.ErrorIs, fs.ErrExist, qt.Commentf("the copy never replaces a file"))
	denied := func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EPERM} }
	c.Assert(publish(tmp, filepath.Join(dir, "denied"), denied), qt.IsNil)
	exists := func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EEXIST} }
	c.Assert(publish(tmp, filepath.Join(dir, "other"), exists), qt.ErrorIs, fs.ErrExist)
	_, err = os.Stat(filepath.Join(dir, "other"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist, qt.Commentf("no copy after another failure"))
}

// TestSearchFindingIsNarrow is a white-box test: a damaged index can be
// made to produce only some of the forms FTS5 reports, and none of the
// findings of other checks next to them. A finding is about the search
// index only in a form FTS5 writes, naming task_search; findings are all
// about it only when there is at least one and every one is.
func TestSearchFindingIsNarrow(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	about := []string{
		`fts5: corrupt structure record for table "task_search"`,
		`fts5: corruption found reading blob 2336462209025 from table "task_search"`,
		`fts5: corruption on page 3, segment 7, table "task_search"`,
		`fts5: corruption in table "task_search"`,
		`fts5: checksum mismatch for table "task_search"`,
		`malformed inverted index for FTS5 table main.task_search`,
	}
	for _, f := range about {
		c.Check(searchFinding.MatchString(f), qt.IsTrue, qt.Commentf("%s", f))
	}
	notAbout := []string{
		"ok",
		"",
		`Tree 17 page 23 cell 4: invalid page number 999`,
		`row 3 missing from index sqlite_autoindex_task_search_idx_1`,
		`wrong # of entries in index sqlite_autoindex_task_search_idx_1`,
		`NULL value in task_search_data.id`,
		`non-unique entry in index tasks_working`,
		`fts5: corruption in table "task_search_other"`,
		`fts5: corruption in table "other_search"`,
		`malformed inverted index for FTS5 table main.task_search_other`,
		`malformed inverted index for FTS5 table temp.task_search`,
		`unable to validate the inverted index for FTS5 table main.task_search: disk I/O error`,
		`fts5: missing row 4 from content table 'main'.'task_search_text'`,
		`fts5: corruption in table "task_search"; Tree 17 page 23 cell 4: invalid page number 999`,
		`Tree 17 page 23: fts5: corruption in table "task_search"`,
		`FTS5: CORRUPTION IN TABLE "TASK_SEARCH"`,
	}
	for _, f := range notAbout {
		c.Check(searchFinding.MatchString(f), qt.IsFalse, qt.Commentf("%s", f))
	}
	other := notAbout[2]
	c.Assert(aboutSearchIndex(nil), qt.IsFalse)
	c.Assert(aboutSearchIndex(about), qt.IsTrue)
	c.Assert(aboutSearchIndex([]string{about[0], other}), qt.IsFalse)
	c.Assert(aboutSearchIndex([]string{other, about[0]}), qt.IsFalse)
}

// searchIndexDB creates at path a database with a table of tasks and a
// search index over it, like the store's, and returns it.
func searchIndexDB(c *qt.C, path string) *sql.DB {
	c.Helper()
	db, err := sql.Open("sqlite", fileURI(path, nil))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	stmts := []string{
		`CREATE TABLE tasks (title TEXT NOT NULL) STRICT`,
		`CREATE VIEW task_search_text (task_rowid, title) AS SELECT rowid, title FROM tasks`,
		`CREATE VIRTUAL TABLE task_search USING fts5 (title, content = 'task_search_text', content_rowid = 'task_rowid')`,
		`INSERT INTO tasks (title) VALUES ('Renew the lease'), ('Call the plumber')`,
		`INSERT INTO task_search (task_search) VALUES ('rebuild')`,
	}
	for _, q := range stmts {
		_, err := db.ExecContext(boundedPlan(c), q)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", q))
	}
	return db
}

// damagedSearchIndexDB is [searchIndexDB] with the index's newest block
// overwritten, which FTS5's integrity check reports.
func damagedSearchIndexDB(c *qt.C, path string) *sql.DB {
	c.Helper()
	db := searchIndexDB(c, path)
	_, err := db.ExecContext(boundedPlan(c), `UPDATE task_search_data SET block = x'0000000000000000'
		WHERE id = (SELECT max(id) FROM task_search_data)`)
	c.Assert(err, qt.IsNil)
	return db
}

// TestAFindingThatSurvivesTheRebuildIsCorrupt is a white-box test: a
// rebuild makes every damaged index whole that the tests can make, so
// only a rebuild through another database leaves the finding in place.
// A finding about the search index that is still there after the rebuild
// classifies the database as corrupt, and nothing counts as repaired.
func TestAFindingThatSurvivesTheRebuildIsCorrupt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := c.TempDir()
	damaged := damagedSearchIndexDB(c, filepath.Join(dir, "damaged.sqlite"))
	elsewhere := searchIndexDB(c, filepath.Join(dir, "elsewhere.sqlite"))

	repaired, err := checkDB(boundedPlan(c), damaged, elsewhere)
	c.Assert(err, qt.ErrorIs, ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, `integrity check failed: fts5: corruption found reading blob \d+ from table "task_search"`)
	c.Assert(repaired, qt.Equals, "")

	repaired, err = checkDB(boundedPlan(c), damaged, damaged)
	c.Assert(err, qt.IsNil)
	c.Assert(repaired, qt.Matches, `the integrity check found: fts5: corruption found reading blob \d+ from table "task_search"`)
}

// TestAFailedRebuildIsReported is a white-box test: the store rebuilds
// through a connection that can write, so only a read-only one passed
// directly makes the rebuild fail. The failure is reported, and the
// damaged index is not let through.
func TestAFailedRebuildIsReported(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	path := filepath.Join(c.TempDir(), "damaged.sqlite")
	damaged := damagedSearchIndexDB(c, path)
	readOnly, err := sql.Open("sqlite", fileURI(path, readOnly()))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(readOnly.Close(), qt.IsNil) })

	repaired, err := checkDB(boundedPlan(c), damaged, readOnly)
	c.Assert(sqliteCode(err), qt.Equals, sqlite3.SQLITE_READONLY, qt.Commentf("%v", err))
	c.Assert(err, qt.ErrorMatches, `check integrity: rebuild the search index: .*`)
	c.Assert(repaired, qt.Equals, "")
}
