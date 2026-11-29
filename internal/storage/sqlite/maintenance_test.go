package sqlite_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

func TestBackupIsACompleteStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	task := f.newTask(s, "Backed up")
	f.insert(s, task)
	dst := filepath.Join(c.TempDir(), "nested", "copy.sqlite")
	c.Assert(s.Backup(bounded(t), dst), qt.IsNil)

	fi, err := os.Stat(dst)
	c.Assert(err, qt.IsNil)
	c.Assert(fi.Mode().Perm(), qt.Equals, fs.FileMode(0o600))
	dir, err := os.Stat(filepath.Dir(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(dir.Mode().Perm(), qt.Equals, fs.FileMode(0o700))
	entries, err := os.ReadDir(filepath.Dir(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 1, qt.Commentf("no temporary file is left behind"))
	// Bytes 18 and 19 of the header are the write and read format: 1 is
	// the rollback journal, 2 is WAL, which would need a -wal file too.
	header, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(header[18:20], qt.DeepEquals, []byte{1, 1}, qt.Commentf("the backup is a single file"))

	// The copy opens as a store with the same identity and data.
	restored := &fixture{c: c, path: dst, clock: f.clock, ids: f.ids}
	copyStore := restored.open()
	c.Assert(copyStore.Info().StoreID, qt.Equals, s.Info().StoreID)
	page, err := restored.service(copyStore).ListTasks(bounded(t), application.Actor{Principal: s.Info().Owner},
		application.ListTasks{Workspace: s.Info().Workspace})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.Tasks[0].Task, qt.Equals, task)
}

func TestBackupRefusesToReplace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	dst := filepath.Join(c.TempDir(), "copy.sqlite")
	c.Assert(os.WriteFile(dst, []byte("keep me"), 0o600), qt.IsNil)
	err := s.Backup(bounded(t), dst)
	c.Assert(err, qt.ErrorIs, fs.ErrExist)
	content, err := os.ReadFile(filepath.Clean(dst))
	c.Assert(err, qt.IsNil)
	c.Assert(string(content), qt.Equals, "keep me")
}

func TestBackupFailureLeavesNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	dir := filepath.Join(c.TempDir(), "readonly")
	c.Assert(os.Mkdir(dir, 0o700), qt.IsNil)
	setMode(c, dir, 0o500)
	c.Cleanup(func() { setMode(c, dir, 0o700) })
	err := s.Backup(bounded(t), filepath.Join(dir, "copy.sqlite"))
	c.Assert(err, qt.ErrorMatches, "create the backup file: .*")
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0)
}

// TestBackupRefusesAnInconsistentCopy breaks a foreign key behind the open
// store's back, so the copy fails its check and is never published.
func TestBackupRefusesAnInconsistentCopy(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	// A plain connection has foreign keys off, as any tool would.
	f.exec(`UPDATE workspace_members SET principal_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff'`)
	dir := filepath.Join(c.TempDir(), "backups")
	err := s.Backup(bounded(t), filepath.Join(dir, "copy.sqlite"))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(err, qt.ErrorMatches, "foreign key check failed: a row of workspace_members references a missing principals")
	entries, err := os.ReadDir(dir)
	c.Assert(err, qt.IsNil)
	c.Assert(entries, qt.HasLen, 0, qt.Commentf("neither the copy nor its temporary file is left"))
}

func TestBackupNeedsTheParentDirectory(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()

	err := s.Backup(bounded(t), filepath.Join(c.TempDir(), "missing", "backups", "copy.sqlite"))
	c.Assert(err, qt.ErrorIs, fs.ErrNotExist)
	c.Assert(err, qt.ErrorMatches, "create the backup directory: .*")
}

func TestPrunedReceiptsAnswerAlreadyApplied(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	actor := application.Actor{Principal: s.Info().Owner}

	cmd := application.CreateTask{Workspace: s.Info().Workspace, Key: f.key(), ID: f.taskID(), Title: "Old"}
	first, err := svc.CreateTask(bounded(t), actor, cmd)
	c.Assert(err, qt.IsNil)

	n, err := s.PruneReceiptResults(bounded(t), time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, int64(0), qt.Commentf("nothing is older than 2000"))
	n, err = s.PruneReceiptResults(bounded(t), f.clock.Now())
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, int64(1))
	n, err = s.PruneReceiptResults(bounded(t), f.clock.Now())
	c.Assert(err, qt.IsNil)
	c.Assert(n, qt.Equals, int64(0), qt.Commentf("a pruned receipt is not pruned again"))

	again, err := svc.CreateTask(bounded(t), actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeAlreadyApplied)
	c.Assert(again.Affected, qt.DeepEquals, first.Affected)
	c.Assert(again.Refetch, qt.DeepEquals, []application.Ref{{Kind: "task", ID: cmd.ID.String()}})
}

func TestCheckReportsIntegrityProblems(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)

	s, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	f.insert(s, f.newTask(s, "Indexed"))
	c.Assert(s.Check(bounded(t)), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)

	// Redefining an index behind SQLite's back leaves its entries out of
	// step with its definition, which integrity_check reports.
	db := f.raw()
	conn, err := db.Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	for _, q := range []string{
		`PRAGMA writable_schema = ON`,
		`UPDATE sqlite_schema SET sql = 'CREATE INDEX tasks_working ON tasks (workspace_id, id, created_at)
		      WHERE archived_at IS NULL AND deleted_at IS NULL'
		  WHERE name = 'tasks_working'`,
	} {
		_, err = conn.ExecContext(bounded(t), q)
		c.Assert(err, qt.IsNil)
	}
	c.Assert(conn.Close(), qt.IsNil)
	c.Assert(db.Close(), qt.IsNil)

	_, err = sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.ErrorIs, sqlite.ErrCorrupt)
	c.Assert(strings.Contains(err.Error(), "integrity"), qt.IsTrue, qt.Commentf("%v", err))
}
