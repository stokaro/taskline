package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestEditsRoundTrip creates a pinned task and edits it through the
// command layer; every field the edit writes survives storage.
func TestEditsRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace

	res, err := svc.CreateTask(bounded(t), owner, application.CreateTask{
		Workspace: ws, Key: f.key(), Title: "Pinned at once", Urgency: domain.UrgencyLow, Pinned: true,
	})
	c.Assert(err, qt.IsNil)
	task := res.Task()
	c.Assert(column[int](c, f.raw(), `SELECT pinned FROM tasks`), qt.DeepEquals, []int{1})
	for _, p := range []domain.TaskPatch{
		{Title: domain.Set("Edited"), Excerpt: domain.Set("Short."), Details: domain.Set("Long."), Urgency: domain.Set(domain.UrgencyUrgent)},
		{Pinned: domain.Set(false), Excerpt: domain.Clear[string]()},
		{Pinned: domain.Set(true), Details: domain.Clear[string]()},
	} {
		res, err := svc.UpdateTask(bounded(t), owner, application.UpdateTask{
			Workspace: ws, Key: f.key(), ID: task.ID(), ExpectedRevision: task.Revision(), Patch: p,
		})
		c.Assert(err, qt.IsNil)
		c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
		task = res.Task()
		stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, task.ID())
		})
		c.Assert(stored, qt.Equals, task, qt.Commentf("after %+v", p))
	}
	c.Assert(column[string](c, f.raw(), `SELECT title || '/' || pinned || '/' || urgency || '/' || ifnull(excerpt, 'null') || '/' ||
		ifnull(details, 'null') FROM tasks`), qt.DeepEquals, []string{"Edited/1/urgent/null/null"})
	c.Assert(column[string](c, f.raw(), `SELECT json_extract(affected, '$[0].fields') FROM audit_records
		WHERE command_type = 'tasks.update' ORDER BY seq`), qt.DeepEquals, []string{
		`["title","excerpt","details","urgency"]`, `["excerpt","pinned"]`, `["details","pinned"]`,
	}, qt.Commentf("the audit names the changed fields, never their values"))
}

// TestPinnedColumnRefusesInvalidValues writes straight to the database,
// past the domain, so only the schema stands between a bad value and the
// store.
func TestPinnedColumnRefusesInvalidValues(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"two":      `UPDATE tasks SET pinned = 2`,
		"negative": `UPDATE tasks SET pinned = -1`,
		"missing":  `UPDATE tasks SET pinned = NULL`,
		"as text":  `UPDATE tasks SET pinned = 'yes'`,
		"as real":  `UPDATE tasks SET pinned = 0.5`,
	}
	for name, stmt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			f.insert(s, f.newTask(s, "Guarded"))
			_, err := f.raw().ExecContext(bounded(t), stmt)
			c.Assert(err, qt.ErrorMatches, `(?s).*(CHECK|NOT NULL) constraint failed.*|.*cannot store .* value in .* column.*`)
		})
	}
}

// TestUpgradeFromSchema4 upgrades a store with tasks and receipts that
// schema 4 holds: every task is unpinned after the upgrade, each receipt
// replays its result, and an edit works on the upgraded store. The rows
// are written by this build's commands on an upgraded copy and copied back
// with the columns of schema 4; a result of an unpinned task has no member
// that schema 4 lacks, so the stored bytes are those the schema 4 build
// writes.
func TestUpgradeFromSchema4(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:4]
	v4, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v4.Info()
	c.Assert(v4.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 4)

	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	svc := staging.service(copied)
	owner := application.Actor{Principal: info.Owner}
	var sent []application.CreateTask
	var results []application.MutationResult
	for _, title := range []string{"One", "Two"} {
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title, Urgency: domain.UrgencyHigh}
		res, createErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(createErr, qt.IsNil)
		sent, results = append(sent, cmd), append(results, res)
	}
	c.Assert(copied.Close(), qt.IsNil)
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, staging.path, "tasks", "command_receipts")
	c.Assert(conn.Close(), qt.IsNil)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM pragma_table_info('tasks') WHERE name = 'pinned'`), qt.DeepEquals, []int{0})

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-4-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	c.Assert(column[int](c, f.raw(), `SELECT pinned FROM tasks ORDER BY title`), qt.DeepEquals, []int{0, 0})

	svc = f.service(upgraded)
	for i, cmd := range sent {
		stored := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, info.Workspace, cmd.ID)
		})
		c.Assert(stored.Pinned(), qt.IsFalse)
		// The upgrade places the tasks in Inbox in their creation order.
		c.Assert(stored, qt.Equals, withKey(c, results[i].Task(), creationKey(i+1)), qt.Commentf("task %d keeps every field", i))
		again, replayErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(replayErr, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		// A result stored before schema 8 has no sort key.
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, results[i].Task(), ""),
			qt.Commentf("command %d replays its schema 4 result", i))
	}

	edited, err := svc.UpdateTask(bounded(t), owner, application.UpdateTask{
		Workspace: info.Workspace, Key: f.key(), ID: sent[0].ID, ExpectedRevision: 1, Patch: domain.TaskPatch{Pinned: domain.Set(true)},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(edited.Task().Pinned(), qt.IsTrue)
	c.Assert(edited.Task().Record().Urgency, qt.Equals, domain.UrgencyHigh)
}
