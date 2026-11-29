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

// TestUpgradeFromSchema6 upgrades a store with tasks, deadlines and
// receipts that schema 6 holds: the tasks keep every field, each receipt
// replays its result, the store has no organizations and no groups, and
// both can be created on the upgraded store. As in
// [TestUpgradeFromSchema5], the rows come from this build and are copied
// back with the columns of schema 6.
func TestUpgradeFromSchema6(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:6]
	v6, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v6.Info()
	c.Assert(v6.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 6)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM sqlite_schema WHERE name IN ('organizations', 'groups')`),
		qt.DeepEquals, []int{0})

	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	svc := staging.service(copied)
	owner := application.Actor{Principal: info.Owner}
	var sent []application.CreateTask
	var results []application.MutationResult
	for i, title := range []string{"One", "Two"} {
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title, Pinned: i == 0}
		if i == 1 {
			cmd.Deadline = &domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"}
		}
		res, createErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(createErr, qt.IsNil)
		sent, results = append(sent, cmd), append(results, res)
	}
	c.Assert(copied.Close(), qt.IsNil)
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, staging.path, "tasks", "command_receipts", "change_records")
	c.Assert(conn.Close(), qt.IsNil)

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-6-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	c.Assert(column[int](c, f.raw(), `SELECT (SELECT count(*) FROM organizations) + (SELECT count(*) FROM groups)`),
		qt.DeepEquals, []int{0})

	svc = f.service(upgraded)
	for i, cmd := range sent {
		stored := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, info.Workspace, cmd.ID)
		})
		// The upgrade places the tasks in Inbox in their creation order.
		c.Assert(stored, qt.Equals, withKey(c, results[i].Task(), creationKey(i+1)), qt.Commentf("task %d keeps every field", i))
		again, replayErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(replayErr, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		// A result stored before schema 8 has no sort key.
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, results[i].Task(), ""),
			qt.Commentf("command %d replays its schema 6 result", i))
	}

	acme := f.orgID()
	_, err = svc.CreateOrganization(bounded(t), owner, application.CreateOrganization{
		Workspace: info.Workspace, Key: f.key(), ID: acme, Name: "Acme",
	})
	c.Assert(err, qt.IsNil)
	res, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{
		Workspace: info.Workspace, Key: f.key(), Name: "Work", Organization: acme,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.CommitSeq, qt.Equals, results[1].CommitSeq+2, qt.Commentf("the change feed continues"))
	groups, err := svc.ListGroups(bounded(t), owner, application.ListGroups{Workspace: info.Workspace})
	c.Assert(err, qt.IsNil)
	c.Assert(groups, qt.HasLen, 1)
	c.Assert(groups[0].Organization, qt.Equals, acme)
}
