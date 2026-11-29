package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestUpgradeMatrix upgrades a store from every earlier schema version to
// the newest one. Each store holds tasks that this build wrote, copied
// back with the columns of its version ([unstage]). The upgraded store
// has the schema of a new store, keeps the tasks, passes the checks,
// exports, and purges a task deleted after the upgrade.
func TestUpgradeMatrix(t *testing.T) {
	t.Parallel()
	for v := 1; v < newest(qt.New(t)); v++ {
		t.Run("from schema "+strconv.Itoa(v), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			f.base = builtIn(c)[:v]
			old, err := sqlite.Open(bounded(t), f.options(nil))
			c.Assert(err, qt.IsNil)
			info := old.Info()
			c.Assert(old.Close(), qt.IsNil)

			staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
			c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
			_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
			c.Assert(err, qt.IsNil)
			copied := staging.open()
			owner := application.Actor{Principal: info.Owner}
			var ids []domain.TaskID
			for _, title := range []string{"One", "Two"} {
				id := f.taskID()
				_, createErr := staging.service(copied).CreateTask(bounded(t), owner,
					application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: id, Title: title})
				c.Assert(createErr, qt.IsNil)
				ids = append(ids, id)
			}
			c.Assert(copied.Close(), qt.IsNil)
			var tables []string
			for _, table := range []string{"tasks", "command_receipts", "change_records"} {
				if len(column[string](c, f.raw(), `SELECT name FROM sqlite_schema WHERE type = 'table' AND name = ?`, table)) > 0 {
					tables = append(tables, table)
				}
			}
			conn, err := f.raw().Conn(bounded(t))
			c.Assert(err, qt.IsNil)
			unstage(c, conn, staging.path, tables...)
			c.Assert(conn.Close(), qt.IsNil)

			s, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
			c.Assert(err, qt.IsNil)
			c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
			c.Assert(s.Info().SchemaVersion, qt.Equals, newest(c))
			c.Assert(s.Check(bounded(t)), qt.IsNil)
			c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"One", "Two"})
			fresh := newFixture(c)
			c.Assert(fresh.open(), qt.Not(qt.IsNil))
			schema := `SELECT type || ' ' || name || ': ' || ifnull(sql, '') FROM sqlite_schema ORDER BY type, name`
			c.Assert(column[string](c, f.raw(), schema), qt.DeepEquals, column[string](c, fresh.raw(), schema),
				qt.Commentf("an upgraded store has the schema of a new one"))

			svc := f.service(s)
			stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
				return tx.Task(ctx, info.Workspace, ids[0])
			})
			_, err = svc.TransitionTask(bounded(t), owner, application.TransitionTask{
				Workspace: info.Workspace, Key: f.key(), ID: ids[0], ExpectedRevision: stored.Revision(),
				Transition: domain.Transition{Action: domain.ActionDelete},
			})
			c.Assert(err, qt.IsNil)
			f.clock.advance(time.Hour)
			r, err := svc.PurgeDeleted(bounded(t), info.Owner, time.Hour)
			c.Assert(err, qt.IsNil)
			c.Assert(r.Tasks, qt.Equals, 1)
			c.Assert(taskTitles(c, f.path), qt.DeepEquals, []string{"Two"})
			_, m := export(c, s)
			c.Assert(m.Tables["deleted_ids"].Rows, qt.Equals, 1)
		})
	}
}
