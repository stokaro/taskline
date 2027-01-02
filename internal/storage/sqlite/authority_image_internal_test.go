package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/postgres"
)

// Use a local relational source with the same canonical rows. Exercise
// the entire logical copy even on hosts without PostgreSQL. The live
// PostgreSQL suite checks the physical layout, locks and dialect.
func TestLogicalServerImages(t *testing.T) {
	c := qt.New(t)
	ctx := boundedPlan(t)
	root := t.TempDir()
	opts := Options{
		Path: filepath.Join(root, "server.sqlite"), Clock: fixedClock{}, BuildID: "test", IDs: ids.NewSequence(t.Name()),
	}
	db, err := Open(ctx, opts)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	const installation = "ac790051-988f-4f5c-bb29-94603e010da2"
	bind := func(mode postgres.Mode, id string) (*sql.DB, error) {
		c.Assert(id, qt.Equals, installation)
		pool, openErr := sql.Open("sqlite", fileURI(opts.Path, nil))
		if openErr != nil {
			return nil, openErr
		}
		if mode == postgres.Writer {
			pool.SetMaxOpenConns(1)
		}
		return pool, nil
	}
	current := installation
	verify := func(ctx context.Context, tx *sql.Tx, id string) error {
		if id != current {
			return postgres.ErrFenced
		}
		_, execErr := tx.ExecContext(ctx, "SELECT 1")
		return execErr
	}
	// No writer registration. Possession of a matching binding is insufficient.
	_, err = openPostgres(ctx, opts, installation, bind, verify)
	c.Assert(err, qt.ErrorIs, postgres.ErrFenced)
	c.Assert(db.RegisterServer(ctx), qt.IsNil)
	c.Assert(db.RegisterServer(ctx), qt.IsNil)
	c.Assert(db.Info().AuthorityEpoch, qt.Equals, int64(2))
	c.Assert(db.installPostgres(ctx, nil, installation), qt.ErrorMatches, "(?s).*invalid PostgreSQL configuration.*")
	// pg_sequences supplies the sequence high-water marks even after a purge.
	_, err = db.writer.ExecContext(ctx, `UPDATE store_metadata SET restore_generation=7 WHERE singleton=1;
 CREATE VIEW pg_sequences AS
 SELECT 'taskline' AS schemaname,'context_changes_sequence_seq' AS sequencename,42 AS last_value
 UNION ALL SELECT 'taskline','context_feedback_sequence_seq',31`)
	c.Assert(err, qt.IsNil)
	opts.HighWaterMark = filepath.Join(root, "mark.json")
	source, err := openPostgres(ctx, opts, installation, bind, verify)
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(source.Close(), qt.IsNil) })
	c.Assert(source.Info(), qt.Equals, db.Info())
	mark, err := os.ReadFile(opts.HighWaterMark)
	c.Assert(err, qt.IsNil)
	hw, ok := decodeMark(mark)
	c.Assert(ok, qt.IsTrue)
	c.Assert(hw.StoreID, qt.Equals, source.Info().StoreID)
	c.Assert(hw.Generation, qt.Equals, int64(7))
	c.Assert(source.Check(ctx), qt.IsNil)
	before, err := source.ConversionDigest(ctx)
	c.Assert(err, qt.IsNil)

	image := filepath.Join(root, "return.sqlite")
	c.Assert(source.ReturnImage(ctx, image), qt.IsNil)
	c.Assert(source.ReturnImage(ctx, image), qt.ErrorIs, os.ErrExist)
	c.Assert(CompactReplica(ctx, image), qt.IsNil)
	checkImage(c, image, source.Info(), 7)
	backup := filepath.Join(root, "saved.sqlite")
	_, err = source.Backup(ctx, backup)
	c.Assert(err, qt.IsNil)
	checkImage(c, backup, source.Info(), 0)
	after, err := source.ConversionDigest(ctx)
	c.Assert(err, qt.IsNil)
	c.Assert(after, qt.Equals, before)
	// If the sequence catalog disappears after binding, the data rows
	// alone cannot establish that the restored cursor will be safe.
	_, err = db.writer.ExecContext(ctx, "DROP VIEW pg_sequences")
	c.Assert(err, qt.IsNil)
	partial := filepath.Join(root, "unverified.sqlite")
	_, err = source.Backup(ctx, partial)
	c.Assert(err, qt.ErrorMatches, "(?s).*no such table: pg_sequences.*")
	_, err = os.Stat(partial)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	current = "retired"
	c.Assert(source.Check(ctx), qt.ErrorIs, postgres.ErrFenced)
	_, err = source.Backup(ctx, filepath.Join(root, "retired.sqlite"))
	c.Assert(err, qt.ErrorIs, postgres.ErrFenced)
}

func checkImage(c *qt.C, path string, info Info, generation int64) {
	c.Helper()
	db, err := sql.Open("sqlite", fileURI(path, nil))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(db.Close(), qt.IsNil) })
	var identity string
	var epoch, restore, changes, feedback int64
	err = db.QueryRowContext(c.Context(), `SELECT store_id, authority_epoch,restore_generation,
 (SELECT seq FROM sqlite_sequence WHERE name='context_changes'),
 (SELECT seq FROM sqlite_sequence WHERE name='context_feedback')
 FROM store_metadata WHERE singleton=1`).Scan(&identity, &epoch, &restore, &changes, &feedback)
	c.Assert(err, qt.IsNil)
	c.Assert(identity, qt.Equals, info.StoreID)
	c.Assert(epoch, qt.Equals, info.AuthorityEpoch)
	c.Assert(restore, qt.Equals, generation)
	c.Assert(changes, qt.Equals, int64(42))
	c.Assert(feedback, qt.Equals, int64(31))
}

func TestCompactReplicaRequiresAnExistingImageAndDropsFreePages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ctx := boundedPlan(t)
	path := filepath.Join(t.TempDir(), "copy.sqlite")
	c.Assert(CompactReplica(ctx, path), qt.IsNotNil)
	_, err := os.Stat(path)
	c.Assert(err, qt.ErrorIs, os.ErrNotExist)
	db, err := sql.Open("sqlite", fileURI(path, nil))
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(ctx, `PRAGMA auto_vacuum=NONE;
 CREATE TABLE content(id INTEGER PRIMARY KEY, payload BLOB);
 INSERT INTO content VALUES (1,'keep'),(2,zeroblob(262144));
 DELETE FROM content WHERE id=2;`)
	c.Assert(err, qt.IsNil)
	var free int
	c.Assert(db.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free), qt.IsNil)
	c.Assert(free > 0, qt.IsTrue)
	c.Assert(db.Close(), qt.IsNil)
	c.Assert(CompactReplica(ctx, path), qt.IsNil)
	compact, err := sql.Open("sqlite", fileURI(path, nil))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(compact.Close(), qt.IsNil) })
	c.Assert(compact.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free), qt.IsNil)
	c.Assert(free, qt.Equals, 0)
	var kept string
	c.Assert(compact.QueryRowContext(ctx, "SELECT payload FROM content WHERE id=1").Scan(&kept), qt.IsNil)
	c.Assert(kept, qt.Equals, "keep")
}
