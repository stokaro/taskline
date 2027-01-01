package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	"github.com/google/go-cmp/cmp/cmpopts"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/storage/migrations"
	"github.com/stokaro/taskline/internal/storage/postgres"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/testlimit"
)

const build = "sha256:synthetic-build"

// opTimeout bounds every store call in these tests, as the socket server's
// request deadline does in production. A store that leaks its single writer
// connection then fails the test instead of hanging it, and mutation testing
// counts such a mutant as killed rather than timed out. The race detector
// gets the limit times testlimit.Scale.
const opTimeout = 5 * time.Second * testlimit.Scale

// stalled is set when a test fails and one of its contexts from bounded
// ran out of opTimeout. A store that leaks its writer connection, as a
// mutant may, makes every later call wait out opTimeout. Each wave of
// parallel tests would then wait once, so the package would take a
// multiple of opTimeout to fail, and a mutation run, whose time limit
// follows the healthy run, could count the mutant as timed out instead
// of killed. Once stalled is set, bounded hands out expired contexts, and
// the remaining tests fail at once. A context that expires in a test that
// passes does not count: a parent test's context can outlive its use
// while the parallel subtests run.
var stalled atomic.Bool

// bounded returns a context that expires after opTimeout or at the end of
// the test, whichever comes first, or one that has expired already when an
// earlier test failed on opTimeout.
func bounded(tb testing.TB) context.Context {
	tb.Helper()
	if stalled.Load() {
		tb.Log("an earlier test in this package ran out of opTimeout, so this call gets an expired context")
		ctx, cancel := context.WithDeadline(tb.Context(), time.Time{})
		tb.Cleanup(cancel)
		return ctx
	}
	ctx, cancel := context.WithTimeout(tb.Context(), opTimeout)
	tb.Cleanup(func() {
		if tb.Failed() && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			stalled.Store(true)
		}
		cancel()
	})
	return ctx
}

// checkStore runs check as a rapid property, each check with a context
// that expires after opTimeout. A store that leaks its writer makes every
// call wait out opTimeout. After one check has, the others fail at once,
// so rapid's shrinking does not repeat the wait and mutation testing sees
// a kill, not a timeout. The checks also follow the package's stalled
// latch, as bounded does: they fail at once after another test ran out of
// opTimeout, and a failure that ran out of it sets the latch.
func checkStore(t *testing.T, check func(ctx context.Context, rt *rapid.T)) {
	t.Helper()
	var ranOut error
	t.Cleanup(func() {
		if t.Failed() && ranOut != nil {
			stalled.Store(true)
		}
	})
	rapid.Check(t, func(rt *rapid.T) {
		if ranOut != nil {
			rt.Fatalf("an earlier check ran out of time: %v", ranOut)
		}
		if stalled.Load() {
			rt.Fatalf("an earlier test in this package ran out of opTimeout")
		}
		ctx, cancel := context.WithTimeout(t.Context(), opTimeout)
		defer func() {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				ranOut = ctx.Err()
			}
			cancel()
		}()
		check(ctx, rt)
	})
}

// cmpDomain compares domain values, which are comparable but keep their
// fields unexported, with ==.
var cmpDomain = cmpopts.EquateComparable(domain.Task{}, domain.TaskID{}, domain.WorkspaceID{}, domain.PrincipalID{},
	domain.IdempotencyKey{}, domain.ClientID{}, domain.ClientName{}, domain.ClientTokenHash{}, domain.Group{}, domain.GroupID{},
	domain.Organization{}, domain.OrganizationID{}, domain.CurrentContext{}, domain.ContextTarget{})

// assertCorrupt checks that err reports corrupt stored data and carries
// nothing a transport would take for invalid input.
func assertCorrupt(c *qt.C, err error) {
	c.Helper()
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
	c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrInvalidID)
	_, isField := errors.AsType[*domain.FieldError](err)
	c.Assert(isField, qt.IsFalse, qt.Commentf("%v", err))
}

// stepClock returns a synthetic time that moves forward by one millisecond
// on every call.
type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *stepClock { return &stepClock{now: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)} }

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Millisecond)
	return c.now
}

// advance moves the clock on by d.
func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// NewTimer returns a timer that never fires: the time of these tests
// moves only by steps, so a burst of denials ends when its service closes
// ([application.Service.Close]).
func (*stepClock) NewTimer(time.Duration) clock.Timer { return idleTimer{} }

type idleTimer struct{}

func (idleTimer) C() <-chan time.Time { return nil }

func (idleTimer) Stop() bool { return true }

type fixture struct {
	c     *qt.C
	path  string
	clock *stepClock
	ids   *ids.Sequence
	// base is the migration set of options(nil); nil means the built-in
	// set.
	base []migrations.Migration
	pg   *postgres.Config
}

func newFixture(c *qt.C) *fixture {
	c.Helper()
	return &fixture{
		c:     c,
		path:  filepath.Join(c.TempDir(), "taskline.sqlite"),
		clock: newClock(),
		ids:   ids.NewSequence(c.Name()),
	}
}

// newUpgradeFixture returns a fixture whose default migrations are only the
// first built-in one. The upgrade tests add their own migrations after it,
// so their versions do not change when the product gains a migration.
func newUpgradeFixture(c *qt.C) *fixture {
	c.Helper()
	f := newFixture(c)
	f.base = firstMigration(c)
	return f
}

func (f *fixture) options(migs []migrations.Migration) sqlite.Options {
	if migs == nil {
		migs = f.base
	}
	return sqlite.Options{Path: f.path, BuildID: build, Clock: f.clock, IDs: f.ids, Migrations: migs}
}

// migrated is a store file with every built-in migration and no owner yet,
// as a first open leaves it that was interrupted between the two. Most
// tests start from a copy: 39 migrations, each its own transaction, took
// ten times as long as the rest of an open, and the mutation sweep of this
// package longer than a CI job may run.
var migrated = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "taskline-migrated")
	if err != nil {
		return nil, err
	}
	const name = "taskline.sqlite"
	// All callers wait for this one migration. Bound it too, in case a
	// failed transaction never returns the single writer connection.
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	s, err := sqlite.Open(ctx, sqlite.Options{
		Path: filepath.Join(dir, name), BuildID: build, Clock: newClock(), IDs: noIDs{},
	})
	if err == nil {
		return nil, errors.Join(errors.New("a store opened without identifiers"), s.Close(), os.RemoveAll(dir))
	}
	if !errors.Is(err, errNoIDs) {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	raw, err := fs.ReadFile(os.DirFS(dir), name)
	return raw, errors.Join(err, os.RemoveAll(dir))
})

var errNoIDs = errors.New("no identifiers")

// noIDs makes no identifier, so that an open ends before it creates the
// owner.
type noIDs struct{}

func (noIDs) NewUUID() (uuid.UUID, error) { return uuid.UUID{}, errNoIDs }

// open opens the store of f and closes it with the test. A new store of
// the built-in migrations starts from a copy of [migrated].
func (f *fixture) open() *sqlite.Store {
	f.c.Helper()
	if _, err := os.Stat(f.path); errors.Is(err, fs.ErrNotExist) && f.base == nil {
		raw, err := migrated()
		f.c.Assert(err, qt.IsNil)
		f.c.Assert(os.WriteFile(f.path, raw, 0o600), qt.IsNil)
	}
	if strings.HasPrefix(f.c.Name(), "TestPostgresRepository/") {
		return f.openPostgres()
	}
	s, err := sqlite.Open(bounded(f.c), f.options(nil))
	f.c.Assert(err, qt.IsNil)
	f.c.Cleanup(func() { f.c.Check(s.Close(), qt.IsNil) })
	return s
}

// backUp writes a backup of s to path and checks that the backup had
// nothing to rebuild.
func backUp(c *qt.C, s *sqlite.Store, path string) {
	c.Helper()
	b, err := s.Backup(bounded(c), path)
	c.Assert(err, qt.IsNil)
	c.Assert(b, qt.Equals, sqlite.BackedUp{})
}

// setMode changes the mode of path. The tests use it to create files the
// store must refuse.
func setMode(c *qt.C, path string, mode fs.FileMode) {
	c.Helper()
	c.Assert(os.Chmod(path, mode), qt.IsNil)
}

// raw opens a plain connection to the database file for inspecting or
// tampering with it behind the adapter's back.
func (f *fixture) raw() *sql.DB {
	f.c.Helper()
	if f.pg != nil {
		db, err := f.pg.Pool(postgres.Reader)
		f.c.Assert(err, qt.IsNil)
		f.c.Cleanup(func() { f.c.Check(db.Close(), qt.IsNil) })
		return db
	}
	db, err := sql.Open("sqlite", f.path)
	f.c.Assert(err, qt.IsNil)
	f.c.Cleanup(func() { f.c.Check(db.Close(), qt.IsNil) })
	return db
}

func (f *fixture) exec(query string) {
	f.c.Helper()
	_, err := f.raw().ExecContext(bounded(f.c), query)
	f.c.Assert(err, qt.IsNil)
}

func (f *fixture) service(s *sqlite.Store) *application.Service {
	svc := application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Zones: tz.Database{},
	})
	f.c.Cleanup(svc.Close)
	return svc
}

func (f *fixture) taskID() domain.TaskID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.TaskIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

func (f *fixture) key() domain.IdempotencyKey {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	k, err := domain.IdempotencyKeyFrom(u)
	f.c.Assert(err, qt.IsNil)
	return k
}

func (f *fixture) newTask(s *sqlite.Store, title string) domain.Task {
	f.c.Helper()
	t, err := domain.CreateTask(domain.NewTask{
		ID: f.taskID(), WorkspaceID: s.Info().Workspace, Title: title, At: f.clock.Now(), By: s.Info().Owner,
	})
	f.c.Assert(err, qt.IsNil)
	return t
}

// creationKey is the sort key that migration 0008 gives the task of the
// rank, counted from 1, in the creation order of its workspace.
func creationKey(rank int) domain.SortKey {
	s := strconv.Itoa(rank)
	return domain.SortKey("a" + strings.Repeat("0", 9-len(s)) + s + "V")
}

// withKey returns t at the sort key, as an upgrade or a replay of an
// earlier result restores it.
func withKey(c *qt.C, t domain.Task, key domain.SortKey) domain.Task {
	c.Helper()
	r := t.Record()
	r.SortKey = key
	out, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	return out
}

// tasksOf returns the tasks of a page without their effective
// organizations.
func tasksOf(page application.TaskPage) []domain.Task {
	out := make([]domain.Task, len(page.Tasks))
	for i := range page.Tasks {
		out[i] = page.Tasks[i].Task
	}
	return out
}

func (f *fixture) insert(s *sqlite.Store, t domain.Task) {
	f.c.Helper()
	err := s.Update(bounded(f.c), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, t) })
	f.c.Assert(err, qt.IsNil)
}

// column runs query and returns its only column.
func column[T any](c *qt.C, db querier, query string, args ...any) []T {
	c.Helper()
	rows, err := db.QueryContext(bounded(c), query, args...)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(rows.Close(), qt.IsNil) }()
	var out []T
	for rows.Next() {
		var v T
		c.Assert(rows.Scan(&v), qt.IsNil)
		out = append(out, v)
	}
	c.Assert(rows.Err(), qt.IsNil)
	return out
}

// querier is a database or one connection of it.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// unstage copies the rows of the tables from the store at path, which
// this build migrated to its newest schema, into the store of conn at an
// earlier schema, with the columns the earlier schema has, and takes over
// the change sequence of each workspace. The upgrade tests use it to write
// rows with the commands of this build into a store they then upgrade.
// Before schema 8 the status column spells the canceled status the old
// way, and the result of a task command has no place and no organization,
// so the copy writes them as the builds of that schema did.
func unstage(c *qt.C, conn *sql.Conn, path string, tables ...string) {
	c.Helper()
	exec := func(stmt string) {
		c.Helper()
		_, err := conn.ExecContext(bounded(c), stmt)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", stmt))
	}
	exec(`ATTACH DATABASE '` + path + `' AS staged`)
	placed := len(column[string](c, conn, `SELECT name FROM main.pragma_table_info('tasks') WHERE name = 'sort_key'`)) > 0
	for _, table := range tables {
		cols := column[string](c, conn, `SELECT name FROM main.pragma_table_info(?)`, table)
		values := slices.Clone(cols)
		for i, col := range cols {
			if placed {
				break
			}
			if table == "tasks" && col == "status" {
				values[i] = `CASE status WHEN 'canceled' THEN '` + storedCanceled + `' ELSE status END`
			}
			if table == "command_receipts" && col == "result" {
				values[i] = `CASE WHEN command_type LIKE 'tasks.%' THEN json_remove(result, '$.group_id', '$.sort_key',
				    '$.organization_assignment', '$.organization_id', '$.effective_organization_id') ELSE result END`
			}
		}
		exec(`INSERT INTO main.` + table + ` (` + strings.Join(cols, ", ") + `) SELECT ` + strings.Join(values, ", ") +
			` FROM staged.` + table)
	}
	exec(`UPDATE workspaces SET change_seq = (SELECT change_seq FROM staged.workspaces WHERE id = workspaces.id)`)
	exec(`DETACH DATABASE staged`)
}
