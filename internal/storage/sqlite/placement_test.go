package sqlite_test

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// referencesToTasks lists the tables with a foreign key to tasks.
const referencesToTasks = `SELECT DISTINCT m.name FROM sqlite_schema m, pragma_foreign_key_list(m.name) f
	WHERE m.type = 'table' AND f."table" = 'tasks'`

// TestNoTableReferencesTasks pins the precondition of migration 0008,
// which rebuilds the tasks table: at schema 7 no table has a foreign key
// to it, so dropping the old table breaks no reference. Migration 0009
// adds the provenance tables, 0012 the contacts and links of a task,
// 0015 the reminders and 0018 the capture proposals, which reference it;
// a later rebuild of tasks must handle exactly those.
func TestNoTableReferencesTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:7]
	v7, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	c.Assert(v7.Close(), qt.IsNil)
	c.Assert(column[string](c, f.raw(), referencesToTasks), qt.HasLen, 0)

	newest := newFixture(c)
	newest.open()
	c.Assert(column[string](c, newest.raw(), referencesToTasks+` ORDER BY m.name`), qt.DeepEquals,
		[]string{
			"capture_proposals", "field_overrides", "provenance_edges", "reminders", "review_conditions",
			"source_interpretations", "task_contacts", "task_links",
		})
}

// TestUpgradeFromSchema7 upgrades a store with tasks, groups and receipts
// that schema 7 holds. Migration 0008 places every task in Inbox, in the
// creation order of its workspace, with the inherited organization, and
// rewrites the old spelling of the canceled status; each receipt replays
// its result, which has no sort key; and a new task goes after the old
// ones. As in [TestUpgradeFromSchema6], the rows come from this build and
// are copied back with the columns of schema 7.
func TestUpgradeFromSchema7(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:7]
	v7, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v7.Info()
	c.Assert(v7.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 7)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM pragma_table_info('tasks') WHERE name = 'sort_key'`), qt.DeepEquals, []int{0})

	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	svc := staging.service(copied)
	owner := application.Actor{Principal: info.Owner}
	acme := f.orgID()
	_, err = svc.CreateOrganization(bounded(t), owner, application.CreateOrganization{
		Workspace: info.Workspace, Key: f.key(), ID: acme, Name: "Acme",
	})
	c.Assert(err, qt.IsNil)
	work := f.groupID()
	_, err = svc.CreateGroup(bounded(t), owner, application.CreateGroup{
		Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work", Organization: acme,
	})
	c.Assert(err, qt.IsNil)
	var sent []application.CreateTask
	var results []application.MutationResult
	for _, title := range []string{"One", "Two", "Three"} {
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title}
		res, createErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(createErr, qt.IsNil)
		sent, results = append(sent, cmd), append(results, res)
	}
	canceled, err := svc.TransitionTask(bounded(t), owner, application.TransitionTask{
		Workspace: info.Workspace, Key: f.key(), ID: sent[2].ID, ExpectedRevision: 1, Transition: domain.Transition{Action: domain.ActionCancel},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(copied.Close(), qt.IsNil)
	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	unstage(c, conn, staging.path, "organizations", "groups", "tasks", "command_receipts", "change_records")
	c.Assert(conn.Close(), qt.IsNil)
	c.Assert(column[string](c, f.raw(), `SELECT status FROM tasks WHERE id = ?`, sent[2].ID.String()),
		qt.DeepEquals, []string{storedCanceled})
	// Another workspace's tasks, created before this one's, rank on their
	// own: 0008 numbers the keys of each workspace from 1.
	other, early, by := f.orgID().String(), "2000-01-01T00:00:00.000000Z", info.Owner.String()
	_, err = f.raw().ExecContext(bounded(t), `INSERT INTO workspaces (id, kind, name, created_at) VALUES (?, 'local', 'Other', ?)`,
		other, early)
	c.Assert(err, qt.IsNil)
	for _, title := range []string{"Other one", "Other two"} {
		_, err = f.raw().ExecContext(bounded(t), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency,
			created_at, created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind)
			VALUES (?, ?, 1, ?, 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none')`, other, f.taskID().String(), title, early, by, early, by)
		c.Assert(err, qt.IsNil)
	}

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-7-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	c.Assert(column[string](c, f.raw(), `SELECT title || ' ' || sort_key FROM tasks WHERE workspace_id = ? ORDER BY sort_key`, other),
		qt.DeepEquals, []string{"Other one " + string(creationKey(1)), "Other two " + string(creationKey(2))})
	c.Assert(column[string](c, f.raw(), `SELECT title || ' ' || sort_key || ' ' || ifnull(group_id, 'inbox') || ' ' ||
		organization_assignment || ' ' || ifnull(organization_id, '-') || ' ' || status FROM tasks WHERE workspace_id = ?
		ORDER BY sort_key`, info.Workspace.String()),
		qt.DeepEquals, []string{
			"One " + string(creationKey(1)) + " inbox inherited - open",
			"Two " + string(creationKey(2)) + " inbox inherited - open",
			"Three " + string(creationKey(3)) + " inbox inherited - canceled",
		})
	c.Assert(column[int](c, f.raw(), `SELECT DISTINCT affected_truncated FROM command_receipts`), qt.DeepEquals, []int{0})

	svc = f.service(upgraded)
	for i, cmd := range sent {
		again, replayErr := svc.CreateTask(bounded(t), owner, cmd)
		c.Assert(replayErr, qt.IsNil)
		c.Assert(again.Replayed, qt.IsTrue)
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, results[i].Task(), ""),
			qt.Commentf("command %d replays its schema 7 result, which has no sort key", i))
		e, ok := again.Entity.(application.TaskEntity)
		c.Assert(ok, qt.IsTrue)
		c.Assert(e.Organization.IsZero(), qt.IsTrue)
	}
	c.Assert(canceled.Task().Status(), qt.Equals, domain.StatusCanceled)

	page, err := svc.ListTasks(bounded(t), owner, application.ListTasks{
		Workspace: info.Workspace, Inbox: true, Order: application.OrderManual,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(tasksOf(page), qt.CmpEquals(cmpDomain), []domain.Task{
		withKey(c, results[0].Task(), creationKey(1)), withKey(c, results[1].Task(), creationKey(2)),
		withKey(c, canceled.Task(), creationKey(3)),
	}, qt.Commentf("Inbox in manual order is the creation order"))
	next, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: info.Workspace, Key: f.key(), Title: "Four"})
	c.Assert(err, qt.IsNil)
	c.Assert(next.Task().SortKey() > creationKey(3), qt.IsTrue, qt.Commentf("%q goes last", next.Task().SortKey()))
	res, err := svc.MoveTask(bounded(t), owner, application.MoveTask{
		Workspace: info.Workspace, Key: f.key(), ID: sent[0].ID, ExpectedRevision: 1, Group: work,
	})
	c.Assert(err, qt.IsNil)
	e, ok := res.Entity.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue)
	c.Assert(e.Organization, qt.Equals, acme, qt.Commentf("an upgraded task inherits from the group it moves to"))
}

// TestManualCursorRefusesARespreadList pages a group in manual order and,
// between the two pages, moves a task between two keys with no room
// between them, which spreads the keys of the whole list again. Under the
// cursor's old key the second page would repeat tasks when the new keys
// are above it and skip them when they are below; the cursor is refused
// instead, and the list read again from its start holds every task once.
func TestManualCursorRefusesARespreadList(t *testing.T) {
	t.Parallel()
	low := []string{"1", "2", strings.Repeat("a", 128), strings.Repeat("a", 127) + "b", "c", "d"}
	high := []string{"w", "x", "x" + strings.Repeat("a", 127), "x" + strings.Repeat("a", 126) + "b", "y", "z"}
	tests := []struct {
		name string
		keys []string
		// left moves the cursor's task to another group before the
		// respread, so its key no longer shows the respread.
		left bool
		want []string
	}{
		{"low keys, which would repeat", low, false, []string{"t1", "t2", "t3", "t6", "t4", "t5"}},
		{"high keys, which would skip", high, false, []string{"t1", "t2", "t3", "t6", "t4", "t5"}},
		{"the cursor's task left first", high, true, []string{"t1", "t3", "t6", "t4", "t5"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			svc := f.service(s)
			info := s.Info()
			owner := application.Actor{Principal: info.Owner}
			work, home := f.groupID(), f.groupID()
			_, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work"})
			c.Assert(err, qt.IsNil)
			_, err = svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: home, Name: "Home"})
			c.Assert(err, qt.IsNil)
			var tasks []domain.Task
			for i, title := range []string{"t1", "t2", "t3", "t4", "t5", "t6"} {
				res, createErr := svc.CreateTask(bounded(t), owner, application.CreateTask{
					Workspace: info.Workspace, Key: f.key(), Title: title, Group: work,
				})
				c.Assert(createErr, qt.IsNil)
				tasks = append(tasks, res.Task())
				_, err = f.raw().ExecContext(bounded(t), `UPDATE tasks SET sort_key = ? WHERE id = ?`, tc.keys[i], res.Task().ID().String())
				c.Assert(err, qt.IsNil)
			}
			q := application.ListTasks{Workspace: info.Workspace, Group: work, Order: application.OrderManual, Limit: 2}
			titles := func(p application.TaskPage) []string {
				var out []string
				for _, e := range p.Tasks {
					out = append(out, e.Task.Record().Title)
				}
				return out
			}
			first, err := svc.ListTasks(bounded(t), owner, q)
			c.Assert(err, qt.IsNil)
			c.Assert(titles(first), qt.DeepEquals, []string{"t1", "t2"})
			if tc.left {
				_, err = svc.MoveTask(bounded(t), owner, application.MoveTask{
					Workspace: info.Workspace, Key: f.key(), ID: tasks[1].ID(), ExpectedRevision: 1, Group: home,
				})
				c.Assert(err, qt.IsNil)
			}
			res, err := svc.MoveTask(bounded(t), owner, application.MoveTask{
				Workspace: info.Workspace, Key: f.key(), ID: tasks[5].ID(), ExpectedRevision: 1, Group: work, After: domain.Set(tasks[2].ID()),
			})
			c.Assert(err, qt.IsNil)
			c.Assert(res.Affected, qt.HasLen, len(tc.want), qt.Commentf("the move spread the keys of the list again"))

			q.After, q.Limit = q.CursorAfter(first.Tasks[1].Task), 10
			_, err = svc.ListTasks(bounded(t), owner, q)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
			c.Assert(err, qt.ErrorMatches, `.*the order of this list changed; start again.*`)
			q.After = application.Cursor{}
			again, err := svc.ListTasks(bounded(t), owner, q)
			c.Assert(err, qt.IsNil)
			c.Assert(titles(again), qt.DeepEquals, tc.want)
		})
	}
}

// TestAnOrganizationChangeDerivesInheritedTasksOnly changes the
// organization of a group that holds inherited tasks, open, archived and
// deleted ones, and a task with an explicit organization: exactly the
// inherited ones get a derived change record.
func TestAnOrganizationChangeDerivesInheritedTasksOnly(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	info := s.Info()
	owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
	acme := f.orgID()
	_, err := svc.CreateOrganization(bounded(t), owner, application.CreateOrganization{
		Workspace: info.Workspace, Key: f.key(), ID: acme, Name: "Acme",
	})
	c.Assert(err, qt.IsNil)
	work := f.groupID()
	_, err = svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work"})
	c.Assert(err, qt.IsNil)
	add := func(title string) domain.Task {
		res, createErr := svc.CreateTask(bounded(t), owner, application.CreateTask{
			Workspace: info.Workspace, Key: f.key(), Title: title, Group: work,
		})
		c.Assert(createErr, qt.IsNil)
		return res.Task()
	}
	open, archived, deleted, explicit := add("open"), add("archived"), add("deleted"), add("explicit")
	for _, tc := range []struct {
		task   domain.Task
		action domain.Action
	}{{archived, domain.ActionArchive}, {deleted, domain.ActionDelete}} {
		_, err = svc.TransitionTask(bounded(t), owner, application.TransitionTask{
			Workspace: info.Workspace, Key: f.key(), ID: tc.task.ID(), ExpectedRevision: 1, Transition: domain.Transition{Action: tc.action},
		})
		c.Assert(err, qt.IsNil)
	}
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		cur, getErr := tx.Task(ctx, info.Workspace, explicit.ID())
		if getErr != nil {
			return getErr
		}
		next, _, assignErr := cur.AssignOrganization(domain.TaskOrganization{Assignment: domain.AssignmentExplicit},
			cur.Record().UpdatedAt, info.Owner)
		if assignErr != nil {
			return assignErr
		}
		return tx.UpdateTask(ctx, next, cur.Revision())
	}), qt.IsNil)

	res, err := svc.UpdateGroup(bounded(t), owner, application.UpdateGroup{
		Workspace: info.Workspace, Key: f.key(), ID: work, ExpectedRevision: 1, Patch: domain.GroupPatch{Organization: domain.Set(acme)},
	})
	c.Assert(err, qt.IsNil)
	var got []string
	c.Assert(s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		records, listErr := tx.Changes(ctx, info.Workspace, application.FeedPosition{Seq: res.CommitSeq - 1}, res.CommitSeq, math.MaxInt)
		for _, r := range records {
			if r.Op == application.ChangeDerived {
				got = append(got, r.ID)
			}
		}
		return listErr
	}), qt.IsNil)
	want := []string{open.ID().String(), archived.ID().String(), deleted.ID().String()}
	slices.Sort(got)
	slices.Sort(want)
	c.Assert(got, qt.DeepEquals, want)
}

// TestCorruptInheritingTasksAreRefused tampers with a task that inherits
// the organization of its group: listing the inheriting tasks reports
// corrupt data instead of a reference without a task ID or a revision.
func TestCorruptInheritingTasksAreRefused(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		update string
		msg    string
	}{
		{"a task ID", `id = 'not-an-id'`, `read a task reference: the identifier is not a lowercase canonical UUID`},
		{"a revision", `revision = 0`, `read a task reference: the task TASK has a revision below 1`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			svc := f.service(s)
			info := s.Info()
			owner := application.Actor{Principal: info.Owner, LocalClient: "taskline-cli"}
			work := f.groupID()
			_, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work"})
			c.Assert(err, qt.IsNil)
			res, err := svc.CreateTask(bounded(t), owner, application.CreateTask{
				Workspace: info.Workspace, Key: f.key(), Title: "inherits", Group: work,
			})
			c.Assert(err, qt.IsNil)
			// The CHECK constraints refuse these rows, so the tampering
			// connection ignores them, as another tool could.
			f.exec(`PRAGMA ignore_check_constraints = ON; UPDATE tasks SET ` + tc.update)

			err = write(c, s, func(ctx context.Context, tx application.Tx) error {
				_, listErr := tx.InheritingTasks(ctx, info.Workspace, work)
				return listErr
			})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, strings.ReplaceAll(tc.msg, "TASK", res.Task().ID().String()))
		})
	}
}

// TestRawSQLCannotMisplaceATask writes tasks with plain SQL, as another
// tool could, and checks that the schema refuses a group or an
// organization of another workspace, a key that is not one, and an
// assignment no task can have.
func TestRawSQLCannotMisplaceATask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	ws, by := info.Workspace.String(), info.Owner.String()
	acme := f.newOrg(s, "Acme")
	work := f.newGroup(s, domain.Group{}, "Work", "V")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		if err := tx.InsertOrganization(ctx, acme); err != nil {
			return err
		}
		return tx.InsertGroup(ctx, work)
	}), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	conn := foreignKeys(c, f)
	other := f.orgID().String()
	foreignGroup, foreignOrg := f.groupID().String(), f.orgID().String()
	for _, q := range []string{
		`INSERT INTO workspaces (id, kind, name, created_at) VALUES ('` + other + `', 'local', 'Other', '2026-11-26T08:00:00.000000Z')`,
		`INSERT INTO organizations (workspace_id, id, revision, name, name_key, created_at, created_by, updated_at, updated_by)
		  VALUES ('` + other + `', '` + foreignOrg + `', 1, 'Globex', 'globex', '', '` + by + `', '', '` + by + `')`,
		`INSERT INTO groups (workspace_id, id, revision, depth, name, name_key, sort_key, created_at, created_by, updated_at, updated_by)
		  VALUES ('` + other + `', '` + foreignGroup + `', 1, 1, 'Foreign', 'foreign', 'V', '', '` + by + `', '', '` + by + `')`,
	} {
		_, err := conn.ExecContext(bounded(c), q)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", q))
	}
	insert := func(group, key, assignment string, org any) error {
		var g any
		if group != "" {
			g = group
		}
		_, err := conn.ExecContext(bounded(c), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency,
			created_at, created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind,
			group_id, sort_key, organization_assignment, organization_id)
			VALUES (?, ?, 1, 'Synthetic', 'open', 'normal', '', ?, '', ?, 1, 0, 'none', ?, ?, ?, ?)`,
			ws, f.taskID().String(), by, by, g, key, assignment, org)
		return err
	}
	fk := `(?s).*FOREIGN KEY constraint failed.*`
	check := func(what string) string { return `(?s).*CHECK constraint failed: .*` + what + `.*` }
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"a group of another workspace", insert(foreignGroup, "V", "inherited", nil), fk},
		{"an unknown group", insert(f.groupID().String(), "V", "inherited", nil), fk},
		{"an organization of another workspace", insert("", "V", "explicit", foreignOrg), fk},
		{"an empty key", insert("", "", "inherited", nil), check("length\\(sort_key\\)")},
		{"a key that ends in 0", insert("", "V0", "inherited", nil), check("sort_key")},
		{"a key with a dash", insert("", "V-1", "inherited", nil), check("sort_key")},
		{"a key of 129", insert("", strings.Repeat("V", 129), "inherited", nil), check("length\\(sort_key\\)")},
		{"an unknown assignment", insert("", "V", "shared", nil), check("organization_assignment IN")},
		{
			"an inherited assignment with an organization", insert("", "V", "inherited", acme.ID().String()),
			check("organization_assignment = 'explicit' OR"),
		},
	}
	for _, tc := range tests {
		c.Assert(tc.err, qt.ErrorMatches, tc.want, qt.Commentf("%s", tc.name))
	}
	c.Assert(insert(work.ID().String(), "V", "explicit", acme.ID().String()), qt.IsNil)
	c.Assert(insert(work.ID().String(), "W", "explicit", nil), qt.IsNil, qt.Commentf("explicitly personal"))
	c.Assert(insert("", strings.Repeat("z", 128), "inherited", nil), qt.IsNil)
}

// TestReceiptsKeepTheCutOfAffected stores the receipt of a command whose
// affected list was cut and reads the flag back.
func TestReceiptsKeepTheCutOfAffected(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	info := s.Info()
	for _, cut := range []bool{true, false} {
		receipt := application.Receipt{
			Key:         application.ReceiptKey{Lineage: info.AuthorityLineage, Actor: info.Owner, Key: f.key()},
			RequestHash: strings.Repeat("ab", 32), CommandType: application.CommandDeleteGroup, WorkspaceID: info.Workspace,
			Outcome: application.OutcomeApplied, CreatedAt: f.clock.Now(), AffectedTruncated: cut,
			Affected: []application.Affected{{Kind: application.KindGroup, ID: f.groupID().String(), Revision: 2}},
		}
		c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveReceipt(ctx, receipt) }), qt.IsNil)
		got := view(c, s, func(ctx context.Context, tx application.ReadTx) (application.Receipt, error) {
			r, _, err := tx.Receipt(ctx, receipt.Key)
			return r, err
		})
		c.Assert(got.AffectedTruncated, qt.Equals, cut)
	}
	_, err := f.raw().ExecContext(bounded(t), `UPDATE command_receipts SET affected_truncated = 2`)
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`)
}

// TestManualOrderPagesUnderChanges pages through a group in manual order
// while tasks are added before the cursor and moved behind it: a page
// continues after the last task the client saw, in the current order,
// and never repeats one.
func TestManualOrderPagesUnderChanges(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	info := s.Info()
	owner := application.Actor{Principal: info.Owner}
	work := f.groupID()
	_, err := svc.CreateGroup(bounded(t), owner, application.CreateGroup{Workspace: info.Workspace, Key: f.key(), ID: work, Name: "Work"})
	c.Assert(err, qt.IsNil)
	add := func(title string, after domain.Patch[domain.TaskID]) domain.Task {
		res, createErr := svc.CreateTask(bounded(t), owner, application.CreateTask{
			Workspace: info.Workspace, Key: f.key(), Title: title, Group: work, After: after,
		})
		c.Assert(createErr, qt.IsNil)
		return res.Task()
	}
	a := add("a", domain.Patch[domain.TaskID]{})
	b := add("b", domain.Patch[domain.TaskID]{})
	add("c", domain.Patch[domain.TaskID]{})
	d := add("d", domain.Patch[domain.TaskID]{})
	q := application.ListTasks{Workspace: info.Workspace, Group: work, Order: application.OrderManual, Limit: 2}
	titles := func(page application.TaskPage) []string {
		var out []string
		for _, e := range page.Tasks {
			out = append(out, e.Task.Record().Title)
		}
		return out
	}

	first, err := svc.ListTasks(bounded(t), owner, q)
	c.Assert(err, qt.IsNil)
	c.Assert(titles(first), qt.DeepEquals, []string{"a", "b"})
	c.Assert(first.More, qt.IsTrue)
	add("before the cursor", domain.Set(a.ID()))
	_, err = svc.MoveTask(bounded(t), owner, application.MoveTask{
		Workspace: info.Workspace, Key: f.key(), ID: d.ID(), ExpectedRevision: 1, Group: work, After: domain.Set(b.ID()),
	})
	c.Assert(err, qt.IsNil)

	q.After = q.CursorAfter(first.Tasks[1].Task)
	second, err := svc.ListTasks(bounded(t), owner, q)
	c.Assert(err, qt.IsNil)
	c.Assert(titles(second), qt.DeepEquals, []string{"d", "c"})
	c.Assert(second.More, qt.IsFalse)
}
