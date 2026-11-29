package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/testlimit"
)

type fixedClock struct{}

func (fixedClock) Now() time.Time { return time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC) }

// planTimeout bounds each store call of the white-box tests, like
// opTimeout in the black-box ones: a store that leaks its connection
// fails the test instead of hanging it, and mutation testing counts that
// mutant as killed rather than timed out.
const planTimeout = 5 * time.Second * testlimit.Scale

func boundedPlan(tb testing.TB) context.Context {
	tb.Helper()
	ctx, cancel := context.WithTimeout(tb.Context(), planTimeout)
	tb.Cleanup(cancel)
	return ctx
}

// TestListsUseTheirIndexes is a white-box test: which index SQLite picks is
// not visible through the store's API, and a list that falls back to a
// table scan or a sort still returns the right rows, only slower. Each
// list must page through its own partial index in index order.
func TestListsUseTheirIndexes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "plan.sqlite"), BuildID: "sha256:synthetic-build",
		Clock: fixedClock{}, IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	id, err := domain.ParseTaskID("aaaaaaaa-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id, WorkspaceID: s.Info().Workspace, Title: "Cursor",
		At: fixedClock{}.Now(), By: s.Info().Owner,
	})
	c.Assert(err, qt.IsNil)

	tests := []struct {
		visibility domain.Visibility
		index      string
	}{
		{domain.VisibilityWorking, "tasks_working"},
		{domain.VisibilityArchived, "tasks_archived"},
		{domain.VisibilityDeleted, "tasks_deleted"},
	}
	for _, tc := range tests {
		for _, statuses := range [][]domain.Status{nil, {domain.StatusOpen, domain.StatusWaiting}} {
			for _, after := range []application.Cursor{{}, application.ListTasks{}.CursorAfter(task)} {
				filter := application.TaskFilter{Visibility: tc.visibility, Statuses: statuses}
				query, args, err := tasksQuery(s.Info().Workspace, filter, after, 10)
				c.Assert(err, qt.IsNil)
				got := queryPlan(c, s, query, args)
				c.Assert(got, qt.Matches, `SEARCH tasks USING INDEX `+tc.index+` \(workspace_id=\?.*\)`,
					qt.Commentf("%s, statuses %v, cursor %v", tc.visibility, statuses, !after.IsZero()))
				c.Assert(strings.Contains(got, "TEMP B-TREE"), qt.IsFalse, qt.Commentf("the index order is the list order: %s", got))
			}
		}
	}
}

// TestDenialsUseTheirIndex is a white-box test for the same reason as
// TestListsUseTheirIndexes: the query that finds the run a repeated
// denial joins must search the audit_denials index in its order, and the
// count of a client's recent denial records must search
// audit_denials_by_client, or every denial scans the whole audit trail.
func TestDenialsUseTheirIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "plan.sqlite"), BuildID: "sha256:synthetic-build",
		Clock: fixedClock{}, IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })

	client, since := "aaaaaaaa-0000-4000-8000-000000000001", formatTime(fixedClock{}.Now())
	for _, build := range []any{"sha256:synthetic-build", nil} {
		got := queryPlan(c, s, latestDenial, []any{client, "tasks.create", "missing_scope", "[]", build, since})
		c.Assert(got, qt.Matches,
			`SEARCH audit_records USING (COVERING )?INDEX audit_denials `+
				`\(client_id=\? AND command_type=\? AND reason=\? AND affected=\? AND build_id=\? AND last_seen_at>\?\)`,
			qt.Commentf("build %v", build))
		c.Assert(strings.Contains(got, "TEMP B-TREE"), qt.IsFalse, qt.Commentf("the index order is the order of the runs: %s", got))
	}
	c.Assert(queryPlan(c, s, recentDenials, []any{client, since}), qt.Matches,
		`SEARCH audit_records USING COVERING INDEX audit_denials_by_client \(client_id=\? AND created_at>\?\)`)
}

// TestPurgeFindsResultsByIndex is a white-box test for the same reason as
// TestListsUseTheirIndexes: the purge drops the stored results of a batch
// of tasks in one statement, which must search
// command_receipts_by_result_entity, or every purge scans every receipt.
func TestPurgeFindsResultsByIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "plan.sqlite"), BuildID: "sha256:synthetic-build",
		Clock: fixedClock{}, IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	got := queryPlan(c, s, pruneResults, []any{s.Info().Workspace.String(), `["aaaaaaaa-0000-4000-8000-000000000001"]`})
	c.Assert(got, qt.Matches, `SEARCH command_receipts USING INDEX command_receipts_by_result_entity \(workspace_id=\? AND <expr>=\?\).*`)
}

// queryPlan returns the details of the plan of query, joined by "; ".
func queryPlan(c *qt.C, s *Store, query string, args []any) string {
	c.Helper()
	rows, err := s.reader.QueryContext(boundedPlan(c), `EXPLAIN QUERY PLAN `+query, args...)
	c.Assert(err, qt.IsNil)
	defer func() { c.Check(rows.Close(), qt.IsNil) }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		c.Assert(rows.Scan(&id, &parent, &unused, &detail), qt.IsNil)
		plan = append(plan, detail)
	}
	c.Assert(rows.Err(), qt.IsNil)
	return strings.Join(plan, "; ")
}

// TestActivityFindsRecordsByIndex is a white-box test for the same reason
// as TestListsUseTheirIndexes: the recent activity of a context card must
// search audit_records_by_entity for each ID in its scope, and find the
// scope of a group by index, or every card scans the whole audit table.
func TestActivityFindsRecordsByIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "plan.sqlite"), BuildID: "sha256:synthetic-build",
		Clock: fixedClock{}, IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	task, err := domain.ParseTaskID("aaaaaaaa-0000-4000-8000-000000000001")
	c.Assert(err, qt.IsNil)
	group, err := domain.ParseGroupID("aaaaaaaa-0000-4000-8000-000000000002")
	c.Assert(err, qt.IsNil)
	for _, target := range []domain.ContextTarget{domain.TaskContext(task), domain.GroupContext(group)} {
		query, args := activityQuery(s.Info().Workspace, target, 10)
		got := queryPlan(c, s, query, args)
		c.Assert(got, qt.Matches, `.*SCAN scope; SEARCH audit_records USING INDEX audit_records_by_entity \(workspace_id=\? AND <expr>=\?\).*`,
			qt.Commentf("%s", target.Kind()))
		for _, table := range []string{"audit_records", "groups", "tasks"} {
			c.Assert(strings.Contains(got, "SCAN "+table), qt.IsFalse, qt.Commentf("%s: %s", target.Kind(), got))
		}
	}
}

// TestRecentContextsFindResumesByIndex is a white-box test for the same
// reason as TestListsUseTheirIndexes: the recent contexts must walk
// audit_resumes_by_actor from the newest resume in the index order, with
// no sort that would read every resume first, and look up each target by
// its key, or every Open Quickly scans the whole audit table, which grows
// with every command.
func TestRecentContextsFindResumesByIndex(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	s, err := Open(boundedPlan(t), Options{
		Path: filepath.Join(c.TempDir(), "plan.sqlite"), BuildID: "sha256:synthetic-build",
		Clock: fixedClock{}, IDs: ids.NewSequence(c.Name()),
	})
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(s.Close(), qt.IsNil) })
	info := s.Info()
	got := queryPlan(c, s, recentContextsQuery, []any{info.Workspace.String(), info.Owner.String()})
	c.Assert(got, qt.Matches,
		`SEARCH a USING INDEX audit_resumes_by_actor \(workspace_id=\? AND actor_id=\?\); `+
			`CORRELATED SCALAR SUBQUERY \d+; SEARCH t USING INDEX sqlite_autoindex_tasks_\d+ \(workspace_id=\? AND id=\?\); `+
			`CORRELATED SCALAR SUBQUERY \d+; SEARCH g USING INDEX sqlite_autoindex_groups_\d+ \(workspace_id=\? AND id=\?\)`)
}
