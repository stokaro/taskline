package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"
)

// TestVerifyPragmasFailsClosed is a white-box test: the driver honors every
// pragma in the DSN that Open builds, so the refusal for a pragma that did
// not take effect cannot be reached through Open. It guards against a
// driver update that silently ignores a DSN parameter.
func TestVerifyPragmasFailsClosed(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	// A plain connection without the store's DSN keeps SQLite's defaults.
	db, err := sql.Open("sqlite", filepath.Join(c.TempDir(), "plain.sqlite"))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })

	c.Assert(verifyPragmas(boundedPlan(t), db, map[string]string{"journal_mode": "delete", "foreign_keys": "0"}), qt.IsNil)
	err = verifyPragmas(boundedPlan(t), db, map[string]string{"journal_mode": "wal"})
	c.Assert(err, qt.ErrorIs, ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "PRAGMA journal_mode is delete, want wal")
	err = verifyPragmas(boundedPlan(t), db, map[string]string{"no_such_pragma_returns_no_row": "1"})
	c.Assert(err, qt.ErrorMatches, "read PRAGMA no_such_pragma_returns_no_row: .*")
}
