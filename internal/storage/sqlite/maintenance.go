package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-extras/errx"
	msqlite "modernc.org/sqlite"
)

const (
	dirMode = 0o700
	// The full check compares every index with its table; the quick one
	// skips that, which is what makes integrity_check slow on a large store.
	integrityCheck = `PRAGMA integrity_check`
	quickCheck     = `PRAGMA quick_check`
	// Pre-migration backups of at most this many schema versions are kept,
	// the P1 default of docs/migrations-and-sync.md §4.
	keptMigrationBackups = 3
	backupTimeLayout     = "20060102T150405.000000Z"
)

// migrationBackup matches the file name of a pre-migration backup. The
// submatches are the schema version migrated from and the creation time,
// whose fixed width makes text order time order.
var migrationBackup = regexp.MustCompile(`^pre-migration-(\d+)-to-\d+-(\d{8}T\d{6}\.\d{6}Z)\.sqlite$`)

// queryer runs a query; *sql.DB and *sql.Tx both do.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// execer runs a statement; *sql.DB and *sql.Tx both do.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// database runs statements and queries; *sql.DB and *sql.Tx both do.
type database interface {
	queryer
	execer
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Check runs PRAGMA integrity_check and PRAGMA foreign_key_check and reports
// any finding as [ErrCorrupt]. It repairs nothing; opening a store rebuilds
// a damaged search index ([Info.SearchRebuilt]).
func (s *Store) Check(ctx context.Context) error {
	if s.installation != "" {
		return s.checkPostgres(ctx)
	}
	_, err := checkDB(ctx, s.writer, nil)
	return err
}

// checkDB runs the full integrity check and the foreign key check through
// db and reports a problem as [ErrCorrupt]. With rebuild set, a damaged
// search index is rebuilt through it first ([inconsistency]), and checkDB
// returns the findings that the rebuild cleared, or "".
func checkDB(ctx context.Context, db queryer, rebuild execer) (string, error) {
	problem, repaired, err := inconsistency(ctx, db, integrityCheck, rebuild)
	if err != nil {
		return "", err
	}
	if problem != "" {
		return "", errx.ClassifyNew(problem, ErrCorrupt)
	}
	return repaired, nil
}

// inconsistency runs check, the full or the quick integrity check, and then
// foreign_key_check, and describes the first problem it finds, or returns
// "" when there is none.
//
// The search index holds nothing that the tasks do not, so with rebuild
// set, findings that are all about the index ([aboutSearchIndex]) are no
// problem when a rebuild through rebuild clears them: the index is rebuilt
// and check runs again, and repaired names the findings. Any other
// finding, or one that is still there after the rebuild, is a problem.
func inconsistency(ctx context.Context, q queryer, check string, rebuild execer) (problem, repaired string, err error) {
	findings, err := integrityFindings(ctx, q, check)
	if err == nil && rebuild != nil && aboutSearchIndex(findings) {
		repaired = "the integrity check found: " + strings.Join(findings, "; ")
		err = rebuildSearchIndex(ctx, rebuild)
		if err == nil {
			findings, err = integrityFindings(ctx, q, check)
		}
	}
	if err != nil {
		return "", "", errx.Wrap("check integrity", err)
	}
	if len(findings) > 0 {
		return "integrity check failed: " + strings.Join(findings, "; "), "", nil
	}
	problem, err = foreignKeyProblem(ctx, q)
	return problem, repaired, err
}

func integrityFindings(ctx context.Context, q queryer, check string) (findings []string, err error) {
	rows, err := q.QueryContext(ctx, check)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var line string
		err = rows.Scan(&line)
		if err != nil {
			return nil, err
		}
		if line != "ok" {
			findings = append(findings, line)
		}
	}
	return findings, rows.Err()
}

// foreignKeyProblem describes the first violation; one is enough to refuse
// the store.
func foreignKeyProblem(ctx context.Context, q queryer) (problem string, err error) {
	rows, err := q.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return "", errx.Wrap("check foreign keys", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	if !rows.Next() {
		return "", errx.Wrap("check foreign keys", rows.Err())
	}
	var (
		table, parent string
		rowid         sql.NullInt64
		index         int
	)
	if err = rows.Scan(&table, &rowid, &parent, &index); err != nil {
		return "", errx.Wrap("check foreign keys", err)
	}
	return "foreign key check failed: a row of " + table + " references a missing " + parent, nil
}

// PruneReceiptResults drops the stored results of receipts created before
// the given time and keeps their keys and hashes, so an old replay is still
// recognized and answered with already_applied (docs/data-model.md). It
// returns the number of receipts pruned.
func (s *Store) PruneReceiptResults(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE command_receipts SET result = NULL WHERE result IS NOT NULL AND created_at < ?`, formatTime(before))
	if err != nil {
		return 0, errx.Wrap("prune receipt results", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errx.Wrap("prune receipt results", err)
	}
	return n, nil
}

// backupTempPrefix starts the name of the temporary file a backup is
// written to.
const backupTempPrefix = ".backup-"

// BackedUp reports what [Store.Backup] did.
type BackedUp struct {
	// SearchRebuilt names the findings of the integrity check for which
	// the copy has its search index rebuilt from its tasks, or is "". The
	// copy holds the pages of the store, so the store's own index is
	// damaged as well; the next [Open] rebuilds it.
	SearchRebuilt string
}

type backuper interface {
	NewBackup(dstURI string) (*msqlite.Backup, error)
}

// Backup writes a consistent copy of the store to dst with SQLite's online
// backup API, through the driver connection that database/sql exposes with
// Conn.Raw. The copy is written to a temporary file next to dst, switched to
// a single file, checked with integrity_check and foreign_key_check and
// synced. A search index that the check finds damaged, and nothing else, is
// rebuilt in the copy, which must then pass the check
// ([BackedUp.SearchRebuilt]). Only then is the copy linked to dst; a link
// fails when dst exists, so Backup never replaces a file, and dst is either
// absent or complete. The directory of dst is created when it is missing,
// but its parent must exist. Each new directory entry is synced.
//
// The copy runs on the writer connection: read transactions go on, and
// write transactions wait until the backup is done.
func (s *Store) Backup(ctx context.Context, dst string) (BackedUp, error) {
	dst = filepath.Clean(dst)
	dir := filepath.Dir(dst)
	if err := ensureDir(dir); err != nil {
		return BackedUp{}, err
	}
	tmp, err := os.CreateTemp(dir, backupTempPrefix+"*.sqlite")
	if err != nil {
		return BackedUp{}, errx.Wrap("create the backup file", err)
	}
	tmpPath := tmp.Name()
	if err = tmp.Close(); err != nil {
		return BackedUp{}, errors.Join(errx.Wrap("create the backup file", err), os.Remove(tmpPath))
	}
	rebuilt, err := s.copyTo(ctx, tmpPath)
	if err != nil {
		return BackedUp{}, errors.Join(err, removeStore(tmpPath))
	}
	err = errors.Join(errx.Wrap("publish the backup", publish(tmpPath, dst, os.Link)),
		errx.Wrap("remove the temporary backup file", os.Remove(tmpPath)))
	if err != nil {
		return BackedUp{}, err
	}
	return BackedUp{SearchRebuilt: rebuilt}, syncPath(dir)
}

// ensureDir creates the backup directory dir when it is missing, and then
// syncs its parent.
func ensureDir(dir string) error {
	err := os.Mkdir(dir, dirMode)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return errx.Wrap("create the backup directory", err)
	}
	return syncPath(filepath.Dir(dir))
}

// publish puts the finished file tmp at dst without replacing a file
// there. A hard link does that atomically: unlike a rename, it fails when
// a file was created at dst meanwhile. A file system without hard links,
// such as exFAT, FAT or an SMB share, refuses the link; then tmp is copied
// into dst, created exclusively with mode 0600 and synced. A crash during
// that copy can leave a partial file at dst. The caller removes tmp and
// syncs the directory. Tests pass their own link.
func publish(tmp, dst string, link func(oldname, newname string) error) error {
	err := link(tmp, dst)
	if err == nil || !errors.Is(err, errors.ErrUnsupported) && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	return copyFile(tmp, dst)
}

// migrationBackupName names the backup made before migrating from one
// schema version to another at the given time.
func migrationBackupName(from, to int, at time.Time) string {
	return "pre-migration-" + strconv.Itoa(from) + "-to-" + strconv.Itoa(to) + "-" + at.UTC().Format(backupTimeLayout) + ".sqlite"
}

// pruneBackups applies the retention rule of docs/migrations-and-sync.md
// §4 to the pre-migration backups in dir. Of each schema version migrated
// from it keeps only the newest backup, since a newer copy of the same
// version holds that version's later state, and it keeps the backups of
// the keptMigrationBackups versions whose newest backup was taken last.
// The backup just made from version from, named current, always stays and
// counts as the newest of its version, whatever its time says:
// pruneBackups runs only after current was verified and published, so the
// latest verified backup survives even when the clock moved backward.
// Other files in dir are left alone.
//
// Counting versions instead of files keeps the backups of older versions.
// Each failed attempt of an upgrade backs up the same version; counted as
// files, those copies would push out the backups that a rollback to an
// older build needs.
func pruneBackups(dir, current string, from int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errx.Wrap("list the backups", err)
	}
	var others []backupFile
	for _, e := range entries {
		m := migrationBackup.FindStringSubmatch(e.Name())
		if m != nil && e.Type().IsRegular() && e.Name() != current {
			others = append(others, backupFile{name: e.Name(), from: m[1], at: m[2]})
		}
	}
	// Newest first; the name after the time only makes the order total.
	slices.SortFunc(others, func(a, b backupFile) int { return cmp.Compare(b.at+b.name, a.at+a.name) })
	kept := map[string]bool{strconv.Itoa(from): true}
	for _, b := range others {
		if !kept[b.from] && len(kept) < keptMigrationBackups {
			kept[b.from] = true
			continue
		}
		if err := os.Remove(filepath.Join(dir, b.name)); err != nil {
			return errx.Wrap("remove an old backup", err)
		}
	}
	return nil
}

// backupFile is a pre-migration backup found in the backups directory.
type backupFile struct {
	name string
	from string // the schema version, as the name spells it
	at   string // the creation time, as the name spells it
}

// copyTo copies the store to the file at path, checks the copy, which may
// rebuild its search index, and syncs it. It returns the findings that the
// rebuild cleared, or "".
func (s *Store) copyTo(ctx context.Context, path string) (string, error) {
	if s.installation != "" {
		return s.logicalSnapshot(ctx, path, recoveryImage)
	}
	conn, err := s.writer.Conn(ctx)
	if err != nil {
		return "", errx.Wrap("reserve a connection for the backup", err)
	}
	// The copy may be on any volume the owner chose, so none of its
	// connections maps the file ([storeURI]).
	uri := fileURI(path, nil)
	err = conn.Raw(func(dc any) error { return onlineBackup(ctx, dc, uri) })
	err = errors.Join(err, conn.Close())
	if err != nil {
		return "", errx.Wrap("copy the database", err)
	}
	return finishImage(ctx, path, recoveryImage)
}

type imageKind uint8

const (
	recoveryImage imageKind = iota
	returnImage
)

// Both physical and logical backups must be self-contained before the
// caller publishes them. Only a reverse conversion keeps the generation.
func finishImage(ctx context.Context, path string, kind imageKind) (string, error) {
	uri := fileURI(path, nil)
	if err := toSingleFile(ctx, uri); err != nil {
		return "", err
	}
	if kind == recoveryImage {
		if err := unopened(ctx, uri); err != nil {
			return "", err
		}
	}
	rebuilt, err := verifyBackup(ctx, path)
	if err != nil {
		return "", err
	}
	return rebuilt, syncPath(path)
}

// backupPages is how many pages one step of the online backup copies.
// The context is checked between steps.
const backupPages = 1024

// onlineBackup copies the database of the driver connection dc to dstURI
// in steps of backupPages pages and stops when ctx is done. The copy is
// still one consistent snapshot. A write through dc between steps reaches
// the copy too, and SQLite starts the copy again when another connection
// writes the source; a backup of the store runs on the writer connection,
// which the caller holds for the whole copy, so neither happens there.
func onlineBackup(ctx context.Context, dc any, dstURI string) error {
	b, ok := dc.(backuper)
	if !ok {
		return errors.New("the driver connection does not support online backup")
	}
	bk, err := b.NewBackup(dstURI)
	if err != nil {
		return err
	}
	for more := true; more && err == nil; {
		if err = ctx.Err(); err == nil {
			more, err = bk.Step(backupPages)
		}
	}
	return errors.Join(err, bk.Finish())
}

// toSingleFile switches the copy that uri opens from WAL, which the backup
// carries over in the file header, to the rollback journal. A WAL database
// is not complete without its -wal and -shm files; a backup should be one
// file.
func toSingleFile(ctx context.Context, uri string) error {
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return errx.Wrap("open the backup", err)
	}
	var mode string
	err = db.QueryRowContext(ctx, `PRAGMA journal_mode = DELETE`).Scan(&mode)
	if err == nil && mode != "delete" {
		err = errors.New("the journal mode did not change to delete")
	}
	return errors.Join(errx.Wrap("leave WAL mode in the backup", err), db.Close())
}

// unopened marks the copy that uri opens as a store that has not been
// opened as itself, with restore generation 0, so the store that opens it draws a
// generation of its own ([drawGeneration]). Restoring a copy that this
// backup made is reopening the copy, so each such restore, as often as the
// same backup is restored, gives the store a new change-feed epoch
// ([feedEpoch]): a client's position from before the restore resets
// instead of skipping the commits that the restored store numbers again.
// A copy of the database file made another way is not marked and keeps
// the generation of the store it was copied from, unless it opens behind
// the high-water mark ([markFile.behind]), which draws a new one too.
func unopened(ctx context.Context, uri string) error {
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return errx.Wrap("open the backup", err)
	}
	_, err = db.ExecContext(ctx, `UPDATE store_metadata SET restore_generation = 0 WHERE singleton = 1`)
	return errors.Join(errx.Wrap("reset the restore generation of the backup", err), db.Close())
}

// verifyBackup runs the full integrity and foreign key checks on the copy
// at path. A search index that the integrity check finds damaged, and
// nothing else, is rebuilt in the copy first ([inconsistency]); then the
// copy is written, so the caller syncs it afterwards. It returns the
// findings that the rebuild cleared, or "".
func verifyBackup(ctx context.Context, path string) (string, error) {
	db, err := sql.Open("sqlite", fileURI(path, nil))
	if err != nil {
		return "", errx.Wrap("open the backup", err)
	}
	rebuilt, err := checkDB(ctx, db, db)
	return rebuilt, errors.Join(err, db.Close())
}

// readOnly is the parameter that opens a database read-only.
func readOnly() url.Values { return url.Values{"mode": {"ro"}} }

// fileURI is the file URI that opens the database at path with the
// parameters q. No connection it opens maps the file, whatever q sets:
// the file may be a backup or a restore source on any volume the owner
// chose, and a mapped page of a file on an exFAT drive that is unplugged
// or on an SMB share that another host truncates reaches the process as
// SIGBUS instead of an I/O error.
func fileURI(path string, q url.Values) string { return mappedURI(path, q, "0") }

// storeURI is [fileURI] for the store in the data directory and for the
// copy a restore stages next to it: every connection it opens maps up to
// [mmapSize] bytes of the file (ADR 0002).
func storeURI(path string, q url.Values) string { return mappedURI(path, q, mmapSize) }

// mappedURI is the file URI that opens the database at path with the
// parameters q and maps size bytes of it.
func mappedURI(path string, q url.Values, size string) string {
	params := url.Values{}
	for name, values := range q {
		params[name] = slices.Clone(values)
	}
	params.Add("_pragma", "mmap_size("+size+")")
	u := url.URL{Scheme: "file", Path: path, RawQuery: params.Encode()}
	return u.String()
}

// syncPath fsyncs a file or directory so a rename or a written file
// survives a crash.
func syncPath(path string) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return wrapRow("sync", path, err)
	}
	return errors.Join(errx.Wrap("sync "+path, f.Sync()), f.Close())
}
