package core_test

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/core"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/storage/sqlite"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// plantDateDeadline stores, while no core runs, a task due on 2026-12-04
// in zone with the overdue time overdue, as a core whose tz database had
// other rules for the zone would have stored it.
func plantDateDeadline(c *qt.C, s *sqlite.Store, zone string, overdue time.Time) string {
	c.Helper()
	d, err := domain.RestoreDeadline(domain.DeadlineDate, domain.CivilDate{Year: 2026, Month: time.December, Day: 4},
		time.Time{}, zone, overdue)
	c.Assert(err, qt.IsNil)
	u, err := ids.Random().NewUUID()
	c.Assert(err, qt.IsNil)
	id, err := domain.TaskIDFrom(u)
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id, WorkspaceID: s.Info().Workspace, Title: "Due in " + zone, Deadline: d,
		At: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC), By: s.Info().Owner,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(s.Update(c.Context(), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, task) }), qt.IsNil)
	return id.String()
}

// TestStartReconcilesDeadlines: a core that starts on a store whose date
// deadlines were set under other zone rules moves their overdue times to
// what its tz database says before it serves, reports the move in the
// change feed, and logs a deadline whose zone its database does not hold
// instead of failing to start. A start with nothing to move logs nothing.
func TestStartReconcilesDeadlines(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	p := paths(c)
	// A start with nothing to reconcile logs nothing about it.
	quiet := &syncBuffer{}
	r := serveLogged(c, p, slog.New(slog.NewJSONHandler(quiet, nil)))
	r.cancel()
	c.Assert(r.wait(c), qt.IsNil)
	c.Assert(quiet.String(), qt.Contains, `"msg":"serving"`)
	c.Assert(quiet.String(), qt.Not(qt.Contains), "overdue times")

	s, err := sqlite.Open(c.Context(), sqlite.Options{
		Path: filepath.Join(p.DataDir, core.StoreFile), BuildID: buildID, Clock: clock.Real{}, IDs: ids.Random(),
	})
	c.Assert(err, qt.IsNil)
	ws := s.Info().Workspace.String()
	// Prague is one hour ahead of UTC in December; the planted time is
	// that of a zone two hours ahead.
	prague := plantDateDeadline(c, s, "Europe/Prague", time.Date(2026, 12, 4, 22, 0, 0, 0, time.UTC))
	gone := plantDateDeadline(c, s, "Nowhere/City", time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC))
	c.Assert(s.Close(), qt.IsNil)

	log := &syncBuffer{}
	r = serveLogged(c, p, slog.New(slog.NewJSONHandler(log, nil)))
	cl := dial(c, r.socket)
	for id, want := range map[string]time.Time{
		prague: time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC),
		gone:   time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC),
	} {
		var task ipc.Task
		c.Assert(cl.Call(c.Context(), ipc.MethodTasksGet, ipc.GetTaskParams{WorkspaceID: ws, ID: id}, &task), qt.IsNil)
		c.Assert(task.OverdueAt, qt.Equals, want, qt.Commentf("%s", task.Title))
		c.Assert(task.Revision, qt.Equals, int64(1))
	}
	var page ipc.ListChangesResult
	c.Assert(cl.Call(c.Context(), ipc.MethodChangesList, ipc.ListChangesParams{WorkspaceID: ws}, &page), qt.IsNil)
	c.Assert(page.Changes, qt.HasLen, 1)
	c.Assert([]any{page.Changes[0].ID, page.Changes[0].Revision, page.Changes[0].Op}, qt.DeepEquals,
		[]any{prague, int64(1), ipc.ChangeOp("derived")})

	type line struct {
		Level     string `json:"level"`
		Msg       string `json:"msg"`
		RequestID string `json:"request_id"`
		Task      string `json:"task"`
		Zone      string `json:"zone"`
		Checked   int    `json:"checked"`
		Moved     int    `json:"moved"`
		Skipped   int    `json:"skipped"`
	}
	var lines []line
	for raw := range strings.Lines(log.String()) {
		var l line
		c.Assert(json.Unmarshal([]byte(raw), &l), qt.IsNil, qt.Commentf("%s", raw))
		if l.Msg == "serving" {
			break
		}
		if l.RequestID != "" {
			lines = append(lines, l)
		}
	}
	c.Assert(lines, qt.HasLen, 2, qt.Commentf("both lines come before the core serves:\n%s", log.String()))
	c.Assert(lines[0].RequestID, qt.Matches, `[0-9a-f]{12}-0`)
	c.Assert(lines[1].RequestID, qt.Equals, lines[0].RequestID)
	lines[0].RequestID, lines[1].RequestID = "", ""
	c.Assert(lines, qt.DeepEquals, []line{
		{Level: "WARN", Msg: "kept the overdue time of a date deadline whose zone did not resolve", Task: gone, Zone: "Nowhere/City"},
		{Level: "INFO", Msg: "reconciled the overdue times of date deadlines", Checked: 2, Moved: 1, Skipped: 1},
	})
}
