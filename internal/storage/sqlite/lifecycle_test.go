package sqlite_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// schema1TaskColumns are the task columns of schemas 1 and 2. The upgrade
// tests write old stores with them, since this build writes the newer
// columns too.
const schema1TaskColumns = `workspace_id, id, revision, title, excerpt, details, status, urgency,
	created_at, created_by, updated_at, updated_by, completed_at, canceled_at`

// insertAtSchema1 writes an open task to a store at schema 1 or 2.
func (f *fixture) insertAtSchema1(task domain.Task) {
	f.c.Helper()
	r := task.Record()
	at := r.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000Z")
	_, err := f.raw().ExecContext(bounded(f.c),
		`INSERT INTO tasks (`+schema1TaskColumns+`) VALUES (?, ?, 1, ?, ?, ?, 'open', 'normal', ?, ?, ?, ?, ?, ?)`,
		r.WorkspaceID.String(), r.ID.String(), r.Title, nil, nil, at, r.CreatedBy.String(), at, r.UpdatedBy.String(), nil, nil)
	f.c.Assert(err, qt.IsNil)
}

// transition runs one lifecycle command as actor and returns its result.
func transition(c *qt.C, svc *application.Service, actor application.Actor, ws domain.WorkspaceID, key domain.IdempotencyKey,
	task domain.Task, tr domain.Transition,
) (application.MutationResult, error) {
	c.Helper()
	return svc.TransitionTask(bounded(c), actor, application.TransitionTask{
		Workspace: ws, Key: key, ID: task.ID(), ExpectedRevision: task.Revision(), Transition: tr,
	})
}

func TestLifecycleRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace

	task := f.newTask(s, "Round trip")
	f.insert(s, task)
	for _, tr := range []domain.Transition{
		{Action: domain.ActionCancel},
		{Action: domain.ActionArchive},
		{Action: domain.ActionReopen, Status: domain.StatusWaiting},
		{Action: domain.ActionDelete},
		{Action: domain.ActionRestore},
		{Action: domain.ActionUnarchive},
	} {
		res, err := transition(c, svc, owner, ws, f.key(), task, tr)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", tr.Action))
		task = res.Task()
		stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, task.ID())
		})
		c.Assert(stored, qt.Equals, task, qt.Commentf("after %s every lifecycle field survives storage", tr.Action))
	}
	c.Assert(task.ActivationSeq(), qt.Equals, int64(2), qt.Commentf("only the unarchive made the task alertable again"))

	// Archived and deleted at once, read back from the columns.
	for _, tr := range []domain.Transition{{Action: domain.ActionArchive}, {Action: domain.ActionDelete}} {
		res, err := transition(c, svc, owner, ws, f.key(), task, tr)
		c.Assert(err, qt.IsNil)
		task = res.Task()
	}
	var archived, deleted string
	var activation int64
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT archived_at, deleted_at, activation_seq FROM tasks`).
		Scan(&archived, &deleted, &activation), qt.IsNil)
	c.Assert(archived < deleted, qt.IsTrue, qt.Commentf("%s, %s", archived, deleted))
	c.Assert(deleted, qt.Equals, task.Record().DeletedAt.Format("2006-01-02T15:04:05.000000Z"))
	c.Assert(activation, qt.Equals, int64(2))
}

// TestLifecycleColumnsRefuseInvalidValues writes straight to the database,
// past the domain, so only the schema stands between a bad value and the
// store.
func TestLifecycleColumnsRefuseInvalidValues(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"activation zero":               `UPDATE tasks SET activation_seq = 0`,
		"activation above the revision": `UPDATE tasks SET activation_seq = revision + 1`,
		"activation negative":           `UPDATE tasks SET activation_seq = -1`,
		"activation missing":            `UPDATE tasks SET activation_seq = NULL`,
		"activation as text":            `UPDATE tasks SET activation_seq = 'one'`,
		"unknown status":                `UPDATE tasks SET status = 'snoozed'`,
		"archived as a blob":            `UPDATE tasks SET archived_at = x'01'`,
		"deleted as a blob":             `UPDATE tasks SET deleted_at = x'01'`,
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
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	f.insert(s, f.newTask(s, "Defaults"))
	var activation int64
	var archived, deleted *string
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT activation_seq, archived_at, deleted_at FROM tasks`).
		Scan(&activation, &archived, &deleted), qt.IsNil)
	c.Assert([]any{activation, archived, deleted}, qt.DeepEquals, []any{int64(1), (*string)(nil), (*string)(nil)})
}

// TestCorruptLifecycleRowsAreReported tampers with the lifecycle columns
// in ways the schema allows but the domain does not.
func TestCorruptLifecycleRowsAreReported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		tamper string
		msg    string
	}{
		{"bad archive time", `UPDATE tasks SET archived_at = 'last week'`, `read task .*: parse a stored time: .*`},
		{"bad delete time", `UPDATE tasks SET deleted_at = 'soon'`, `read task .*: parse a stored time: .*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			s := f.open()
			task := f.newTask(s, "Victim")
			f.insert(s, task)
			f.exec(tc.tamper)
			_, err := f.service(s).GetTask(bounded(t), application.Actor{Principal: s.Info().Owner},
				application.GetTask{Workspace: task.WorkspaceID(), ID: task.ID()})
			assertCorrupt(c, err)
			c.Assert(err, qt.ErrorMatches, tc.msg)
		})
	}
}

// TestListsByVisibility pages through each list of a mixed set of tasks on
// the real store.
func TestListsByVisibility(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace

	want := map[domain.Visibility][]string{domain.VisibilityWorking: nil, domain.VisibilityArchived: nil, domain.VisibilityDeleted: nil}
	created := []string{"w0", "a0", "d0", "w1", "da", "a1", "w2", "d1"}
	for i, name := range created {
		res, err := svc.CreateTask(bounded(t), owner, application.CreateTask{Workspace: ws, Key: f.key(), Title: name})
		c.Assert(err, qt.IsNil)
		task := res.Task()
		var trs []domain.Transition
		switch name[0] {
		case 'a':
			trs = []domain.Transition{{Action: domain.ActionArchive}}
		case 'd':
			trs = []domain.Transition{{Action: domain.ActionDelete}}
			if name == "da" {
				trs = []domain.Transition{{Action: domain.ActionArchive}, {Action: domain.ActionDelete}}
			}
		}
		if i%2 == 1 {
			trs = append([]domain.Transition{{Action: domain.ActionComplete}}, trs...)
		}
		for _, tr := range trs {
			res, err = transition(c, svc, owner, ws, f.key(), task, tr)
			c.Assert(err, qt.IsNil)
			task = res.Task()
		}
		want[task.Visibility()] = append(want[task.Visibility()], name)
	}
	c.Assert(want, qt.DeepEquals, map[domain.Visibility][]string{
		domain.VisibilityWorking:  {"w0", "w1", "w2"},
		domain.VisibilityArchived: {"a0", "a1"},
		domain.VisibilityDeleted:  {"d0", "da", "d1"},
	})

	list := func(q application.ListTasks) []string {
		c.Helper()
		q.Workspace, q.Limit = ws, 1
		var out []string
		for {
			page, err := svc.ListTasks(bounded(t), owner, q)
			c.Assert(err, qt.IsNil)
			for _, task := range page.Tasks {
				out = append(out, task.Task.Record().Title)
			}
			// The workspace holds only the created tasks, so a cursor that
			// does not advance fails here instead of paging forever.
			c.Assert(len(out) <= len(created), qt.IsTrue, qt.Commentf("%q", out))
			if !page.More {
				return out
			}
			q.After = q.CursorAfter(page.Tasks[len(page.Tasks)-1].Task)
		}
	}
	for v, names := range want {
		c.Assert(list(application.ListTasks{Visibility: v}), qt.DeepEquals, names, qt.Commentf("%s", v))
	}
	completed := []domain.Status{domain.StatusCompleted}
	c.Assert(list(application.ListTasks{Statuses: completed}), qt.DeepEquals, []string{"w1"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityDeleted, Statuses: completed}), qt.DeepEquals, []string{"d1"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityArchived, Statuses: completed}), qt.DeepEquals, []string{"a0", "a1"})
	c.Assert(list(application.ListTasks{Statuses: []domain.Status{domain.StatusOpen, domain.StatusCanceled}}), qt.DeepEquals,
		[]string{"w0", "w2"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityArchived, Statuses: []domain.Status{domain.StatusWaiting}}), qt.IsNil)

	err := s.View(bounded(t), func(ctx context.Context, tx application.ReadTx) error {
		_, err := tx.Tasks(ctx, ws, application.TaskFilter{}, application.Cursor{}, 10)
		return err
	})
	c.Assert(err, qt.ErrorMatches, `list tasks: unknown visibility ""`, qt.Commentf("an unchecked filter never lists everything"))
}

// TestConcurrentTransitionsAtOneRevision sends changes that each apply on
// their own to one task at once, all at the revision the senders saw:
// exactly one applies and the others conflict at the revision it left. The
// first round includes a completion, the second, on the completed task, a
// reopen, and the third five edits and a completion.
func TestConcurrentTransitionsAtOneRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace
	open := f.newTask(s, "Contended while open")
	f.insert(s, open)
	done := f.newTask(s, "Contended while completed")
	f.insert(s, done)
	res, err := transition(c, svc, owner, ws, f.key(), done, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	done = res.Task()
	edited := f.newTask(s, "Contended edit")
	f.insert(s, edited)

	// A contender sends one command at the revision the task has.
	type contender func(key domain.IdempotencyKey, task domain.Task) (application.MutationResult, error)
	change := func(tr domain.Transition) contender {
		return func(key domain.IdempotencyKey, task domain.Task) (application.MutationResult, error) {
			return transition(c, svc, owner, ws, key, task, tr)
		}
	}
	rename := func(title string) contender {
		return func(key domain.IdempotencyKey, task domain.Task) (application.MutationResult, error) {
			return svc.UpdateTask(bounded(c), owner, application.UpdateTask{
				Workspace: ws, Key: key, ID: task.ID(), ExpectedRevision: task.Revision(),
				Patch: domain.TaskPatch{Title: domain.Set(title)},
			})
		}
	}
	rounds := []struct {
		task  domain.Task
		calls []contender
	}{{open, []contender{
		change(domain.Transition{Action: domain.ActionComplete}),
		change(domain.Transition{Action: domain.ActionCancel}),
		change(domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting}),
		change(domain.Transition{Action: domain.ActionArchive}),
		change(domain.Transition{Action: domain.ActionDelete}),
	}}, {done, []contender{
		change(domain.Transition{Action: domain.ActionReopen}),
		change(domain.Transition{Action: domain.ActionReopen, Status: domain.StatusInProgress}),
		change(domain.Transition{Action: domain.ActionArchive}),
		change(domain.Transition{Action: domain.ActionDelete}),
	}}, {edited, []contender{
		// Edits contend with each other and with a lifecycle command: one
		// revision admits one writer, whatever the command.
		rename("Edit 1"), rename("Edit 2"), rename("Edit 3"), rename("Edit 4"), rename("Edit 5"),
		change(domain.Transition{Action: domain.ActionComplete}),
	}}}
	for round, r := range rounds {
		results := make([]application.MutationResult, len(r.calls))
		errs := make([]error, len(r.calls))
		var wg sync.WaitGroup
		for i, call := range r.calls {
			key := f.key()
			wg.Go(func() { results[i], errs[i] = call(key, r.task) })
		}
		wg.Wait()
		applied := -1
		for i, err := range errs {
			if err == nil {
				c.Assert(applied, qt.Equals, -1, qt.Commentf("round %d: both %d and %d applied", round, applied, i))
				applied = i
				continue
			}
			rc, isConflict := errors.AsType[*application.RevisionConflictError](err)
			c.Assert(isConflict, qt.IsTrue, qt.Commentf("round %d: %v", round, err))
			current, isTask := rc.Current.(application.TaskEntity)
			c.Assert(isTask, qt.IsTrue, qt.Commentf("round %d: %T", round, rc.Current))
			c.Assert(current.Task.Revision(), qt.Equals, r.task.Revision()+1, qt.Commentf("round %d: %d", round, i))
		}
		c.Assert(applied, qt.Not(qt.Equals), -1, qt.Commentf("round %d: nothing applied", round))
		c.Assert(results[applied].Task().Revision(), qt.Equals, r.task.Revision()+1)
		stored := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, r.task.ID())
		})
		c.Assert(stored, qt.Equals, results[applied].Task())
	}
	var receipts int
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT count(*) FROM command_receipts`).Scan(&receipts), qt.IsNil)
	c.Assert(receipts, qt.Equals, 4, qt.Commentf("the completion and one change per round; a conflict stores no receipt"))
}

// mcpClientColumns are the columns of mcp_clients in every schema.
const mcpClientColumns = `id, principal_id, name, scopes, state, token_hash, created_at, token_issued_at, last_used_at, revoked_at`

// TestUpgradeFromSchema2 upgrades a store at schema 2 that holds open,
// completed and canceled tasks, the receipts of the commands that made them
// (one made through an MCP client) and the client. Every task reads back
// alertable or terminal in the working list with activation sequence 1,
// every old command still replays, and the lifecycle works on the old
// tasks.
func TestUpgradeFromSchema2(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:2]
	v2, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	info := v2.Info()
	c.Assert(v2.Close(), qt.IsNil)
	c.Assert(info.SchemaVersion, qt.Equals, 2)

	// This build writes the schema 3 columns, so the commands run on an
	// upgraded copy and their rows go back into the store at schema 2, with
	// the receipt results in their schema 2 form.
	staging := &fixture{c: c, path: filepath.Join(c.TempDir(), "staging.sqlite"), clock: f.clock, ids: f.ids}
	c.Assert(os.WriteFile(staging.path, nil, 0o600), qt.IsNil)
	_, err = f.raw().ExecContext(bounded(t), `VACUUM INTO ?`, staging.path)
	c.Assert(err, qt.IsNil)
	copied := staging.open()
	svc := staging.service(copied)
	owner := application.Actor{Principal: info.Owner}
	client := f.newClient(copied, "codex-personal", 1)
	c.Assert(write(c, copied, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }), qt.IsNil)
	token, err := domain.NewClientToken(bytes.NewReader(bytes.Repeat([]byte{1}, 32)))
	c.Assert(err, qt.IsNil)
	agent, _, err := svc.AuthenticateClient(bounded(t), "codex-personal", token.Reveal())
	c.Assert(err, qt.IsNil)

	type sentCmd struct {
		actor  application.Actor
		create *application.CreateTask
		change *application.TransitionTask
		result application.MutationResult
	}
	var sent []sentCmd
	create := func(actor application.Actor, title string) domain.Task {
		cmd := application.CreateTask{Workspace: info.Workspace, Key: f.key(), ID: f.taskID(), Title: title}
		res, cerr := svc.CreateTask(bounded(t), actor, cmd)
		c.Assert(cerr, qt.IsNil)
		sent = append(sent, sentCmd{actor: actor, create: &cmd, result: res})
		return res.Task()
	}
	change := func(task domain.Task, a domain.Action) domain.Task {
		cmd := application.TransitionTask{
			Workspace: info.Workspace, Key: f.key(), ID: task.ID(), ExpectedRevision: task.Revision(),
			Transition: domain.Transition{Action: a},
		}
		res, terr := svc.TransitionTask(bounded(t), owner, cmd)
		c.Assert(terr, qt.IsNil)
		sent = append(sent, sentCmd{actor: owner, change: &cmd, result: res})
		return res.Task()
	}
	open := create(agent, "Open, through the bridge")
	completed := change(create(owner, "Completed"), domain.ActionComplete)
	canceled := change(create(owner, "Canceled"), domain.ActionCancel)
	c.Assert(copied.Close(), qt.IsNil)

	conn, err := f.raw().Conn(bounded(t))
	c.Assert(err, qt.IsNil)
	for _, stmt := range []string{
		`ATTACH DATABASE '` + staging.path + `' AS staged`,
		// Migration 0012 moved the scopes column, so the columns are named.
		`INSERT INTO mcp_clients (` + mcpClientColumns + `) SELECT ` + mcpClientColumns + ` FROM staged.mcp_clients`,
		// Schema 2 stores the canceled status the old way.
		`INSERT INTO tasks (` + schema1TaskColumns + `) SELECT ` +
			strings.Replace(schema1TaskColumns, "status", `CASE status WHEN 'canceled' THEN '`+storedCanceled+`' ELSE status END`, 1) +
			` FROM staged.tasks`,
		`UPDATE workspaces SET change_seq = (SELECT change_seq FROM staged.workspaces WHERE id = workspaces.id)`,
		// Results stored at schema 2 spell the canceled status the old way,
		// and have no activation sequence, place or organization.
		`INSERT INTO command_receipts (authority_lineage, actor_id, client_id, idempotency_key, request_hash, command_type,
		     workspace_id, outcome, commit_seq, affected, result, created_at)
		 SELECT authority_lineage, actor_id, client_id, idempotency_key, request_hash, command_type,
		     workspace_id, outcome, commit_seq, affected,
		     json_remove(CASE json_extract(result, '$.status')
		                 WHEN 'canceled' THEN json_set(result, '$.status', '` + storedCanceled + `') ELSE result END,
		                 '$.activation_seq', '$.group_id', '$.sort_key', '$.organization_assignment', '$.organization_id',
		                 '$.effective_organization_id'),
		     created_at
		   FROM staged.command_receipts`,
		`DETACH DATABASE staged`,
	} {
		_, err = conn.ExecContext(bounded(t), stmt)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", stmt))
	}
	c.Assert(conn.Close(), qt.IsNil)
	var withSeq int
	c.Assert(f.raw().QueryRowContext(bounded(t),
		`SELECT count(*) FROM command_receipts WHERE json_extract(result, '$.activation_seq') IS NOT NULL`).Scan(&withSeq), qt.IsNil)
	c.Assert(withSeq, qt.Equals, 0, qt.Commentf("the old results have no activation sequence"))
	var oldSpelling int
	c.Assert(f.raw().QueryRowContext(bounded(t),
		`SELECT count(*) FROM command_receipts WHERE json_extract(result, '$.status') = ?`, storedCanceled).Scan(&oldSpelling), qt.IsNil)
	c.Assert(oldSpelling, qt.Equals, 1, qt.Commentf("the result of the cancel has the old spelling"))
	c.Assert(column[string](c, f.raw(), `SELECT status FROM tasks WHERE id = ?`, canceled.ID().String()),
		qt.DeepEquals, []string{storedCanceled})

	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	c.Assert(upgraded.Info().Backup, qt.Matches, `.*/backups/pre-migration-2-to-`+strconv.Itoa(newest(c))+`-.*\.sqlite`)
	svc = f.service(upgraded)
	c.Assert(column[string](c, f.raw(), `SELECT status FROM tasks WHERE id = ?`, canceled.ID().String()),
		qt.DeepEquals, []string{string(domain.StatusCanceled)}, qt.Commentf("migration 0008 rewrites the old spelling"))

	page, err := svc.ListTasks(bounded(t), owner, application.ListTasks{Workspace: info.Workspace})
	c.Assert(err, qt.IsNil)
	c.Assert(tasksOf(page), qt.CmpEquals(cmpDomain), []domain.Task{
		withKey(c, open, creationKey(1)), withKey(c, completed, creationKey(2)), withKey(c, canceled, creationKey(3)),
	}, qt.Commentf("every old task is in the working list, unchanged but placed in Inbox, with activation sequence 1"))
	for _, task := range page.Tasks {
		c.Assert(task.Task.ActivationSeq(), qt.Equals, int64(1))
	}
	for _, v := range []domain.Visibility{domain.VisibilityArchived, domain.VisibilityDeleted} {
		other, lerr := svc.ListTasks(bounded(t), owner, application.ListTasks{Workspace: info.Workspace, Visibility: v})
		c.Assert(lerr, qt.IsNil)
		c.Assert(other.Tasks, qt.HasLen, 0, qt.Commentf("%s", v))
	}

	for i, cmd := range sent {
		var again application.MutationResult
		if cmd.create != nil {
			again, err = svc.CreateTask(bounded(t), cmd.actor, *cmd.create)
		} else {
			again, err = svc.TransitionTask(bounded(t), cmd.actor, *cmd.change)
		}
		c.Assert(err, qt.IsNil, qt.Commentf("command %d", i))
		c.Assert(again.Replayed, qt.IsTrue, qt.Commentf("command %d", i))
		c.Assert(again.Task(), qt.CmpEquals(cmpDomain), withKey(c, cmd.result.Task(), ""),
			qt.Commentf("command %d replays its schema 2 result, which has no sort key", i))
	}

	reopened, err := transition(c, svc, owner, info.Workspace, f.key(), completed, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil)
	c.Assert(reopened.Task().Status(), qt.Equals, domain.StatusOpen)
	c.Assert(reopened.Task().ActivationSeq(), qt.Equals, int64(2))
	archived, err := transition(c, svc, agent, info.Workspace, f.key(), canceled, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("the client may not archive"))
	c.Assert(archived.Task(), qt.Equals, domain.Task{})
	_, err = transition(c, svc, agent, info.Workspace, f.key(), canceled, domain.Transition{Action: domain.ActionReopen})
	c.Assert(err, qt.IsNil, qt.Commentf("the client may reopen"))
}

// storedCanceled is the spelling of the canceled status in the status
// column before schema 8, which the CHECK constraint of migration 0001
// names and migration 0008 rewrites.
const storedCanceled = "cancelled" //nolint:misspell // the stored value of migration 0001

// TestCanceledIsStoredAsTheDomainSpellsIt pins the status column after
// migration 0008: a canceled task is stored with the spelling of the
// domain, reads and filters need no mapping, and the column refuses the
// spelling of migration 0001.
func TestCanceledIsStoredAsTheDomainSpellsIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	svc := f.service(s)
	owner := application.Actor{Principal: s.Info().Owner}
	ws := s.Info().Workspace

	open := f.newTask(s, "Still open")
	f.insert(s, open)
	task := f.newTask(s, "Canceled")
	f.insert(s, task)
	res, err := transition(c, svc, owner, ws, f.key(), task, domain.Transition{Action: domain.ActionCancel})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Status(), qt.Equals, domain.StatusCanceled)

	var stored string
	c.Assert(f.raw().QueryRowContext(bounded(t), `SELECT status FROM tasks WHERE id = ?`, task.ID().String()).Scan(&stored), qt.IsNil)
	c.Assert(stored, qt.Equals, string(domain.StatusCanceled))

	read := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
		return tx.Task(ctx, ws, task.ID())
	})
	c.Assert(read, qt.Equals, res.Task())
	page, err := svc.ListTasks(bounded(t), owner, application.ListTasks{Workspace: ws, Statuses: []domain.Status{domain.StatusCanceled}})
	c.Assert(err, qt.IsNil)
	c.Assert(tasksOf(page), qt.CmpEquals(cmpDomain), []domain.Task{res.Task()})

	_, err = f.raw().ExecContext(bounded(t), `UPDATE tasks SET status = ? WHERE id = ?`, storedCanceled, task.ID().String())
	c.Assert(err, qt.ErrorMatches, `(?s).*CHECK constraint failed.*`)
}

// TestMigrationRestoresEveryRecord upgrades schema 2 stores that each hold
// one record the schema accepts and the domain refuses. The upgrade reads
// every task, MCP client and receipt back through the domain inside its
// transaction, so it fails with [sqlite.ErrRefusedRecord], names the record
// and the backup and leaves the store at schema 2, which the previous build
// and the backup still open; once the record is repaired the upgrade goes
// through.
func TestMigrationRestoresEveryRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// plant writes the record into the open schema 2 store and
		// returns the statements that break and repair it.
		plant  func(f *fixture, s *sqlite.Store) (breakIt, repair string)
		kind   string
		reason string
	}{
		{
			name: "task with a control character in the title",
			kind: "task",
			plant: func(f *fixture, s *sqlite.Store) (string, string) {
				f.insertAtSchema1(f.newTask(s, "Padding"))
				return `UPDATE tasks SET title = 'Pad' || char(1) || 'ding'`, `UPDATE tasks SET title = 'Padding'`
			},
			reason: `read a task: restore task [0-9a-f-]+: title: the title contains a control character`,
		},
		{
			name: "MCP client with an unreadable time",
			kind: "MCP client",
			plant: func(f *fixture, s *sqlite.Store) (string, string) {
				client := f.newClient(s, "codex-personal", 1)
				f.c.Assert(write(f.c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertClient(ctx, client) }), qt.IsNil)
				return `UPDATE mcp_clients SET created_at = 'yesterday'`, `UPDATE mcp_clients SET created_at = token_issued_at`
			},
			reason: `read MCP client [0-9a-f-]+: parse a stored time: .*`,
		},
		{
			name: "receipt whose result is not a task",
			kind: "command receipt",
			plant: func(f *fixture, s *sqlite.Store) (string, string) {
				// Written with the columns of schema 2, which this build's
				// SaveReceipt no longer matches.
				info := s.Info()
				_, err := f.raw().ExecContext(bounded(f.c), `INSERT INTO command_receipts (authority_lineage, actor_id, idempotency_key,
					    request_hash, command_type, workspace_id, outcome, commit_seq, affected, result, created_at)
					VALUES (?, ?, ?, ?, ?, ?, 'applied', 0, '[]', '{}', ?)`,
					info.AuthorityLineage, info.Owner.String(), f.key().String(), strings.Repeat("ab", 32), application.CommandCreateTask,
					info.Workspace.String(), f.clock.Now().UTC().Format("2006-01-02T15:04:05.000000Z"))
				f.c.Assert(err, qt.IsNil)
				return `UPDATE command_receipts SET result = '{"id": "not a task ID"}'`, `UPDATE command_receipts SET result = NULL`
			},
			reason: `decode the receipt result: id: .*`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := newFixture(c)
			f.base = builtIn(c)[:2]
			v2, err := sqlite.Open(bounded(t), f.options(nil))
			c.Assert(err, qt.IsNil)
			breakIt, repair := tc.plant(f, v2)
			c.Assert(v2.Close(), qt.IsNil)
			f.exec(breakIt)

			_, err = sqlite.Open(bounded(t), f.options(builtIn(c)))
			backups := f.backups()
			c.Assert(backups, qt.HasLen, 1)
			backup := filepath.Join(filepath.Dir(f.path), "backups", backups[0])
			c.Assert(err, qt.ErrorMatches, `the upgrade from schema version 2 to `+strconv.Itoa(newest(c))+` stopped: `+
				tc.kind+` [0-9a-f-]+ breaks a rule of this build: `+tc.reason+
				`\. The store stays at schema version 2, and its backup from before the upgrade is `+regexp.QuoteMeta(backup)+
				`\. Keep using the previous build, fix or delete the `+tc.kind+` there and upgrade again, or restore the backup\.`)
			c.Assert(err, qt.ErrorIs, sqlite.ErrRefusedRecord)
			c.Assert(errors.Is(err, sqlite.ErrCorrupt), qt.IsFalse, qt.Commentf("the store is rolled back intact; the upgrade failed"))
			versions, _ := f.schema("tasks")
			c.Assert(versions, qt.Equals, 2)
			c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM pragma_table_info('tasks') WHERE name = 'activation_seq'`),
				qt.DeepEquals, []int{0}, qt.Commentf("the columns of 0003 went with its transaction"))
			c.Assert(f.open().Info().SchemaVersion, qt.Equals, 2, qt.Commentf("the previous build opens the store"))
			copied := &fixture{c: c, path: backup, clock: f.clock, ids: f.ids, base: f.base}
			c.Assert(copied.open().Info().SchemaVersion, qt.Equals, 2, qt.Commentf("and the backup"))

			f.exec(repair)
			upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
			c.Assert(err, qt.IsNil)
			c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
			c.Assert(upgraded.Close(), qt.IsNil)
		})
	}
}

// TestARefusedRecordLeavesTheVersionBeforeTheUpgrade upgrades a schema 1
// store whose task title the current domain refuses. The upgrade to the
// newest schema runs every migration in one transaction, so every attempt
// fails the same way and leaves version 1, which the schema 1 build still
// opens; there the record is fixed, and the next upgrade records every
// migration.
func TestARefusedRecordLeavesTheVersionBeforeTheUpgrade(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	f.base = builtIn(c)[:1]
	v1, err := sqlite.Open(bounded(t), f.options(nil))
	c.Assert(err, qt.IsNil)
	task := f.newTask(v1, "Padding")
	f.insertAtSchema1(task)
	c.Assert(v1.Close(), qt.IsNil)
	f.exec(`UPDATE tasks SET title = 'Pad' || char(1) || 'ding'`)

	for attempt := range 2 {
		_, err = sqlite.Open(bounded(t), f.options(builtIn(c)))
		c.Assert(err, qt.ErrorIs, sqlite.ErrRefusedRecord, qt.Commentf("attempt %d", attempt+1))
		c.Assert(f.backupVersions(), qt.DeepEquals, []string{"1-to-" + strconv.Itoa(newest(c))},
			qt.Commentf("each attempt backs up version 1"))
		backup := filepath.Join(filepath.Dir(f.path), "backups", f.backups()[0])
		c.Assert(err.Error(), qt.Equals, "the upgrade from schema version 1 to "+strconv.Itoa(newest(c))+" stopped: task "+task.ID().String()+
			" breaks a rule of this build: read a task: restore task "+task.ID().String()+": title: the title contains a control character. "+
			"The store stays at schema version 1, and its backup from before the upgrade is "+backup+". "+
			"Keep using the previous build, fix or delete the task there and upgrade again, or restore the backup.")
		versions, clients := f.schema("mcp_clients")
		c.Assert(versions, qt.Equals, 1, qt.Commentf("attempt %d", attempt+1))
		c.Assert(clients, qt.IsFalse, qt.Commentf("migration 0002 rolls back with the refused upgrade"))
	}
	c.Assert(f.open().Info().SchemaVersion, qt.Equals, 1, qt.Commentf("the schema 1 build opens the store"))

	f.exec(`UPDATE tasks SET title = 'Padding'`)
	upgraded, err := sqlite.Open(bounded(t), f.options(builtIn(c)))
	c.Assert(err, qt.IsNil)
	c.Cleanup(func() { c.Check(upgraded.Close(), qt.IsNil) })
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	var history []string
	for _, m := range builtIn(c) {
		history = append(history, m.Name+" "+build)
	}
	c.Assert(column[string](c, f.raw(), `SELECT name || ' ' || applied_by_build FROM schema_migrations ORDER BY version`),
		qt.DeepEquals, history)
}
