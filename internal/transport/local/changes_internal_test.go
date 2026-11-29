package local

import (
	"encoding/json/v2"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestChangePageOfEndsAtACommit is a white-box test: the byte budget is
// 512 KiB, and a page that reaches it through the socket takes thousands of
// records, so the cut is checked here with small budgets.
func TestChangePageOfEndsAtACommit(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	const id = "bbbbbbbb-0000-4000-8000-000000000001"
	record := func(seq int64, ordinal int) application.ChangeRecord {
		return application.ChangeRecord{
			Seq: seq, Ordinal: ordinal, Kind: application.KindTask, ID: id, Revision: 1,
			Op: application.ChangeChanged,
		}
	}
	// Commit 1 has two records, commits 2 and 3 one each.
	page := application.ChangePage{Changes: []application.ChangeRecord{record(1, 0), record(1, 1), record(2, 0), record(3, 0)}, Next: 3}
	b, err := json.Marshal(ipc.ChangesOf(page).Changes[0])
	c.Assert(err, qt.IsNil)
	size := len(b) + 1

	seqs := func(r ipc.ListChangesResult) []int64 {
		var out []int64
		for _, ch := range r.Changes {
			out = append(out, ch.Seq)
		}
		return out
	}
	tests := []struct {
		name   string
		budget int
		seqs   []int64
		next   int64
		more   bool
	}{
		{"everything fits", 4 * size, []int64{1, 1, 2, 3}, 3, false},
		{"the last commit crosses the budget", 4*size - 1, []int64{1, 1, 2}, 2, true},
		{"the second commit ends at the budget", 3 * size, []int64{1, 1, 2}, 2, true},
		{"the second commit crosses the budget", 3*size - 1, []int64{1, 1}, 1, true},
		{"the first commit is kept whole", 1, []int64{1, 1}, 1, true},
	}
	for _, tc := range tests {
		got, cutErr := changePageOf(page, tc.budget)
		c.Assert(cutErr, qt.IsNil)
		c.Assert(seqs(got), qt.DeepEquals, tc.seqs, qt.Commentf("%s", tc.name))
		c.Assert([]any{got.NextSeq, got.More}, qt.DeepEquals, []any{tc.next, tc.more}, qt.Commentf("%s", tc.name))
	}

	page.More = true
	got, err := changePageOf(page, 4*size)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{got.NextSeq, got.More}, qt.DeepEquals, []any{int64(3), true}, qt.Commentf("a full page keeps More"))

	// A page that ends inside commit 3, after its first record: next_index
	// passes through while the page keeps that part, and is 0 once the
	// budget ends the page before it.
	split := application.ChangePage{Changes: page.Changes, Next: 2, NextIndex: 1, More: true}
	for _, tc := range []struct {
		name   string
		budget int
		next   int64
		index  int
	}{
		{"the part fits", 4 * size, 2, 1},
		{"the budget ends the page before the part", 4*size - 1, 2, 0},
		{"the budget ends the page before commit 2", 3*size - 1, 1, 0},
	} {
		got, err = changePageOf(split, tc.budget)
		c.Assert(err, qt.IsNil)
		c.Assert([]any{got.NextSeq, got.NextIndex, got.More}, qt.DeepEquals, []any{tc.next, tc.index, true}, qt.Commentf("%s", tc.name))
	}
}
