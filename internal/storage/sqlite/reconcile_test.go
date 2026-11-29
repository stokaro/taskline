package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// shiftingZone is a tz database of the one zone Test/Shift, whose offset
// a test changes between two opens of the store, as a tz database update
// between two starts of the core does.
type shiftingZone struct {
	mu    sync.Mutex
	hours int
}

func (z *shiftingZone) Load(name string) (*time.Location, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if name != "Test/Shift" {
		return nil, errors.New("unknown time zone " + name)
	}
	return time.FixedZone(name, z.hours*3600), nil
}

// set gives the zone the offset, in hours east of UTC.
func (z *shiftingZone) set(hours int) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.hours = hours
}

// queryPlan returns the detail column of the plan of query, an EXPLAIN
// QUERY PLAN statement.
func queryPlan(c *qt.C, db *sql.DB, query string, args ...any) []string {
	c.Helper()
	rows, err := db.QueryContext(bounded(c), query, args...)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(rows.Close(), qt.IsNil) }()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		c.Assert(rows.Scan(&id, &parent, &unused, &detail), qt.IsNil)
		details = append(details, detail)
	}
	c.Assert(rows.Err(), qt.IsNil)
	return details
}

func (f *fixture) serviceIn(s *sqlite.Store, zones domain.Zones) *application.Service {
	return application.New(application.Config{
		Store: s, Clock: f.clock, IDs: f.ids, Lineage: s.Info().AuthorityLineage, Zones: zones, BuildID: build,
	})
}

// openAgain opens the store at the fixture's path once more; the caller
// closes it.
func (f *fixture) openAgain() *sqlite.Store {
	f.c.Helper()
	s, err := sqlite.Open(bounded(f.c), f.options(nil))
	f.c.Assert(err, qt.IsNil)
	return s
}

// TestReconcileAcrossOpens: a date deadline is set while its zone is one
// hour ahead of UTC; the zone moves to two hours before the store opens
// again, and the reconcile there moves the stored overdue time, records a
// derived change at the unchanged revision and audits the change as the
// system. A third open with the same rules writes nothing: no audit
// record, no change record and no new sequence.
func TestReconcileAcrossOpens(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	zones := &shiftingZone{hours: 1}

	s := f.openAgain()
	info := s.Info()
	owner := application.Actor{Principal: info.Owner}
	id := f.taskID()
	_, err := f.serviceIn(s, zones).CreateTask(bounded(t), owner, application.CreateTask{
		Workspace: info.Workspace, Key: f.key(), ID: id, Title: "Due",
		Deadline: &domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Test/Shift"},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	db := f.raw()
	overdue := func() []string {
		return column[string](c, db, `SELECT deadline_overdue_at FROM tasks WHERE id = ?`, id.String())
	}
	count := func(query string) int { return column[int](c, db, query)[0] }
	c.Assert(overdue(), qt.DeepEquals, []string{"2026-12-04T23:00:00.000000Z"})
	seq := count(`SELECT change_seq FROM workspaces`)
	audits, changes := count(`SELECT count(*) FROM audit_records`), count(`SELECT count(*) FROM change_records`)

	zones.set(2)
	s = f.openAgain()
	r, err := f.serviceIn(s, zones).ReconcileDeadlines(application.WithRequestID(bounded(t), "0123456789ab-0"), info.Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Reconciled{Checked: 1, Moved: 1, Commits: 1})
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(overdue(), qt.DeepEquals, []string{"2026-12-04T22:00:00.000000Z"})
	c.Assert(column[int](c, db, `SELECT revision FROM tasks WHERE id = ?`, id.String()), qt.DeepEquals, []int{1})
	c.Assert(count(`SELECT change_seq FROM workspaces`), qt.Equals, seq+1)
	c.Assert(column[string](c, db, `SELECT json_array(seq, ordinal, entity_kind, entity_id, revision, op) FROM change_records
	  WHERE seq = ?`, seq+1), qt.DeepEquals, []string{`[` + strconv.Itoa(seq+1) + `,0,"task","` + id.String() + `",1,"derived"]`})
	c.Assert(column[string](c, db, `SELECT json_array(ifnull(workspace_id, '-'), seq, command_type, outcome, reason, actor_id,
	       client_kind, ifnull(client_id, '-'), ifnull(client_name, '-'), ifnull(idempotency_key, '-'), json(affected),
	       request_id, build_id)
	  FROM audit_records WHERE client_kind = 'system'`), qt.DeepEquals, []string{
		`["` + info.Workspace.String() + `",` + strconv.Itoa(seq+1) + `,"tasks.reconcile_deadlines","applied","tz_rules_changed","` +
			info.Owner.String() + `","system","-","-","-",[{"kind":"task","id":"` + id.String() + `","before":1,"after":1,` +
			`"fields":["overdue_at"]}],"0123456789ab-0","` + build + `"]`,
	})
	c.Assert(count(`SELECT count(*) FROM command_receipts WHERE command_type = 'tasks.reconcile_deadlines'`), qt.Equals, 0)

	audits, changes = audits+1, changes+1
	s = f.openAgain()
	r, err = f.serviceIn(s, zones).ReconcileDeadlines(bounded(t), info.Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Reconciled{Checked: 1})
	c.Assert(s.Close(), qt.IsNil)
	c.Assert(count(`SELECT change_seq FROM workspaces`), qt.Equals, seq+1)
	c.Assert(count(`SELECT count(*) FROM audit_records`), qt.Equals, audits)
	c.Assert(count(`SELECT count(*) FROM change_records`), qt.Equals, changes)
}

// TestReconcileInBatches pages through the tasks with a date deadline in
// the store's own query: 257 of them take two commits of 256 and 1.
// Datetime deadlines and tasks without one are not read.
func TestReconcileInBatches(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	zones := &shiftingZone{hours: 1}
	date, err := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Test/Shift"}.Resolve(zones)
	c.Assert(err, qt.IsNil)
	instant, err := domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T10:00:00Z", TimeZone: "Test/Shift"}.Resolve(zones)
	c.Assert(err, qt.IsNil)
	n := application.ReconcileBatch + 1
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		for i := range n + 2 {
			in := domain.NewTask{
				ID: f.taskID(), WorkspaceID: s.Info().Workspace, Title: "Due", At: f.clock.Now(), By: s.Info().Owner, Deadline: date,
			}
			switch i {
			case n:
				in.Deadline = instant
			case n + 1:
				in.Deadline = domain.Deadline{}
			}
			task, createErr := domain.CreateTask(in)
			if createErr != nil {
				return createErr
			}
			if insertErr := tx.InsertTask(ctx, task); insertErr != nil {
				return insertErr
			}
		}
		return nil
	}), qt.IsNil)

	zones.set(-3)
	r, err := f.serviceIn(s, zones).ReconcileDeadlines(bounded(t), s.Info().Owner)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Reconciled{Checked: n, Moved: n, Commits: 2})
	db := f.raw()
	c.Assert(column[string](c, db, `SELECT seq || ':' || count(*) FROM change_records WHERE op = 'derived' GROUP BY seq ORDER BY seq`),
		qt.DeepEquals, []string{"1:256", "2:1"})
	c.Assert(column[string](c, db, `SELECT seq || ':' || json_array_length(affected) FROM audit_records ORDER BY seq`),
		qt.DeepEquals, []string{"1:256", "2:1"})
	c.Assert(column[string](c, db, `SELECT DISTINCT deadline_overdue_at FROM tasks WHERE deadline_kind = 'date'`),
		qt.DeepEquals, []string{"2026-12-05T03:00:00.000000Z"})
	c.Assert(column[string](c, db, `SELECT DISTINCT deadline_overdue_at FROM tasks WHERE deadline_kind = 'datetime'`),
		qt.DeepEquals, []string{"2026-12-04T10:00:00.000000Z"})
	c.Assert(column[string](c, db, `SELECT max(entity_id) FROM change_records WHERE seq = 1`)[0] <
		column[string](c, db, `SELECT entity_id FROM change_records WHERE seq = 2`)[0], qt.IsTrue,
		qt.Commentf("the second batch starts after the last task of the first"))
}

// TestDateDeadlineTasksReadsTheIndex: the query of the reconcile reads
// the index of the tasks with a date deadline in its order, so its cost
// follows the number of those tasks.
func TestDateDeadlineTasksReadsTheIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.open()
	db := f.raw()
	for _, tc := range []struct {
		query string
		args  []any
	}{
		{
			query: `EXPLAIN QUERY PLAN SELECT * FROM tasks WHERE workspace_id = ? AND deadline_kind = 'date' ORDER BY id LIMIT 256`,
			args:  []any{"ws"},
		},
		{
			query: `EXPLAIN QUERY PLAN SELECT * FROM tasks WHERE workspace_id = ? AND deadline_kind = 'date' AND id > ?
			  ORDER BY id LIMIT 256`,
			args: []any{"ws", "id"},
		},
	} {
		plan := queryPlan(c, db, tc.query, tc.args...)
		c.Assert(plan, qt.HasLen, 1, qt.Commentf("no sort step: %q", plan))
		c.Assert(plan[0], qt.Matches, `SEARCH tasks USING INDEX tasks_with_date_deadlines .*`)
	}
}
