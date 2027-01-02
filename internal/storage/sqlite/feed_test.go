package sqlite_test

import (
	"context"
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// reopen opens the store at the fixture's path; the caller closes it.
func (f *fixture) reopen() *sqlite.Store {
	f.c.Helper()
	if f.pg != nil {
		return f.openPostgres()
	}
	s, err := sqlite.Open(bounded(f.c), f.options(nil))
	f.c.Assert(err, qt.IsNil)
	return s
}

// restore replaces the store file with the backup at src, as an operator
// restores a backup: the store is closed, and its journal files go with
// it.
func (f *fixture) restore(src string) {
	f.c.Helper()
	b, err := os.ReadFile(filepath.Clean(src))
	f.c.Assert(err, qt.IsNil)
	dir, err := os.OpenRoot(filepath.Dir(f.path))
	f.c.Assert(err, qt.IsNil)
	defer func() { f.c.Check(dir.Close(), qt.IsNil) }()
	name := filepath.Base(f.path)
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := dir.Remove(name + suffix); !errors.Is(err, fs.ErrNotExist) {
			f.c.Assert(err, qt.IsNil)
		}
	}
	f.c.Assert(dir.WriteFile(name, b, 0o600), qt.IsNil)
}

// createTasks creates n tasks in the store's workspace and returns the
// commit sequence of the last one.
func createTasks(c *qt.C, f *fixture, s *sqlite.Store, n int) int64 {
	c.Helper()
	svc := f.service(s)
	var seq int64
	for range n {
		res, err := svc.CreateTask(bounded(c), application.Actor{Principal: s.Info().Owner}, application.CreateTask{
			Workspace: s.Info().Workspace, Key: f.key(), Title: "Task",
		})
		c.Assert(err, qt.IsNil)
		seq = res.CommitSeq
	}
	return seq
}

func pageOf(c *qt.C, f *fixture, s *sqlite.Store, epoch string, after int64) application.ChangePage {
	c.Helper()
	page, err := f.service(s).ListChanges(bounded(c), application.Actor{Principal: s.Info().Owner}, application.ListChanges{
		Workspace: s.Info().Workspace, Epoch: epoch, After: after,
	})
	c.Assert(err, qt.IsNil)
	return page
}

// TestARestoredStoreHasANewEpoch restores an older backup, commits past
// the position a client kept, and checks that the client's next page
// resets instead of continuing with commits it has not seen under numbers
// it has. Restoring the same backup again gives yet another epoch, and a
// store that only restarts keeps its own.
func TestARestoredStoreHasANewEpoch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.reopen()
	c.Assert(createTasks(c, f, s, 3), qt.Equals, int64(3))
	backup := filepath.Join(c.TempDir(), "backups", "at-3.sqlite")
	backUp(c, s, backup)
	c.Assert(createTasks(c, f, s, 2), qt.Equals, int64(5))
	client := pageOf(c, f, s, "", 0)
	c.Assert([]any{client.Next, client.More, client.Reset, len(client.Changes)}, qt.DeepEquals, []any{int64(5), false, false, 5})
	c.Assert(s.Close(), qt.IsNil)

	s = f.reopen()
	again := pageOf(c, f, s, client.Epoch, client.Next)
	c.Assert(again, qt.DeepEquals, application.ChangePage{Epoch: client.Epoch, Next: 5}, qt.Commentf("a restart keeps the epoch"))
	c.Assert(s.Close(), qt.IsNil)

	epochs := map[string]bool{client.Epoch: true}
	for i := range 2 {
		f.restore(backup)
		s = f.reopen()
		c.Assert(createTasks(c, f, s, 3), qt.Equals, int64(6), qt.Commentf("restore %d numbers commits 4 to 6 again", i))
		page := pageOf(c, f, s, client.Epoch, client.Next)
		c.Assert([]any{page.Changes, page.Next, page.More, page.Reset}, qt.DeepEquals,
			[]any{[]application.ChangeRecord(nil), int64(6), false, true},
			qt.Commentf("restore %d: the position from before the restore resets", i))
		c.Assert(epochs[page.Epoch], qt.IsFalse, qt.Commentf("restore %d has an epoch of its own", i))
		epochs[page.Epoch] = true
		fresh := pageOf(c, f, s, page.Epoch, 3)
		c.Assert([]any{len(fresh.Changes), fresh.Next, fresh.Reset}, qt.DeepEquals, []any{3, int64(6), false},
			qt.Commentf("restore %d: a position of its own epoch continues", i))
		c.Assert(s.Close(), qt.IsNil)
	}
}

// TestTheFeedIsScopedToItsWorkspace plants a second workspace with
// sequences and records of its own and checks that each workspace's feed
// position and records are its own.
func TestTheFeedIsScopedToItsWorkspace(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	mine := s.Info().Workspace
	other := mustWorkspace(c, "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b")
	f.exec(`INSERT INTO workspaces (id, kind, name, created_at) VALUES ('` + other.String() + `', 'local', 'Other',
	        '2026-11-26T08:00:00.000000Z')`)
	at := f.clock.Now()
	change := func(ws domain.WorkspaceID, revision domain.Revision) application.ChangeRecord {
		return application.ChangeRecord{
			Workspace: ws, Kind: "task", ID: f.taskID().String(), Revision: revision, Op: application.ChangeChanged, CommittedAt: at,
		}
	}
	commit := func(ws domain.WorkspaceID, changes ...application.ChangeRecord) {
		c.Helper()
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
			seq, err := tx.BumpCommitSeq(ctx, ws)
			if err != nil {
				return err
			}
			for i := range changes {
				changes[i].Seq, changes[i].Ordinal = seq, i
			}
			return tx.RecordChanges(ctx, changes)
		}), qt.IsNil)
	}
	want := map[domain.WorkspaceID][]application.ChangeRecord{}
	for i, ws := range []domain.WorkspaceID{mine, other, other, mine, other, other} {
		r := change(ws, domain.Revision(i+1))
		commit(ws, r)
		r.Seq = int64(len(want[ws]) + 1)
		want[ws] = append(want[ws], r)
	}
	f.exec(`UPDATE workspaces SET change_feed_floor = 1 WHERE id = '` + other.String() + `'`)

	for ws, records := range want {
		got := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.ChangeRecord, error) {
			return tx.Changes(ctx, ws, application.FeedPosition{}, 10, 10)
		})
		c.Assert(got, qt.CmpEquals(cmpDomain), records, qt.Commentf("the records of %s", ws))
	}
	feeds := map[domain.WorkspaceID]application.Feed{}
	for _, ws := range []domain.WorkspaceID{mine, other} {
		feeds[ws] = view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Feed, error) {
			return tx.ChangeFeed(ctx, ws)
		})
	}
	epoch := feeds[mine].Epoch
	c.Assert(feeds, qt.CmpEquals(cmpDomain), map[domain.WorkspaceID]application.Feed{
		mine:  {Epoch: epoch, Floor: 0, Seq: 2},
		other: {Epoch: epoch, Floor: 1, Seq: 4},
	}, qt.Commentf("the epoch is the store's, the floor and the sequence the workspace's"))
}

// TestConcurrentWritersPageWithoutGaps runs four writers that create
// tasks at once while a reader pages through the feed with random limits,
// and checks that the reader sees every commit once, in order.
func TestConcurrentWritersPageWithoutGaps(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace
	const writers, each = 4, 60

	// Each commit signals the reader, which waits for one whenever it has
	// read everything committed so far: no sleeps and no busy loop.
	committed := make(chan struct{}, writers*each)
	keys := make([][]domain.IdempotencyKey, writers)
	for w := range keys {
		for range each {
			keys[w] = append(keys[w], f.key())
		}
	}
	created := make([][]string, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				res, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: ws, Key: keys[w][i], Title: "Concurrent"})
				if err != nil {
					errs[w] = err
					return
				}
				created[w] = append(created[w], res.Task().ID().String())
				committed <- struct{}{}
			}
		})
	}

	// The limits only need to vary; a fixed seed keeps a failure
	// reproducible.
	limits := rand.NewChaCha8([32]byte{1})
	var (
		seen  []application.ChangeRecord
		after int64
		epoch string
	)
	for len(seen) < writers*each {
		page, err := svc.ListChanges(bounded(t), owner, application.ListChanges{
			Workspace: ws, Epoch: epoch, After: after, Limit: 1 + int(limits.Uint64()%5),
		})
		c.Assert(err, qt.IsNil)
		c.Assert(page.Epoch, qt.Not(qt.Equals), "", qt.Commentf("every page names its epoch"))
		c.Assert(page.Reset, qt.IsFalse, qt.Commentf("after %d", after))
		c.Assert(page.Next >= after, qt.IsTrue)
		c.Assert(len(page.Changes), qt.Equals, int(page.Next-after), qt.Commentf("one record per commit"))
		seen = append(seen, page.Changes...)
		after, epoch = page.Next, page.Epoch
		if page.More || len(seen) == writers*each {
			continue
		}
		select {
		case <-committed:
		case <-bounded(t).Done():
			c.Fatalf("no commit after %d of %d records", len(seen), writers*each)
		}
	}
	wg.Wait()
	c.Assert(errors.Join(errs...), qt.IsNil)

	var ids []string
	for i, r := range seen {
		c.Assert(r.Seq, qt.Equals, int64(i+1), qt.Commentf("record %d", i))
		ids = append(ids, r.ID)
	}
	var want []string
	for _, w := range created {
		want = append(want, w...)
	}
	slices.Sort(ids)
	slices.Sort(want)
	c.Assert(ids, qt.DeepEquals, want, qt.Commentf("the feed names every created task once"))
}

// TestAResultOfSchema2Replays stores the result that the schema 2 build
// wrote for tasks.complete (internal/application/testdata/receipts) in a
// receipt of a real store and replays the command: the store returns the
// stored bytes, and the task they decode to has the defaults of the
// members that build did not write.
func TestAResultOfSchema2Replays(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	stored, err := os.ReadFile(filepath.Join("..", "..", "application", "testdata", "receipts", "schema2", "tasks.complete.json"))
	c.Assert(err, qt.IsNil)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	created, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: s.Info().Workspace, Key: f.key(), Title: "Now"})
	c.Assert(err, qt.IsNil)
	done := application.CompleteTask{Workspace: s.Info().Workspace, Key: f.key(), ID: created.Task().ID(), ExpectedRevision: 1}
	_, err = svc.CompleteTask(bounded(t), owner, done)
	c.Assert(err, qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `UPDATE command_receipts SET result = ? WHERE command_type = 'tasks.complete'`, string(stored))
	c.Assert(err, qt.IsNil)

	again, err := svc.CompleteTask(bounded(t), owner, done)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	r := again.Task().Record()
	c.Assert([]any{r.ID.String(), r.Title, r.Status, r.Revision, r.ActivationSeq, r.ArchivedAt.IsZero(), r.DeletedAt.IsZero()},
		qt.DeepEquals, []any{
			"acc5d7bc-9085-403c-b913-b7901dec9f40", "Stored by schema 2", domain.StatusCompleted, domain.Revision(2),
			int64(1), true, true,
		})
}
