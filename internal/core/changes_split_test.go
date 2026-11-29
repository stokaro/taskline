package core_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// notice returns the method and the sequence of the next notification.
func (w *watcher) notice(c *qt.C) (string, int64) {
	c.Helper()
	timer := clock.Real{}.NewTimer(notifyWait)
	defer timer.Stop()
	select {
	case n := <-w.notes:
		var p struct {
			Seq int64 `json:"seq"`
		}
		c.Assert(json.Unmarshal(n.Params, &p), qt.IsNil)
		return n.Method, p.Seq
	case <-timer.C():
		c.Fatalf("no notification within %v", notifyWait)
		return "", 0
	}
}

// TestAnOversizedCommitOnTheCore pages through one commit of 11,000
// change records over the socket, more than ten times the records whose
// page once overflowed the frame. Every page fits the frame, and the
// pages hold each record once and in its order across the splits. A
// client that sends no after_index is told to send it. A subscription at a
// position inside the commit starts with a resync, and a live commit
// follows it.
func TestAnOversizedCommitOnTheCore(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	r := serveLogged(c, p, slog.New(slog.DiscardHandler))
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)
	// The commit holds change records only: tasks for each of them would
	// take too long to write under the race detector.
	const n = 11000
	s, err := sqlite.Open(c.Context(), sqlite.Options{
		Path: filepath.Join(p.DataDir, core.StoreFile), BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil)
	ws := s.Info().Workspace
	var seq int64
	c.Assert(s.Update(c.Context(), func(ctx context.Context, tx application.Tx) error {
		var bumpErr error
		if seq, bumpErr = tx.BumpCommitSeq(ctx, ws); bumpErr != nil {
			return bumpErr
		}
		records := make([]application.ChangeRecord, n)
		for i := range records {
			records[i] = application.ChangeRecord{
				Workspace: ws, Seq: seq, Ordinal: i, Kind: application.KindTask, ID: fmt.Sprintf("00000000-0000-4000-8000-%012x", i),
				Revision: 1, Op: application.ChangeDerived, CommittedAt: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC),
			}
		}
		return tx.RecordChanges(ctx, records)
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)

	r = serveLogged(c, p, slog.New(slog.DiscardHandler))
	cl := dial(c, r.socket)
	list := func(q ipc.ListChangesParams) (ipc.ListChangesResult, error) {
		q.WorkspaceID = ws.String()
		var res ipc.ListChangesResult
		callErr := cl.Call(c.Context(), ipc.MethodChangesList, q, &res)
		return res, callErr
	}
	type step struct {
		Next  int64
		Index int
		More  bool
		Held  int
	}
	var (
		steps []step
		got   int
		epoch string
	)
	q := ipc.ListChangesParams{AfterIndex: new(0)}
	for range 10 {
		page, listErr := list(q)
		c.Assert(listErr, qt.IsNil)
		b, encodeErr := json.Marshal(page)
		c.Assert(encodeErr, qt.IsNil)
		c.Assert(len(b) <= ipc.PageBudget, qt.IsTrue, qt.Commentf("a page of %d bytes", len(b)))
		steps = append(steps, step{Next: page.NextSeq, Index: page.NextIndex, More: page.More, Held: len(page.Changes)})
		// The ID of a record names its place in the commit, so the pages
		// hold every record once and in order exactly when the IDs count up.
		for _, ch := range page.Changes {
			c.Assert(ch.ID, qt.Equals, fmt.Sprintf("00000000-0000-4000-8000-%012x", got))
			got++
		}
		epoch, q = page.Epoch, ipc.ListChangesParams{Epoch: page.Epoch, AfterSeq: page.NextSeq, AfterIndex: new(page.NextIndex)}
		if !page.More {
			break
		}
	}
	full := application.MaxPageChanges
	c.Assert(steps, qt.DeepEquals, []step{
		{Index: full, More: true, Held: full},
		{Index: 2 * full, More: true, Held: full},
		{Index: 3 * full, More: true, Held: full},
		{Index: 4 * full, More: true, Held: full},
		{Index: 5 * full, More: true, Held: full},
		{Next: seq, Held: n - 5*full},
	})
	c.Assert(got, qt.Equals, n)

	_, err = list(ipc.ListChangesParams{Epoch: epoch})
	ce, ok := errors.AsType[*local.CallError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	c.Assert(ce.Code(), qt.Equals, ipc.CodeValidationFailed)
	c.Assert(ce.Err.Data.Fields, qt.DeepEquals, []ipc.FieldError{{
		Field: "after_index", Reason: "required", Message: "this commit is larger than one page; this client must send after_index",
	}})

	w := subscribe(c, dial(c, r.socket), ipc.SubscribeChangesParams{
		WorkspaceID: ws.String(), Epoch: epoch, AfterSeq: seq - 1, AfterIndex: full,
	})
	c.Assert(w.start, qt.Equals, ipc.SubscribeChangesResult{Epoch: epoch, Seq: seq})
	method, at := w.notice(c)
	c.Assert([]any{method, at}, qt.DeepEquals, []any{ipc.NotifyChangesResync, seq}, qt.Commentf("a position inside the commit"))
	created := createTask(c, cl, ws.String(), "aaaaaaaa-0000-4000-8000-0000000000c1")
	c.Assert(w.committed(c).Seq, qt.Equals, created.CommitSeq)
	c.Assert(created.CommitSeq, qt.Equals, seq+1)
}
