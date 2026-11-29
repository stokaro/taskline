package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-extras/errx"
)

// Restored reports what [Restore] did.
type Restored struct {
	// Recovery is the copy of the store that the restore replaced, in the
	// backups directory, or "" when there was no store.
	Recovery string
	// Info describes the restored store as it opened.
	Info Info
	// Manifest is the manifest of an export of the restored store, which
	// a check compares with one of the store the backup came from.
	Manifest Manifest
}

// Restore replaces the store at opts.Path with the backup at src
// (docs/migrations-and-sync.md §4). The caller holds the single-instance
// lock, so no core has the store open and no other restore runs.
//
// The backup is copied with the online backup API into a staging file
// next to the store, marked as a store that has not been opened, so it
// draws a new restore generation, and opened in isolation as a store: its
// format and migration history are checked, an older schema is migrated
// and a newer one refused, and the integrity, foreign key and domain
// checks run. Only a staging store that passes all of them is activated.
// The live store, with its write-ahead log, is first copied to
// backups/pre-restore-<time>.sqlite as the recovery copy; then its log is
// removed and the staging file renamed over it, which is atomic. A
// failure before the rename leaves the live store as it was and removes
// the staging file. A crash at any point leaves either the old store, in
// full in the recovery copy, or the restored one, and possibly a staging
// file, which the next restore removes first.
func Restore(ctx context.Context, src string, opts Options) (Restored, error) {
	live := filepath.Clean(opts.Path)
	dir := filepath.Dir(live)
	if err := removeStaging(dir); err != nil {
		return Restored{}, err
	}
	tmp, err := os.CreateTemp(dir, stagingPrefix+"*.sqlite")
	if err != nil {
		return Restored{}, errx.Wrap("create the staging file", err)
	}
	staging := tmp.Name()
	err = tmp.Close()
	if err == nil {
		var r Restored
		r, err = activate(ctx, src, staging, opts)
		if err == nil {
			return r, nil
		}
	}
	return Restored{}, errors.Join(errx.Wrap("restore "+src, err), removeStore(staging))
}

// activate stages the backup at src in the file staging, checks it and
// puts it in place of the live store.
func activate(ctx context.Context, src, staging string, opts Options) (Restored, error) {
	if err := stage(ctx, src, staging); err != nil {
		return Restored{}, err
	}
	r, err := check(ctx, staging, opts)
	if err != nil {
		return Restored{}, err
	}
	opts.at("checked")
	live := filepath.Clean(opts.Path)
	recovery, err := keepRecovery(live, opts.Clock.Now().UTC().Format(backupTimeLayout))
	if err != nil {
		return Restored{}, err
	}
	r.Recovery = recovery
	opts.at("kept")
	// The log of the old store must not meet the new file: SQLite would
	// apply its frames to it. The recovery copy holds what the log held.
	if err := removeLog(live); err != nil {
		return Restored{}, err
	}
	opts.at("unlogged")
	if err := os.Rename(staging, live); err != nil {
		return Restored{}, errx.Wrap("activate the restored store", err)
	}
	opts.at("renamed")
	return r, syncPath(filepath.Dir(live))
}

// at marks a step of a restore for the crash tests ([Options.crash]).
func (o Options) at(step string) {
	if o.crash != nil {
		o.crash(step)
	}
}

// stagingPrefix starts the name of a restore's staging file and its log.
const stagingPrefix = ".restore-"

// removeStaging removes from dir the staging files of a restore that a
// crash interrupted.
func removeStaging(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errx.Wrap("look for staging files", err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), stagingPrefix) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return errx.Wrap("remove a staging file", err)
		}
	}
	return nil
}

// stage copies the database at src, read-only, to staging and marks the
// copy unopened. A source that is not a Taskline store is refused here,
// before it could open as a new, empty one.
func stage(ctx context.Context, src, staging string) error {
	db, err := sql.Open("sqlite", fileURI(filepath.Clean(src), url.Values{"mode": {"ro"}}))
	if err != nil {
		return errx.Wrap("open the backup", err)
	}
	if err := errors.Join(copyStore(ctx, db, staging), db.Close()); err != nil {
		return err
	}
	return unopened(ctx, staging)
}

// check opens the staged store in isolation, which migrates it and runs
// the integrity and foreign key checks, reads every record back through
// the domain and exports it for its manifest. It leaves the staging file
// closed, as a single file, synced.
func check(ctx context.Context, staging string, opts Options) (Restored, error) {
	opts.Path, opts.HighWaterMark = staging, ""
	s, err := Open(ctx, opts)
	if err != nil {
		return Restored{}, err
	}
	r := Restored{Info: s.Info()}
	err = s.scanRecords(ctx)
	if err == nil {
		r.Manifest, err = s.Export(ctx, io.Discard)
	}
	err = errors.Join(err, s.Close())
	if err != nil {
		return Restored{}, err
	}
	if err := toSingleFile(ctx, staging); err != nil {
		return Restored{}, err
	}
	return r, syncPath(staging)
}

func copyStore(ctx context.Context, db *sql.DB, staging string) error {
	var tables int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'store_metadata'`).
		Scan(&tables)
	if err != nil {
		return errx.Wrap("read the backup", err, ErrCorrupt)
	}
	if tables == 0 {
		return errx.ClassifyNew("the backup is not a Taskline store", ErrCorrupt)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return errx.Wrap("read the backup", err)
	}
	err = conn.Raw(func(dc any) error { return onlineBackup(dc, fileURI(staging, nil)) })
	return errors.Join(errx.Wrap("copy the backup", err), conn.Close())
}

// scanRecords reads every record back through the domain, as an upgrade
// to the newest schema does.
func (s *Store) scanRecords(ctx context.Context) error {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errx.Wrap("begin a read transaction", err)
	}
	return finish(tx, restoreAll(ctx, tx))
}

// keepRecovery copies the store at live, and its write-ahead log if it has
// one, to the backups directory under a name with the time at, synced, and
// returns the copy's path, or "" when there is no store. The copy is of
// the files as they are, so a store too damaged to open is kept as well.
func keepRecovery(live, at string) (string, error) {
	if _, err := os.Lstat(live); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	dir := filepath.Join(filepath.Dir(live), "backups")
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", errx.Wrap("create the backup directory", err)
	}
	recovery := filepath.Join(dir, "pre-restore-"+at+".sqlite")
	if err := copyFile(live, recovery); err != nil {
		return "", err
	}
	err := copyFile(live+"-wal", recovery+"-wal")
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return "", err
	}
	return recovery, syncPath(dir)
}

// copyFile copies the file from to the new file to, synced, with mode
// 0600.
func copyFile(from, to string) (err error) {
	src, err := os.Open(filepath.Clean(from))
	if err != nil {
		return errx.Wrap("keep the recovery copy", err)
	}
	defer func() { err = errors.Join(err, errx.Wrap("keep the recovery copy", src.Close())) }()
	dst, err := os.OpenFile(filepath.Clean(to), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return errx.Wrap("keep the recovery copy", err)
	}
	_, err = io.Copy(dst, src)
	if err == nil {
		err = dst.Sync()
	}
	err = errors.Join(err, dst.Close())
	if err != nil {
		return errors.Join(errx.Wrap("keep the recovery copy", err), os.Remove(to))
	}
	return nil
}

// removeLog removes the write-ahead log and the shared-memory index of
// the store at path, where they exist.
func removeLog(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errx.Wrap("remove the log of the replaced store", err)
		}
	}
	return nil
}

// removeStore removes the database at path with its log, where they exist.
func removeStore(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return errors.Join(errx.Wrap("remove the staging file", err), removeLog(path))
}
