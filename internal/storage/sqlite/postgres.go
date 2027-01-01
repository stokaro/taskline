package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/postgres"
)

// Physical engine changes copy even the rebuildable model caches. The
// search index is regenerated from tasks by the destination.
func canonicalTables() []string {
	tables := append(slices.Sorted(maps.Keys(exportRules())), "analysis_cache", "collection_guides")
	slices.Sort(tables)
	return tables
}

// StagePostgres is for the offline, locked server only. Installation is a
// fresh binding, independent of the store lineage and authority epoch.
func (s *Store) StagePostgres(ctx context.Context, cfg postgres.Config, installation string) (err error) {
	if s.installation != "" || s.info.AuthorityEpoch < 2 {
		return postgres.ErrFenced
	}
	db, err := cfg.Pool(postgres.Writer)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	source, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { err = finish(source, err) }()
	if stepErr := restoreAll(ctx, source); stepErr != nil {
		return stepErr
	}
	target := Store{writer: db}
	return target.installPostgres(ctx, source, installation)
}

func (s *Store) installPostgres(ctx context.Context, source *sql.Tx, installation string) error {
	return s.update(ctx, func(tx *sql.Tx) error {
		if e := postgres.Install(ctx, tx, installation); e != nil {
			return e
		}
		return postgres.Copy(ctx, source, tx, canonicalTables(), postgres.ToPostgres)
	})
}

// OpenPostgres uses the existing record decoders, transaction and command
// ports. No network connection is attempted by a local desktop.
func OpenPostgres(ctx context.Context, opts Options, cfg postgres.Config, installation string) (*Store, error) {
	return openPostgres(ctx, opts, installation, cfg.BoundPool, postgres.Verify)
}

// Bind the reader and writer to the same installation. Keep the physical
// layout check separate from the logical schema and restore checks.
func openPostgres(ctx context.Context, opts Options, installation string,
	bind func(postgres.Mode, string) (*sql.DB, error), verify func(context.Context, *sql.Tx, string) error,
) (*Store, error) {
	migs, err := migrations.All()
	if err != nil {
		return nil, err
	}
	db, err := bind(postgres.Writer, installation)
	if err != nil {
		return nil, err
	}
	s := &Store{
		writer: db, clock: opts.Clock, maxSchema: len(migs), running: map[*running]struct{}{},
		installation: installation, verifyLayout: verify,
	}
	if opts.HighWaterMark != "" {
		s.mark = &markFile{path: filepath.Clean(opts.HighWaterMark)}
	}
	if stepErr := s.initPostgres(ctx, opts, migs); stepErr != nil {
		return nil, errors.Join(stepErr, db.Close())
	}
	s.reader, err = bind(postgres.Reader, installation)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

func (s *Store) initPostgres(ctx context.Context, opts Options, migs []migrations.Migration) error {
	if stepErr := s.checkPostgres(ctx); stepErr != nil {
		return stepErr
	}
	applied, err := s.history(ctx)
	if err != nil {
		return err
	}
	if len(applied) != len(migs) {
		return ErrIncompatible
	}
	if stepErr := s.checkCompatible(ctx, applied, migs); stepErr != nil {
		return stepErr
	}
	info, err := s.bootstrap(ctx, opts)
	if err != nil {
		return err
	}
	info.SchemaVersion = len(migs)
	s.info = info
	return s.writeMark(ctx)
}

func (s *Store) checkPostgres(ctx context.Context) error {
	return s.update(ctx, func(tx *sql.Tx) error {
		if stepErr := s.verifyLayout(ctx, tx, s.installation); stepErr != nil {
			return stepErr
		}
		var registered bool
		err := tx.QueryRowContext(ctx, `SELECT authority_epoch>=2 FROM store_metadata WHERE singleton=1`).Scan(&registered)
		if err != nil || !registered {
			return errors.Join(postgres.ErrFenced, err)
		}
		return nil
	})
}

// logicalSnapshot builds an ordinary SQLite recovery image for the
// existing snapshot, replica and verification paths. PostgreSQL readers
// keep a stable view during the copy, without blocking the command writer.
func (s *Store) logicalSnapshot(ctx context.Context, path string, kind imageKind) (string, error) {
	opts := Options{Path: path, Clock: s.clock, BuildID: "postgres-snapshot"}
	db, err := openPool(ctx, opts, url.Values{"_txlock": {"immediate"}}, 1)
	if err != nil {
		return "", err
	}
	target := Store{writer: db, clock: s.clock, maxSchema: s.maxSchema}
	if stepErr := errors.Join(s.snapshotRows(ctx, opts, &target), db.Close()); stepErr != nil {
		return "", stepErr
	}
	return finishImage(ctx, path, kind)
}

func (s *Store) snapshotRows(ctx context.Context, opts Options, target *Store) (err error) {
	migs, err := migrations.All()
	if err != nil {
		return err
	}
	if _, err = target.migrate(ctx, opts, migs); err != nil {
		return err
	}
	source, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { err = finish(source, err) }()
	if stepErr := s.verifyLayout(ctx, source, s.installation); stepErr != nil {
		return stepErr
	}
	return target.update(ctx, func(tx *sql.Tx) error {
		if _, e := tx.ExecContext(ctx, "DELETE FROM schema_migrations; DELETE FROM client_kinds"); e != nil {
			return e
		}
		if e := postgres.Copy(ctx, source, tx, canonicalTables(), postgres.ToSQLite); e != nil {
			return e
		}
		return restoreAll(ctx, tx)
	})
}

// ConversionDigest covers canonical values in a stable snapshot.
func (s *Store) ConversionDigest(ctx context.Context) (sum string, err error) {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", err
	}
	defer func() { err = finish(tx, err) }()
	direction := postgres.ToPostgres
	if s.installation != "" {
		direction = postgres.ToSQLite
	}
	return postgres.Fingerprint(ctx, tx, canonicalTables(), direction)
}

// ReturnImage is a verified SQLite image for a reverse conversion. It
// retains the generation, unlike publishing a fresh recovery backup.
func (s *Store) ReturnImage(ctx context.Context, path string) error {
	if s.installation == "" {
		return postgres.ErrFenced
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if closeErr := f.Close(); closeErr != nil {
		return closeErr
	}
	_, err = s.logicalSnapshot(ctx, path, returnImage)
	return err
}
