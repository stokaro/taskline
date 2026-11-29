package sqlite

import (
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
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
	err = conn.Raw(func(dc any) error { return onlineBackup(dc, fileURI(dst, url.Values{"mode": {"ro"}})) })
	c.Assert(sqliteCode(err), qt.Equals, sqlite3.SQLITE_READONLY, qt.Commentf("%v", err))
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

	err = toSingleFile(boundedPlan(c), path)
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
