package sqlite_test

import (
	"encoding/json/v2"
	"io"
	"os"
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// markedStore opens the fixture's store with a high-water mark in its own
// directory and returns it with the mark's path; the caller closes it.
func markedStore(c *qt.C, f *fixture, mark string) *sqlite.Store {
	c.Helper()
	opts := f.options(nil)
	opts.HighWaterMark = mark
	s, err := sqlite.Open(bounded(c), opts)
	c.Assert(err, qt.IsNil)
	return s
}

// readMark reads the high-water mark file.
func readMark(c *qt.C, path string) (m struct {
	StoreID    string           `json:"store_id"`
	Generation int64            `json:"restore_generation"`
	Seqs       map[string]int64 `json:"change_seq"`
},
) {
	c.Helper()
	data, err := os.ReadFile(filepath.Clean(path))
	c.Assert(err, qt.IsNil)
	c.Assert(json.Unmarshal(data, &m), qt.IsNil)
	return m
}

// epochOf returns the first page of the workspace's change feed.
func epochOf(c *qt.C, f *fixture, s *sqlite.Store) application.ChangePage {
	c.Helper()
	page, err := f.service(s).ListChanges(bounded(c), application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		application.ListChanges{Workspace: s.Info().Workspace})
	c.Assert(err, qt.IsNil)
	return page
}

// commitTask creates a task through the service, which takes a change
// sequence.
func commitTask(c *qt.C, f *fixture, s *sqlite.Store, title string) {
	c.Helper()
	_, err := f.service(s).CreateTask(bounded(c), application.Actor{Principal: s.Info().Owner, LocalClient: "taskline-cli"},
		application.CreateTask{Workspace: s.Info().Workspace, Key: f.key(), ID: f.taskID(), Title: title})
	c.Assert(err, qt.IsNil)
}

func copyFile(c *qt.C, from, to string) {
	c.Helper()
	src, err := os.Open(filepath.Clean(from))
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(src.Close(), qt.IsNil) }()
	dst, err := os.OpenFile(filepath.Clean(to), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	c.Assert(err, qt.IsNil)
	_, err = io.Copy(dst, src)
	c.Assert(err, qt.IsNil)
	c.Assert(dst.Close(), qt.IsNil)
}

// TestHighWaterMarkCatchesAStoreCopiedBehindIt: the mark follows each
// commit. A store reopened as it was keeps its epoch, but a database file
// put back from a plain copy made before later commits opens behind the
// mark and draws a new restore generation, so a client that read the
// later commits is told to reset instead of skipping the commits the copy
// numbers again.
func TestHighWaterMarkCatchesAStoreCopiedBehindIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	mark := filepath.Join(c.TempDir(), "high-water.json")
	s := markedStore(c, f, mark)
	info := s.Info()
	m := readMark(c, mark)
	c.Assert([]any{m.StoreID, m.Seqs}, qt.DeepEquals, []any{info.StoreID, map[string]int64{info.Workspace.String(): 0}})
	c.Assert(m.Generation, qt.Not(qt.Equals), int64(0))
	generation := m.Generation
	commitTask(c, f, s, "First")
	c.Assert(readMark(c, mark).Seqs[info.Workspace.String()], qt.Equals, int64(1), qt.Commentf("raised by the commit"))
	before := epochOf(c, f, s)
	c.Assert(s.Close(), qt.IsNil)
	copyFile(c, f.path, f.path+".copy")

	s = markedStore(c, f, mark)
	same := epochOf(c, f, s)
	c.Assert(same.Epoch, qt.Equals, before.Epoch, qt.Commentf("a store reopened as it was keeps its epoch"))
	commitTask(c, f, s, "Second")
	commitTask(c, f, s, "Third")
	later := epochOf(c, f, s)
	c.Assert(later.Next, qt.Equals, int64(3))
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(readMark(c, mark).Seqs[info.Workspace.String()], qt.Equals, int64(3))

	c.Assert(os.Rename(f.path+".copy", f.path), qt.IsNil)
	s = markedStore(c, f, mark)
	defer func() { c.Check(s.Close(), qt.IsNil) }()
	c.Assert(s.Info().StoreID, qt.Equals, info.StoreID)
	commitTask(c, f, s, "Again")
	commitTask(c, f, s, "And again")
	owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	page, err := f.service(s).ListChanges(bounded(t), owner,
		application.ListChanges{Workspace: info.Workspace, Epoch: later.Epoch, After: later.Next})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Reset, qt.IsTrue, qt.Commentf("the copy's commits 2 and 3 are not the ones the client read"))
	c.Assert(page.Epoch, qt.Not(qt.Equals), later.Epoch)
	page, err = f.service(s).ListChanges(bounded(t), owner,
		application.ListChanges{Workspace: info.Workspace, Epoch: before.Epoch, After: before.Next})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Reset, qt.IsTrue, qt.Commentf("a position taken before the copy was made resets as well"))
	m = readMark(c, mark)
	c.Assert(m.Seqs[info.Workspace.String()], qt.Equals, int64(3), qt.Commentf("the mark follows the store it now describes"))
	c.Assert(m.Generation, qt.Not(qt.Equals), generation)
}

// TestHighWaterMarkBehindTheStore: a crash between a commit and the write
// of the mark leaves the store ahead of its mark. That store is not a copy
// of an older one, so it keeps its epoch, and the open raises the mark.
func TestHighWaterMarkBehindTheStore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	mark := filepath.Join(c.TempDir(), "high-water.json")
	s := markedStore(c, f, mark)
	ws := s.Info().Workspace.String()
	commitTask(c, f, s, "First")
	copyFile(c, mark, mark+".stale")
	commitTask(c, f, s, "Second")
	before := epochOf(c, f, s)
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(os.Rename(mark+".stale", mark), qt.IsNil)
	c.Assert(readMark(c, mark).Seqs[ws], qt.Equals, int64(1))

	s = markedStore(c, f, mark)
	defer func() { c.Check(s.Close(), qt.IsNil) }()
	after := epochOf(c, f, s)
	c.Assert([]any{after.Epoch, after.Next}, qt.DeepEquals, []any{before.Epoch, int64(2)})
	c.Assert(readMark(c, mark).Seqs[ws], qt.Equals, int64(2), qt.Commentf("the open raises the mark"))
}

// TestHighWaterMarkThatDoesNotFit: a mark of another store, or one that
// does not decode, makes the store draw a new generation; a missing mark
// does not.
func TestHighWaterMarkThatDoesNotFit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mark    string
		redrawn bool
	}{
		{"missing", "", false},
		{"another store", `{"store_id":"00000000-0000-4000-8000-000000000000","restore_generation":1,"change_seq":{}}`, true},
		{"not JSON", `{"store_id":`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			mark := filepath.Join(c.TempDir(), "high-water.json")
			s := markedStore(c, f, mark)
			before := epochOf(c, f, s)
			c.Assert(s.Close(), qt.IsNil)
			c.Assert(os.Remove(mark), qt.IsNil)
			if tc.mark != "" {
				c.Assert(os.WriteFile(mark, []byte(tc.mark), 0o600), qt.IsNil)
			}
			s = markedStore(c, f, mark)
			defer func() { c.Check(s.Close(), qt.IsNil) }()
			c.Assert(epochOf(c, f, s).Epoch != before.Epoch, qt.Equals, tc.redrawn)
			c.Assert(readMark(c, mark).StoreID, qt.Equals, s.Info().StoreID, qt.Commentf("the mark is written anew"))
		})
	}
}

// TestHighWaterMarkFailures: a mark the store cannot read or write at
// open refuses the open. A write that fails after a commit does not fail
// the commit; the next write catches up, and close reports a write that
// fails.
func TestHighWaterMarkFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	c.Assert(f.open().Close(), qt.IsNil)
	opts := f.options(nil)
	opts.HighWaterMark = c.TempDir()
	_, err := sqlite.Open(bounded(t), opts)
	c.Assert(err, qt.ErrorMatches, "read the high-water mark: .*")
	opts.HighWaterMark = filepath.Join(c.TempDir(), "missing", "high-water.json")
	_, err = sqlite.Open(bounded(t), opts)
	c.Assert(err, qt.ErrorMatches, "write the high-water mark: .*")

	dir := c.TempDir()
	mark := filepath.Join(dir, "high-water.json")
	s := markedStore(c, f, mark)
	setMode(c, dir, 0o500)
	c.Cleanup(func() { setMode(c, dir, 0o700) })
	commitTask(c, f, s, "Unmarked")
	c.Assert(readMark(c, mark).Seqs[s.Info().Workspace.String()], qt.Equals, int64(0), qt.Commentf("the write failed"))
	c.Assert(s.Close(), qt.ErrorMatches, "(?s)write the high-water mark: .*permission denied\nwrite the high-water mark: .*",
		qt.Commentf("the failed write after the commit, and the one at close"))

	setMode(c, dir, 0o700)
	s = markedStore(c, f, mark)
	setMode(c, dir, 0o500)
	commitTask(c, f, s, "Unmarked again")
	setMode(c, dir, 0o700)
	commitTask(c, f, s, "Marked")
	c.Assert(readMark(c, mark).Seqs[s.Info().Workspace.String()], qt.Equals, int64(3))
	c.Assert(s.Close(), qt.IsNil)
}
