package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// TestDeadlinesRoundTrip sets each kind of deadline through the command
// layer; the stored task equals the one the command returned, and the
// columns hold the values the schema documents.
func TestDeadlinesRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace

	res, err := svc.CreateTask(bounded(t), owner, application.CreateTask{
		Workspace: ws, Key: f.key(), Title: "Due on a day",
		Deadline: &domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-10-25", TimeZone: "Europe/Prague"},
	})
	c.Assert(err, qt.IsNil)
	task := res.Task()
	const columns = `SELECT deadline_kind || '|' || ifnull(deadline_date, 'null') || '|' || ifnull(deadline_at, 'null') || '|' ||
		ifnull(deadline_zone, 'null') || '|' || ifnull(deadline_overdue_at, 'null') FROM tasks`
	c.Assert(column[string](c, f.raw(), columns), qt.DeepEquals,
		[]string{"date|2026-10-25|null|Europe/Prague|2026-10-25T23:00:00.000000Z"}, qt.Commentf("a 25-hour day"))
	for _, step := range []struct {
		patch domain.Patch[domain.DeadlineInput]
		row   string
	}{
		{
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-04T14:30", TimeZone: "Asia/Kolkata"}),
			"datetime|null|2026-12-04T09:00:00.000000Z|Asia/Kolkata|2026-12-04T09:00:00.000000Z",
		},
		{
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T09:00:00.1234567Z", TimeZone: "Pacific/Chatham"}),
			"datetime|null|2026-12-04T09:00:00.123456Z|Pacific/Chatham|2026-12-04T09:00:00.123456Z",
		},
		{domain.Clear[domain.DeadlineInput](), "none|null|null|null|null"},
	} {
		res, err := svc.UpdateTask(bounded(t), owner, application.UpdateTask{
			Workspace: ws, Key: f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
			Patch: domain.TaskPatch{Deadline: step.patch},
		})
		c.Assert(err, qt.IsNil)
		c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
		task = res.Task()
		stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, task.ID())
		})
		c.Assert(stored, qt.Equals, task)
		c.Assert(column[string](c, f.raw(), columns), qt.DeepEquals, []string{step.row})
	}
	c.Assert(column[string](c, f.raw(), `SELECT json_extract(affected, '$[0].fields') FROM audit_records
		WHERE command_type = 'tasks.update' ORDER BY seq`), qt.DeepEquals, []string{`["deadline"]`, `["deadline"]`, `["deadline"]`})
}

// TestDeadlineColumnsRefuseInconsistentRows writes straight to the
// database, past the domain: the schema alone refuses each combination of
// deadline columns that no deadline has.
func TestDeadlineColumnsRefuseInconsistentRows(t *testing.T) {
	t.Parallel()
	const (
		date    = `'2026-12-04'`
		instant = `'2026-12-04T13:30:00.000000Z'`
		zone    = `'Europe/Prague'`
	)
	set := func(kind, d, at, z, overdue string) string {
		return `UPDATE tasks SET deadline_kind = ` + kind + `, deadline_date = ` + d + `, deadline_at = ` + at +
			`, deadline_zone = ` + z + `, deadline_overdue_at = ` + overdue
	}
	tests := map[string]string{
		"none with a date":                  set(`'none'`, date, `NULL`, `NULL`, `NULL`),
		"none with an instant":              set(`'none'`, `NULL`, instant, `NULL`, `NULL`),
		"none with a zone":                  set(`'none'`, `NULL`, `NULL`, zone, `NULL`),
		"none with an overdue time":         set(`'none'`, `NULL`, `NULL`, `NULL`, instant),
		"date without a date":               set(`'date'`, `NULL`, `NULL`, zone, instant),
		"date without a zone":               set(`'date'`, date, `NULL`, `NULL`, instant),
		"date without an overdue time":      set(`'date'`, date, `NULL`, zone, `NULL`),
		"date with an instant":              set(`'date'`, date, instant, zone, instant),
		"datetime without an instant":       set(`'datetime'`, `NULL`, `NULL`, zone, instant),
		"datetime without a zone":           set(`'datetime'`, `NULL`, instant, `NULL`, instant),
		"datetime with a date":              set(`'datetime'`, date, instant, zone, instant),
		"datetime without an overdue time":  set(`'datetime'`, `NULL`, instant, zone, `NULL`),
		"datetime overdue at another time":  set(`'datetime'`, `NULL`, instant, zone, `'2026-12-04T13:30:00.000001Z'`),
		"an unknown kind":                   set(`'soon'`, `NULL`, `NULL`, `NULL`, `NULL`),
		"no kind":                           set(`NULL`, `NULL`, `NULL`, `NULL`, `NULL`),
		"a date that is not YYYY-MM-DD":     set(`'date'`, `'2026-12-4'`, `NULL`, zone, instant),
		"a date with a time":                set(`'date'`, `'2026-12-04T00:00'`, `NULL`, zone, instant),
		"an empty zone":                     set(`'date'`, date, `NULL`, `''`, instant),
		"a zone longer than 64 bytes":       set(`'date'`, date, `NULL`, `'`+strings.Repeat("A", 65)+`'`, instant),
		"a zone of 33 two-byte code points": set(`'date'`, date, `NULL`, `'`+strings.Repeat("Ё", 33)+`'`, instant),
		"a date stored as a number":         set(`'date'`, `20261204`, `NULL`, zone, instant),
		"a kind stored as a number":         set(`1`, `NULL`, `NULL`, `NULL`, `NULL`),
	}
	// A refused statement changes nothing, so one row serves every case.
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	f.insert(s, f.newTask(s, "Guarded"))
	for name, stmt := range tests {
		_, err := f.raw().ExecContext(bounded(t), stmt)
		c.Assert(err, qt.ErrorMatches, `(?s).*(CHECK|NOT NULL) constraint failed.*|.*cannot store .* value in .* column.*`,
			qt.Commentf("%s", name))
	}
	// Each kind's valid shape passes, so the refusals above are about the
	// combination and not the statement.
	for name, stmt := range map[string]string{
		"none":     set(`'none'`, `NULL`, `NULL`, `NULL`, `NULL`),
		"date":     set(`'date'`, date, `NULL`, zone, instant),
		"datetime": set(`'datetime'`, `NULL`, instant, zone, instant),
		"64 bytes": set(`'date'`, date, `NULL`, `'`+strings.Repeat("A", 64)+`'`, instant),
	} {
		_, err := f.raw().ExecContext(bounded(t), stmt)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", name))
	}
}

// TestStoredDeadlinesAreChecked: a row whose deadline the schema accepts
// but no command writes, such as a date with an overdue time days off or
// a zone that is not an IANA name, reads as corrupt.
func TestStoredDeadlinesAreChecked(t *testing.T) {
	t.Parallel()
	for name, stmt := range map[string]string{
		"overdue days after the date": `UPDATE tasks SET deadline_kind = 'date', deadline_date = '2026-12-04',
			deadline_zone = 'Europe/Prague', deadline_overdue_at = '2026-12-09T00:00:00.000000Z'`,
		"a date that does not exist": `UPDATE tasks SET deadline_kind = 'date', deadline_date = '2026-02-30',
			deadline_zone = 'Europe/Prague', deadline_overdue_at = '2026-02-30T23:00:00.000000Z'`,
		"a zone named Local": `UPDATE tasks SET deadline_kind = 'datetime', deadline_at = '2026-12-04T13:30:00.000000Z',
			deadline_zone = 'Local', deadline_overdue_at = '2026-12-04T13:30:00.000000Z'`,
		"an instant in another layout": `UPDATE tasks SET deadline_kind = 'datetime', deadline_at = '2026-12-04 13:30:00',
			deadline_zone = 'UTC', deadline_overdue_at = '2026-12-04 13:30:00'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			task := f.newTask(s, "Damaged")
			f.insert(s, task)
			f.exec(stmt)
			_, err := f.service(s).GetTask(bounded(t), application.Actor{Principal: s.Info().Owner},
				application.GetTask{Workspace: task.WorkspaceID(), ID: task.ID()})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, `(?s)read task .*: deadline: .*`)
		})
	}
}

// TestUpgradeFromSchema5 upgrades a store with tasks and receipts that
// schema 5 holds: every task has no deadline after the upgrade, each
// receipt replays its result, and a deadline can be set on the upgraded
// store. As in [TestUpgradeFromSchema4], the rows come from this build
// and are copied back with the columns of schema 5; a result of a task
// without a deadline has no member that schema 5 lacks.
func TestUpgradeFromSchema5(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:5]
	v5, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v5.Info()
	c.Assert(v5.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 5)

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
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title, Pinned: true}
		res, createErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(createErr, qt.IsNil)
		sent, results = append(sent, cmd), append(results, res)
	}
	c.Assert(copied.Close(), qt.IsNil)
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, staging.path, "tasks", "command_receipts")
	c.Assert(conn.Close(), qt.IsNil)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM pragma_table_info('tasks') WHERE name LIKE 'deadline%'`),
		qt.DeepEquals, []int{0})

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-5-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	c.Assert(column[string](c, f.raw(), `SELECT deadline_kind || '|' || ifnull(deadline_date, '') || ifnull(deadline_at, '') ||
		ifnull(deadline_zone, '') || ifnull(deadline_overdue_at, '') FROM tasks ORDER BY title`), qt.DeepEquals, []string{"none|", "none|"})

	svc = f.service(upgraded)
	for i, cmd := range sent {
		stored := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, info.Workspace, cmd.ID)
		})
		c.Assert(stored.Deadline(), qt.Equals, domain.Deadline{})
		// The upgrade places the tasks in Inbox in their creation order.
		c.Assert(stored, qt.Equals, withKey(c, results[i].Task(), creationKey(i+1)), qt.Commentf("task %d keeps every field", i))
		again, replayErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(replayErr, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		// A result stored before schema 8 has no sort key.
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, results[i].Task(), ""),
			qt.Commentf("command %d replays its schema 5 result", i))
	}

	edited, err := svc.UpdateTask(bounded(t), owner, application.UpdateTask{
		Workspace: info.Workspace, Key: f.key(), ID: sent[0].ID, ExpectedRevision: 1, Patch: domain.TaskPatch{
			Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"}),
		},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(edited.Task().Deadline().Kind(), qt.Equals, domain.DeadlineDate)
	c.Assert(edited.Task().Pinned(), qt.IsTrue)
}
