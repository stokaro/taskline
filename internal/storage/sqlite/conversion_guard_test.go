package sqlite_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/storage/postgres"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// A desktop cannot become a PostgreSQL owner by pointing at a database.
// These refusals must also work on machines with no PostgreSQL installation.
func TestConversionRequiresRegisteredAuthority(t *testing.T) {
	c := qt.New(t)
	f := newFixture(c)
	db := f.open()
	start, err := db.ConversionDigest(bounded(c))
	c.Assert(err, qt.IsNil)
	seed(c, f, db)
	populated, err := db.ConversionDigest(bounded(c))
	c.Assert(err, qt.IsNil)
	c.Assert(populated, qt.Not(qt.Equals), start)
	opts := f.options(nil)
	cfg := postgres.Config{Host: t.TempDir(), Port: 5443, Database: "empty", User: "reader"}
	const installation = "ac790051-988f-4f5c-bb29-94603e010da2"
	c.Assert(db.StagePostgres(bounded(c), cfg, installation), qt.ErrorIs, postgres.ErrFenced)
	image := filepath.Join(t.TempDir(), "out.sqlite")
	c.Assert(db.ReturnImage(bounded(c), image), qt.ErrorIs, postgres.ErrFenced)
	_, err = os.Stat(image)
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	_, manifest := export(c, db)
	original := db.Info()
	backup := filepath.Join(t.TempDir(), "saved.sqlite")
	backUp(c, db, backup)
	c.Assert(db.Close(), qt.IsNil)
	opts.Path = filepath.Join(t.TempDir(), "registered.sqlite")
	result, err := sqlite.PrepareTransfer(bounded(c), backup, opts, manifest, original.AuthorityEpoch)
	c.Assert(err, qt.IsNil)
	c.Assert(result.Info.AuthorityEpoch, qt.Equals, int64(2))
	owner, err := sqlite.Open(bounded(c), opts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(owner.Close(), qt.IsNil) })
	before, err := owner.ConversionDigest(bounded(c))
	c.Assert(err, qt.IsNil)
	c.Assert(before, qt.Not(qt.Equals), populated)
	c.Assert(owner.StagePostgres(bounded(c), postgres.Config{}, installation), qt.ErrorMatches, "invalid PostgreSQL configuration")
	c.Assert(owner.StagePostgres(bounded(c), cfg, installation), qt.ErrorMatches, ".*PostgreSQL connection unavailable")
	after, err := owner.ConversionDigest(bounded(c))
	c.Assert(err, qt.IsNil)
	c.Assert(after, qt.Equals, before)
	_, err = sqlite.OpenPostgres(bounded(c), opts, postgres.Config{}, installation)
	c.Assert(err, qt.ErrorMatches, "invalid PostgreSQL configuration")
	_, err = sqlite.OpenPostgres(bounded(c), opts, cfg, installation)
	c.Assert(err, qt.ErrorMatches, ".*PostgreSQL connection unavailable")
}

func TestRestoreAuthorityVetoPreservesNewWrites(t *testing.T) {
	c := qt.New(t)
	f := newFixture(c)
	db := f.open()
	original := db.Info()
	backup := filepath.Join(t.TempDir(), "saved.sqlite")
	backUp(c, db, backup)
	seed(c, f, db)
	_, wanted := export(c, db)
	c.Assert(db.Close(), qt.IsNil)
	opts := f.options(nil)
	veto := errors.New("declined by authority")
	var seen []sqlite.Info
	opts.BeforeRestore = func(info sqlite.Info) error {
		seen = append(seen, info)
		return veto
	}
	_, err := sqlite.Restore(bounded(c), backup, opts, keepAll)
	c.Assert(err, qt.ErrorIs, veto)
	c.Assert(seen, qt.HasLen, 1)
	c.Assert(seen[0].StoreID, qt.Equals, original.StoreID)
	c.Assert(seen[0].AuthorityEpoch, qt.Equals, original.AuthorityEpoch)
	live := f.open()
	_, got := export(c, live)
	c.Assert(got.Tables, qt.DeepEquals, wanted.Tables)
}
