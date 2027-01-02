// Package sqlite is the SQLite adapter of the application ports, using the
// pure-Go modernc.org/sqlite driver (docs/adr/0002-sqlite-driver-and-durability.md).
//
// A store has one writer connection, so read-write transactions are
// serialized in the process, and the single-instance lock keeps other
// processes out. Readers use a separate pool of query-only connections and
// see WAL snapshots. Every connection gets the same pragmas, and Open checks
// that they took effect instead of assuming it.
package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"uuid"

	"github.com/go-extras/errx"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/storage/migrations"
)

// Store formats. A store records the minimum reader and writer format its
// contents need; a build that supports an older format must not open it.
const (
	readerFormat = 1
	writerFormat = 1
)

const (
	busyTimeout   = 5 * time.Second
	readerConns   = 4
	fileMode      = 0o600
	timeLayout    = "2006-01-02T15:04:05.000000Z"
	ownerName     = "Local owner"
	workspaceName = "Local"
)

// Classifications of store failures.
var (
	// ErrIncompatible reports a store this build cannot open: a newer
	// schema or a newer data format.
	ErrIncompatible = errx.NewSentinel("incompatible store")
	// ErrCorrupt reports a store that fails an integrity, foreign key or
	// pragma check, whose migration history does not match the build, or
	// whose stored data does not read back. It is a [domain.ErrCorruptRecord],
	// the class transports see, and a stored value that fails a domain check
	// carries no validation class (see [domain.ErrCorruptRecord]).
	ErrCorrupt = errx.NewSentinel("corrupt store", domain.ErrCorruptRecord)
	// ErrRefusedRecord reports an upgrade stopped by a stored record that
	// the schema accepts and this build's domain refuses. The store is
	// unchanged at its previous schema version; the message names the
	// record, the rule, the version, the pre-migration backup and the way
	// out.
	ErrRefusedRecord = errx.NewSentinel("record refused by the upgrade")
)

// Clock reads the current time.
type Clock interface {
	Now() time.Time
}

// IDSource creates random UUIDs.
type IDSource interface {
	NewUUID() (uuid.UUID, error)
}

// Options configure [Open].
type Options struct {
	// BeforeRestore checks the exact staged database after validation and
	// before touching the live database. It may refuse an older authority.
	BeforeRestore func(Info) error
	// Path is the absolute path of the database file. Its directory must
	// exist.
	Path string
	// BuildID identifies the running build in the migration history.
	BuildID string
	Clock   Clock
	IDs     IDSource
	// Migrations overrides the built-in migrations; tests use it to apply
	// an upgrade.
	Migrations []migrations.Migration
	// HighWaterMark is the path of the file that keeps the store's
	// high-water mark, outside the database file, or "" for none. A store
	// opened behind its mark draws a new restore generation
	// (docs/migrations-and-sync.md §2). The file's directory must exist.
	HighWaterMark string

	// crash, when set, is called at each step of [Restore] that a crash
	// could interrupt. Only the tests set it (restore_internal_test.go),
	// to stop a restore at a step, which leaves the files as a killed
	// process would.
	crash func(step string)
	// staged marks the staged copy of a restore, which is migrated without
	// a pre-migration backup: the backup being restored is that copy.
	staged bool
	// unmapped marks a store outside the data directory, the staged copy
	// of a restore check in a directory the caller chose: its connections
	// map none of the file ([storeURI]).
	unmapped bool
}

// uri is the file URI that opens the store of o at path with the
// parameters q: [storeURI] for the store in the data directory and the
// copy a restore stages next to it, [fileURI] for one o marks unmapped.
func (o Options) uri(path string, q url.Values) string {
	if o.unmapped {
		return fileURI(path, q)
	}
	return storeURI(path, q)
}

// Info describes an open store.
type Info struct {
	StoreID          string
	AuthorityLineage string
	AuthorityEpoch   int64
	SchemaVersion    int
	// Owner is the local owner principal and Workspace its private
	// workspace, both created with the store.
	Owner     domain.PrincipalID
	Workspace domain.WorkspaceID
	// Backup is the pre-migration backup Open made, or "".
	Backup string
	// SearchRebuilt says why Open rebuilt the search index from the
	// tasks, or is "" when it did not: the findings of an integrity check
	// that were all about the index, or the difference between the index
	// and the tasks that the comparison after an upgrade, or of a restored
	// copy, found. The index holds nothing the tasks do not, so a damaged
	// one does not stop the store.
	SearchRebuilt string
}

// Store is an open SQLite store.
type Store struct {
	installation string // populated only for a converted PostgreSQL authority
	verifyLayout func(context.Context, *sql.Tx, string) error
	writer       *sql.DB
	reader       *sql.DB
	info         Info
	clock        Clock
	// maxSchema is the newest schema this build knows.
	maxSchema int
	// mark keeps the high-water mark, or is nil without a mark file.
	mark *markFile
	// mu guards closed and running: the transactions that run, which
	// Close cancels ([Store.bind]).
	mu      sync.Mutex
	closed  bool
	running map[*running]struct{}
}

// running is a transaction that runs, by the function that cancels its
// context.
type running struct{ cancel context.CancelCauseFunc }

// errClosed is the cause of the cancellation of a transaction that runs
// when the store closes.
var errClosed = errors.New("the store is closed")

// SchemaRange returns the schema versions the built-in migrations support.
func SchemaRange() (minVersion, maxVersion int, err error) {
	migs, err := migrations.All()
	if err != nil {
		return 0, 0, err
	}
	return 1, len(migs), nil
}

// Open opens or creates the store at opts.Path, migrates it, checks its
// integrity and creates the local owner and workspace on first use.
func Open(ctx context.Context, opts Options) (*Store, error) {
	// The file: URI handed to SQLite would read the first element of a
	// relative path as a host name, so a relative path is refused before
	// anything is created.
	if !filepath.IsAbs(opts.Path) {
		return nil, errors.New("the store path " + strconv.Quote(opts.Path) + " is not absolute")
	}
	migs := opts.Migrations
	if migs == nil {
		var err error
		if migs, err = migrations.All(); err != nil {
			return nil, err
		}
	}
	if err := prepareFile(opts.Path); err != nil {
		return nil, err
	}
	writer, err := openPool(ctx, opts, url.Values{"_txlock": {"immediate"}}, 1)
	if err != nil {
		return nil, err
	}
	s := &Store{writer: writer, clock: opts.Clock, maxSchema: len(migs), running: map[*running]struct{}{}}
	if opts.HighWaterMark != "" {
		s.mark = &markFile{path: filepath.Clean(opts.HighWaterMark)}
	}
	err = s.init(ctx, opts, migs)
	if err != nil {
		return nil, errors.Join(err, writer.Close())
	}
	reader, err := openPool(ctx, opts, url.Values{"_query_only": {"1"}}, readerConns)
	if err != nil {
		return nil, errors.Join(err, writer.Close())
	}
	s.reader = reader
	return s, nil
}

func (s *Store) init(ctx context.Context, opts Options, migs []migrations.Migration) error {
	mig, err := s.migrate(ctx, opts, migs)
	if err != nil {
		return err
	}
	rebuilt, err := s.checkOnOpen(ctx, opts, mig)
	if err != nil {
		return err
	}
	info, err := s.bootstrap(ctx, opts)
	if err != nil {
		return err
	}
	if err := s.writeMark(ctx); err != nil {
		return err
	}
	info.SchemaVersion = len(migs)
	info.Backup = mig.backup
	info.SearchRebuilt = cmp.Or(mig.searchRebuilt, rebuilt)
	s.info = info
	return nil
}

// checkOnOpen runs the integrity and foreign key checks that every open
// runs after migrating, which rebuild a damaged search index
// ([inconsistency]). For a staged copy that mig did not upgrade, and so
// did not compare already, it then compares the search index with the
// tasks ([matchSearchIndex]): the copy may come from a store whose index
// fell out of step with its tasks. It returns why it rebuilt the index, or
// "".
func (s *Store) checkOnOpen(ctx context.Context, opts Options, mig migrated) (string, error) {
	repaired, err := checkDB(ctx, s.writer, s.writer)
	if err != nil {
		return "", err
	}
	if !opts.staged || mig.upgraded {
		return repaired, nil
	}
	differs, err := matchSearchIndex(ctx, s.writer)
	return cmp.Or(repaired, differs), err
}

// Info describes the store.
func (s *Store) Info() Info { return s.info }

// Close cancels the transactions that still run, which makes database/sql
// roll them back whether or not the function that runs in them returns,
// writes the high-water mark, synced, and closes all connections. The last
// connection to close checkpoints the WAL into the database file and
// removes it, which is the writer's: Close waits for the rollbacks
// ([closePool]).
func (s *Store) Close() error {
	s.mu.Lock()
	s.closed = true
	for r := range s.running {
		r.cancel(errClosed)
	}
	s.mu.Unlock()
	var err error
	if s.mark != nil {
		err = s.mark.close()
	}
	if s.reader != nil {
		err = errors.Join(err, closePool(s.reader))
	}
	return errors.Join(err, closePool(s.writer))
}

// closeWait bounds how long closePool waits, and closeStep is how often it
// looks. A rollback takes milliseconds; a connection that is still not
// back by then is left to end with the process.
const (
	closeWait = 2 * time.Second
	closeStep = time.Millisecond
)

// closePool closes db and waits until its connections are closed.
// [sql.DB.Close] closes the idle ones and returns; the connection of a
// canceled transaction closes later, on another goroutine, once it rolled
// back. Without the wait the file and its WAL stay open after Close.
func closePool(db *sql.DB) error {
	err := db.Close()
	limit := clock.Real{}.NewTimer(closeWait)
	defer limit.Stop()
	for db.Stats().OpenConnections > 0 {
		select {
		case <-clock.Real{}.NewTimer(closeStep).C():
		case <-limit.C():
			return err
		}
	}
	return err
}

// prepareFile creates the database file with owner-only permissions, which
// SQLite also gives the WAL and shared-memory files it creates next to it.
// An existing file must be a regular file of the current user that nobody
// else can read. The directory is synced so that a new file survives a
// crash; syncing it on every open is simpler than proving that this call
// created the file, and costs one fsync per start.
func prepareFile(path string) error {
	f, err := os.OpenFile(filepath.Clean(path), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, fileMode)
	if err != nil {
		return errx.Wrap("open the database file", err)
	}
	fi, statErr := f.Stat()
	if err := errors.Join(statErr, f.Close()); err != nil {
		return errx.Wrap("inspect the database file", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() {
		return errx.Classify(errors.New(path+" is not a regular file"), ErrCorrupt)
	}
	if !ok || int(st.Uid) != os.Geteuid() {
		return errx.Classify(errors.New(path+" is owned by another user"), ErrCorrupt)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errx.Classify(errors.New(path+" is accessible to other users (mode "+fi.Mode().Perm().String()+
			"); restrict it with chmod 600"), ErrCorrupt)
	}
	return syncPath(filepath.Dir(path))
}

// mmapSize is how many bytes of the database file a connection reads
// through a memory map instead of read calls: 256 MiB. Only the
// connections to the store in the data directory, and to the copy a
// restore stages next to it, set it ([storeURI]); see ADR 0002 for the
// measured effect and the trade-off.
const mmapSize = "268435456"

// pragmas are applied to every connection. Fullfsync and
// checkpoint_fullfsync make SQLite use F_FULLFSYNC on darwin, where fsync
// does not flush the drive cache; other systems ignore them.
func pragmas() url.Values {
	return url.Values{
		"_busy_timeout": {strconv.FormatInt(busyTimeout.Milliseconds(), 10)},
		"_foreign_keys": {"1"},
		"_journal_mode": {"WAL"},
		"_synchronous":  {"FULL"},
		"_pragma":       {"fullfsync(1)", "checkpoint_fullfsync(1)"},
	}
}

// dsn builds the file: URI of the store of opts with the pragmas and
// extra. A URI built from url.URL escapes spaces, "?" and "#" in the path,
// which a plain file name passed to the driver would not survive.
func dsn(opts Options, extra url.Values) string {
	q := pragmas()
	maps.Copy(q, extra)
	return opts.uri(opts.Path, q)
}

// openPool opens a pool of conns connections to the store of opts and
// checks that each pragma took effect, the memory map among them.
func openPool(ctx context.Context, opts Options, extra url.Values, conns int) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn(opts, extra))
	if err != nil {
		return nil, errx.Wrap("open the database", err)
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	want := map[string]string{
		"busy_timeout":         strconv.FormatInt(busyTimeout.Milliseconds(), 10),
		"foreign_keys":         "1",
		"journal_mode":         "wal",
		"synchronous":          "2",
		"fullfsync":            "1",
		"checkpoint_fullfsync": "1",
		"query_only":           "0",
		"mmap_size":            mmapSize,
	}
	if opts.unmapped {
		want["mmap_size"] = "0"
	}
	if extra.Get("_query_only") == "1" {
		want["query_only"] = "1"
	}
	if err := verifyPragmas(ctx, db, want); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// verifyPragmas fails closed when a pragma did not take effect, for example
// because a driver upgrade changed how DSN parameters are applied.
func verifyPragmas(ctx context.Context, db *sql.DB, want map[string]string) error {
	for name, value := range want {
		var got string
		if err := db.QueryRowContext(ctx, "PRAGMA "+name).Scan(&got); err != nil {
			return wrapRow("read PRAGMA", name, err)
		}
		if got != value {
			return errx.Classify(errors.New("PRAGMA "+name+" is "+got+", want "+value), ErrCorrupt)
		}
	}
	return nil
}

func formatTime(t time.Time) string { return domain.Instant(t).Format(timeLayout) }

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, corrupt("parse a stored time", err)
	}
	return t, nil
}

// corrupt reports stored data that does not read back as [ErrCorrupt]. The
// cause survives in the message only: a domain check that refuses a stored
// value classifies its error as invalid input, and that class must not
// reach the caller, who sent nothing wrong.
func corrupt(what string, err error) error {
	return errx.ClassifyNew(what+": "+err.Error(), ErrCorrupt)
}

// corruptRow is [corrupt] for reading the row of an entity.
func corruptRow(kind, id string, err error) error { return corrupt("read "+kind+" "+id, err) }

// wrapRow wraps the error of a statement on the row of an entity.
func wrapRow(what, id string, err error) error { return errx.Wrap(what+" "+id, err) }

// noRow is the [application.ErrNotFound] of an entity without a row.
func noRow(kind, id string) error {
	return errx.Classify(errors.New("the "+kind+" "+id+" does not exist"), application.ErrNotFound)
}
