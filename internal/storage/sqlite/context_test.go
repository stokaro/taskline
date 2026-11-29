package sqlite_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// currentContext reads the owner's current context of s.
func currentContext(c *qt.C, s *sqlite.Store) (domain.CurrentContext, bool) {
	c.Helper()
	type found struct {
		ctx domain.CurrentContext
		ok  bool
	}
	got := view(c, s, func(ctx context.Context, tx application.ReadTx) (found, error) {
		cc, ok, err := tx.CurrentContext(ctx, s.Info().Workspace, s.Info().Owner)
		return found{cc, ok}, err
	})
	return got.ctx, got.ok
}

// TestCurrentContextRoundTrip: a current context is stored new at
// revision 0, then only at the revision it was read at; it reads back
// with its target and resume time, is found by its target, and keeps its
// row, at a new revision, when cleared.
func TestCurrentContextRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws, owner := s.Info().Workspace, s.Info().Owner
	task := f.newTask(s, "Write the report")
	f.insert(s, task)
	group := f.newGroup(s, domain.Group{}, "Work", "V")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, group) }), qt.IsNil)

	_, ok := currentContext(c, s)
	c.Assert(ok, qt.IsFalse, qt.Commentf("no context before the first resume"))

	first, changed, err := domain.NewCurrentContext(ws, owner).ResumeTask(task, f.clock.Now())
	c.Assert([]any{changed, err}, qt.DeepEquals, []any{true, nil})
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveCurrentContext(ctx, first, 0) }), qt.IsNil)
	got, ok := currentContext(c, s)
	c.Assert(ok, qt.IsTrue)
	c.Assert(got, qt.Equals, first)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveCurrentContext(ctx, first, 0) })
	c.Assert(err, qt.ErrorIs, application.ErrDuplicate, qt.Commentf("a second context of the principal"))

	on := func(target domain.ContextTarget) []domain.CurrentContext {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.CurrentContext, error) {
			return tx.ContextsOn(ctx, ws, target)
		})
	}
	c.Assert(on(domain.TaskContext(task.ID())), qt.CmpEquals(cmpDomain), []domain.CurrentContext{first})
	c.Assert(on(domain.GroupContext(group.ID())), qt.HasLen, 0)

	second, _, err := first.ResumeGroup(group, f.clock.Now())
	c.Assert(err, qt.IsNil)
	err = write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveCurrentContext(ctx, second, 2) })
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("the stored context is at revision 1"))
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveCurrentContext(ctx, second, 1) }), qt.IsNil)
	got, _ = currentContext(c, s)
	c.Assert(got, qt.Equals, second)
	c.Assert(on(domain.TaskContext(task.ID())), qt.HasLen, 0)
	c.Assert(on(domain.GroupContext(group.ID())), qt.CmpEquals(cmpDomain), []domain.CurrentContext{second})

	cleared := second.Clear()
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.SaveCurrentContext(ctx, cleared, 2) }), qt.IsNil)
	got, ok = currentContext(c, s)
	c.Assert(ok, qt.IsTrue, qt.Commentf("a cleared context keeps its row and its revision"))
	c.Assert(got, qt.Equals, cleared)
	c.Assert(got.Revision(), qt.Equals, domain.Revision(3))
}

// TestResumeNotesRoundTrip: the resume note of a task and of a group is
// stored with its time, and a cleared note clears both columns.
func TestResumeNotesRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws, owner := s.Info().Workspace, s.Info().Owner
	task := f.newTask(s, "Write the report")
	f.insert(s, task)
	group := f.newGroup(s, domain.Group{}, "Work", "V")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, group) }), qt.IsNil)
	readTask := func() domain.Task {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
			return tx.Task(ctx, ws, task.ID())
		})
	}
	readGroup := func() domain.Group {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Group, error) {
			return tx.Group(ctx, ws, group.ID())
		})
	}
	c.Assert(readTask().Resume().IsZero(), qt.IsTrue)
	c.Assert(readGroup().Resume().IsZero(), qt.IsTrue)

	parkedTask, _, err := task.Park("Стоп на итогах: \"totals\" next", f.clock.Now(), owner)
	c.Assert(err, qt.IsNil)
	parkedGroup, _, err := group.Park(strings.Repeat("ё", domain.MaxResumeNoteLength), f.clock.Now(), owner)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.UpdateTask(ctx, parkedTask, 1), tx.UpdateGroup(ctx, parkedGroup, 1))
	}), qt.IsNil)
	c.Assert(readTask(), qt.Equals, parkedTask)
	c.Assert(readGroup(), qt.Equals, parkedGroup, qt.Commentf("the longest note, in code points"))

	clearedTask, _, err := parkedTask.Park("", f.clock.Now(), owner)
	c.Assert(err, qt.IsNil)
	clearedGroup, _, err := parkedGroup.Park("", f.clock.Now(), owner)
	c.Assert(err, qt.IsNil)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return errors.Join(tx.UpdateTask(ctx, clearedTask, 2), tx.UpdateGroup(ctx, clearedGroup, 2))
	}), qt.IsNil)
	c.Assert(readTask(), qt.Equals, clearedTask)
	c.Assert(readGroup(), qt.Equals, clearedGroup)
	c.Assert(column[int](c, f.raw(), `SELECT count(*) FROM tasks WHERE resume_note IS NULL AND resume_updated_at IS NULL`),
		qt.DeepEquals, []int{1})

	// A new task can carry a note, as a restored receipt does.
	another, _, err := f.newTask(s, "Another").Park("Start here", f.clock.Now(), owner)
	c.Assert(err, qt.IsNil)
	f.insert(s, another)
	got := view(c, s, func(ctx context.Context, tx application.ReadTx) (domain.Task, error) {
		return tx.Task(ctx, ws, another.ID())
	})
	c.Assert(got, qt.Equals, another)
}

// TestContextRowsKeepTheirRules writes rows past the store with raw SQL:
// the schema refuses an empty or too long note, a note without its time,
// and a context whose kind, ID and resume time are not set together, or
// whose principal is not a member.
func TestContextRowsKeepTheirRules(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	task := f.newTask(s, "Write the report")
	f.insert(s, task)
	group := f.newGroup(s, domain.Group{}, "Work", "V")
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error { return tx.InsertGroup(ctx, group) }), qt.IsNil)
	c.Assert(s.Close(), qt.IsNil)
	ws, owner, id := s.Info().Workspace.String(), s.Info().Owner.String(), task.ID().String()
	const at = "2026-11-26T08:00:00.000000Z"
	long := strings.Repeat("a", domain.MaxResumeNoteLength+1)
	conn := foreignKeys(c, f)
	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{"an empty task note", `UPDATE tasks SET resume_note = '', resume_updated_at = ?`, []any{at}},
		{"a long task note", `UPDATE tasks SET resume_note = ?, resume_updated_at = ?`, []any{long, at}},
		{"a task note without its time", `UPDATE tasks SET resume_note = 'x'`, nil},
		{"a task time without its note", `UPDATE tasks SET resume_updated_at = ?`, []any{at}},
		{"an empty group note", `UPDATE groups SET resume_note = '', resume_updated_at = ?`, []any{at}},
		{"a long group note", `UPDATE groups SET resume_note = ?, resume_updated_at = ?`, []any{long, at}},
		{"a group note without its time", `UPDATE groups SET resume_note = 'x'`, nil},
		{"a context at revision 0", `INSERT INTO current_contexts (workspace_id, principal_id, revision) VALUES (?, ?, 0)`, []any{ws, owner}},
		{
			"a context of a stranger",
			`INSERT INTO current_contexts (workspace_id, principal_id, revision) VALUES (?, 'ffffffff-ffff-4fff-bfff-ffffffffffff', 1)`,
			[]any{ws},
		},
		{
			"a kind of target the store does not know", `INSERT INTO current_contexts VALUES (?, ?, 1, 'organization', ?, ?)`,
			[]any{ws, owner, id, at},
		},
		{"a target ID that is no UUID", `INSERT INTO current_contexts VALUES (?, ?, 1, 'task', 'report', ?)`, []any{ws, owner, at}},
		{"a kind without an ID", `INSERT INTO current_contexts VALUES (?, ?, 1, 'task', NULL, ?)`, []any{ws, owner, at}},
		{"an ID without a kind", `INSERT INTO current_contexts VALUES (?, ?, 1, NULL, ?, ?)`, []any{ws, owner, id, at}},
		{"a target without its time", `INSERT INTO current_contexts VALUES (?, ?, 1, 'task', ?, NULL)`, []any{ws, owner, id}},
		{
			"a time without a target", `INSERT INTO current_contexts (workspace_id, principal_id, revision, resumed_at) VALUES (?, ?, 1, ?)`,
			[]any{ws, owner, at},
		},
	} {
		_, err := conn.ExecContext(bounded(c), tc.query, tc.args...)
		c.Check(err, qt.IsNotNil, qt.Commentf("%s", tc.name))
	}
	_, err := conn.ExecContext(bounded(c), `INSERT INTO current_contexts (workspace_id, principal_id, revision) VALUES (?, ?, 1)`, ws, owner)
	c.Assert(err, qt.IsNil, qt.Commentf("the rules admit a context without a target"))
	_, err = conn.ExecContext(bounded(c), `UPDATE current_contexts SET revision = 2, target_kind = 'task', target_id = ?, resumed_at = ?`,
		id, at)
	c.Assert(err, qt.IsNil, qt.Commentf("the rules admit a context with a target"))
}

// TestActivityListsAppliedChangesInScope plants audit records: the recent
// activity of a task lists the applied records whose first affected entry
// is the task, newest first, up to the limit; that of a group adds its
// subgroups and the tasks placed in either. Unchanged and denied records,
// those of the system, and those of another workspace are left out.
func TestActivityListsAppliedChangesInScope(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws, owner := s.Info().Workspace, s.Info().Owner
	root := f.newGroup(s, domain.Group{}, "Work", "V")
	sub := f.newGroup(s, root, "Reports", "V")
	other := f.newGroup(s, domain.Group{}, "Home", "W")
	inRoot, inSub, inOther, inbox := f.newTask(s, "In root"), f.newTask(s, "In sub"), f.newTask(s, "In other"), f.newTask(s, "In Inbox")
	place := func(t domain.Task, g domain.Group) domain.Task {
		r := t.Record()
		r.GroupID = g.ID()
		out, err := domain.RestoreTask(r)
		c.Assert(err, qt.IsNil)
		return out
	}
	inRoot, inSub, inOther = place(inRoot, root), place(inSub, sub), place(inOther, other)

	base := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	type planted struct {
		name    string
		at      time.Duration
		seq     int64
		outcome application.Outcome
		kind    application.ClientKind
		ws      domain.WorkspaceID
		entry   application.AuditEntry
	}
	taskEntry := func(t domain.Task, after domain.Revision) application.AuditEntry {
		return application.AuditEntry{Kind: application.KindTask, ID: t.ID().String(), Before: after - 1, After: after}
	}
	groupEntry := func(g domain.Group, after domain.Revision) application.AuditEntry {
		return application.AuditEntry{Kind: application.KindGroup, ID: g.ID().String(), Before: after - 1, After: after}
	}
	records := []planted{
		{"root created", 0, 1, application.OutcomeApplied, application.ClientLocal, ws, groupEntry(root, 1)},
		{"sub created", time.Second, 2, application.OutcomeApplied, application.ClientLocal, ws, groupEntry(sub, 1)},
		{"in-root changed", 2 * time.Second, 3, application.OutcomeApplied, application.ClientLocal, ws, taskEntry(inRoot, 2)},
		// Two records at one time are ordered by their sequence.
		{"in-sub changed", 3 * time.Second, 4, application.OutcomeApplied, application.ClientLocal, ws, taskEntry(inSub, 2)},
		{"in-sub changed again", 3 * time.Second, 5, application.OutcomeApplied, application.ClientLocal, ws, taskEntry(inSub, 3)},
		{"in-other changed", 4 * time.Second, 6, application.OutcomeApplied, application.ClientLocal, ws, taskEntry(inOther, 2)},
		{"inbox changed", 4 * time.Second, 7, application.OutcomeApplied, application.ClientLocal, ws, taskEntry(inbox, 2)},
		{"in-root unchanged", 5 * time.Second, 7, application.OutcomeUnchanged, application.ClientLocal, ws, taskEntry(inRoot, 3)},
		{"in-root by the system", 6 * time.Second, 8, application.OutcomeApplied, application.ClientSystem, ws, taskEntry(inRoot, 3)},
		{
			"in-root outside the workspace", 7 * time.Second, 0, application.OutcomeApplied, application.ClientLocal,
			domain.WorkspaceID{},
			taskEntry(inRoot, 3),
		},
	}
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		errs := []error{tx.InsertGroup(ctx, root), tx.InsertGroup(ctx, sub), tx.InsertGroup(ctx, other)}
		for _, t := range []domain.Task{inRoot, inSub, inOther, inbox} {
			errs = append(errs, tx.InsertTask(ctx, t))
		}
		for _, r := range records {
			rec := application.AuditRecord{
				ID: f.auditID(), Workspace: r.ws, CommitSeq: r.seq, CommandType: r.name, Outcome: r.outcome, Actor: owner,
				ClientKind: r.kind, ClientName: "taskline-cli", Key: f.key(),
				Affected: []application.AuditEntry{r.entry}, CreatedAt: base.Add(r.at),
			}
			if r.outcome == application.OutcomeUnchanged {
				rec.Reason = application.ReasonUnchanged
			}
			if r.kind == application.ClientSystem {
				rec.ClientName, rec.Key, rec.Reason = "", domain.IdempotencyKey{}, application.ReasonRetentionExpired
			}
			errs = append(errs, tx.InsertAudit(ctx, rec))
		}
		return errors.Join(errs...)
	}), qt.IsNil)

	activity := func(target domain.ContextTarget, limit int) []string {
		got := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.Activity, error) {
			return tx.Activity(ctx, ws, target, limit)
		})
		var names []string
		for _, a := range got {
			c.Assert(a.ClientKind, qt.Equals, application.ClientLocal)
			c.Assert(a.ClientName, qt.Equals, "taskline-cli")
			names = append(names, a.CommandType)
		}
		return names
	}
	c.Assert(activity(domain.GroupContext(root.ID()), 10), qt.DeepEquals,
		[]string{"in-sub changed again", "in-sub changed", "in-root changed", "sub created", "root created"})
	c.Assert(activity(domain.GroupContext(root.ID()), 2), qt.DeepEquals, []string{"in-sub changed again", "in-sub changed"})
	c.Assert(activity(domain.GroupContext(sub.ID()), 10), qt.DeepEquals,
		[]string{"in-sub changed again", "in-sub changed", "sub created"})
	c.Assert(activity(domain.TaskContext(inRoot.ID()), 10), qt.DeepEquals, []string{"in-root changed"})
	c.Assert(activity(domain.TaskContext(inbox.ID()), 10), qt.DeepEquals, []string{"inbox changed"})

	got := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.Activity, error) {
		return tx.Activity(ctx, ws, domain.TaskContext(inSub.ID()), 1)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.Activity{{
		At: base.Add(3 * time.Second), CommandType: "in-sub changed again", ClientKind: application.ClientLocal,
		ClientName: "taskline-cli", Target: application.Affected{Kind: application.KindTask, ID: inSub.ID().String(), Revision: 3},
	}}, qt.Commentf("an activity names its time, its command, its client and the revision the command left"))

	// The command of an MCP client names the client, so that a card can
	// tell the caller's own commands from those of other clients.
	agent := f.clientID()
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		return tx.InsertAudit(ctx, application.AuditRecord{
			ID: f.auditID(), Workspace: ws, CommitSeq: 9, CommandType: "inbox parked", Outcome: application.OutcomeApplied,
			Actor: owner, ClientKind: application.ClientMCP, Client: agent, ClientName: "codex-personal", Key: f.key(),
			Affected: []application.AuditEntry{taskEntry(inbox, 3)}, CreatedAt: base.Add(8 * time.Second),
		})
	}), qt.IsNil)
	got = view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.Activity, error) {
		return tx.Activity(ctx, ws, domain.TaskContext(inbox.ID()), 1)
	})
	c.Assert(got, qt.CmpEquals(cmpDomain), []application.Activity{{
		At: base.Add(8 * time.Second), CommandType: "inbox parked", ClientKind: application.ClientMCP, Client: agent,
		ClientName: "codex-personal", Target: application.Affected{Kind: application.KindTask, ID: inbox.ID().String(), Revision: 3},
	}})
}

// TestRecentContextsReadsAppliedResumes: the recent contexts are the
// targets of the principal's applied resumes in the workspace, each once
// with the time of its latest resume, the latest first by commit sequence,
// at most the limit. A missing or deleted target, another command, an
// unchanged resume and the resume of another principal are left out.
func TestRecentContextsReadsAppliedResumes(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	ws, owner := s.Info().Workspace, s.Info().Owner
	a, b, gone := f.newTask(s, "A"), f.newTask(s, "B"), f.newTask(s, "Gone")
	g, dropped := f.newGroup(s, domain.Group{}, "Work", "V"), f.newGroup(s, domain.Group{}, "Old", "W")
	const other = "7d3c1f0a-5b2e-4c8d-9a6f-0e1b2c3d4e5f"
	missing, err := domain.ParseTaskID("aaaaaaaa-0000-4000-8000-0000000000c3")
	c.Assert(err, qt.IsNil)
	base := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	type planted struct {
		command string
		seq     int64
		outcome application.Outcome
		actor   string
		kind    string
		id      string
	}
	resume := func(seq int64, kind, id string) planted {
		return planted{application.CommandResumeContext, seq, application.OutcomeApplied, owner.String(), kind, id}
	}
	records := []planted{
		resume(1, application.KindTask, a.ID().String()),
		resume(2, application.KindTask, b.ID().String()),
		resume(3, application.KindGroup, g.ID().String()),
		resume(4, application.KindTask, a.ID().String()),
		resume(5, application.KindTask, gone.ID().String()),
		resume(6, application.KindGroup, dropped.ID().String()),
		resume(7, application.KindTask, missing.String()),
		{application.CommandUpdateTask, 8, application.OutcomeApplied, owner.String(), application.KindTask, gone.ID().String()},
		{application.CommandResumeContext, 8, application.OutcomeUnchanged, owner.String(), application.KindTask, gone.ID().String()},
		{application.CommandResumeContext, 9, application.OutcomeApplied, other, application.KindTask, gone.ID().String()},
	}
	f.exec(`INSERT INTO principals (id, kind, display_name, created_at) VALUES ('` + other +
		`', 'local_owner', 'Other', '2026-11-26T08:00:00.000000Z')`)
	c.Assert(write(c, s, func(ctx context.Context, tx application.Tx) error {
		errs := []error{
			tx.InsertGroup(ctx, g), tx.InsertGroup(ctx, dropped), tx.InsertTask(ctx, a), tx.InsertTask(ctx, b),
			tx.InsertTask(ctx, gone),
		}
		for i, r := range records {
			actor, parseErr := domain.ParsePrincipalID(r.actor)
			errs = append(errs, parseErr)
			rec := application.AuditRecord{
				ID: f.auditID(), Workspace: ws, CommitSeq: r.seq, CommandType: r.command, Outcome: r.outcome, Actor: actor,
				ClientKind: application.ClientLocal, ClientName: "taskline-cli", Key: f.key(),
				Affected:  []application.AuditEntry{{Kind: r.kind, ID: r.id, Before: 1, After: 1}},
				CreatedAt: base.Add(time.Duration(i) * time.Second),
			}
			if r.outcome == application.OutcomeUnchanged {
				rec.Reason = application.ReasonUnchanged
			}
			errs = append(errs, tx.InsertAudit(ctx, rec))
		}
		return errors.Join(errs...)
	}), qt.IsNil)
	f.exec(`UPDATE tasks SET deleted_at = updated_at WHERE id = '` + gone.ID().String() + `'`)
	f.exec(`UPDATE groups SET deleted_at = updated_at WHERE id = '` + dropped.ID().String() + `'`)

	recent := func(limit int) []application.ResumedTarget {
		return view(c, s, func(ctx context.Context, tx application.ReadTx) ([]application.ResumedTarget, error) {
			return tx.RecentContexts(ctx, ws, owner, limit)
		})
	}
	c.Assert(recent(10), qt.CmpEquals(cmpDomain), []application.ResumedTarget{
		{Target: domain.TaskContext(a.ID()), At: base.Add(3 * time.Second)},
		{Target: domain.GroupContext(g.ID()), At: base.Add(2 * time.Second)},
		{Target: domain.TaskContext(b.ID()), At: base.Add(time.Second)},
	})
	c.Assert(recent(2), qt.CmpEquals(cmpDomain), []application.ResumedTarget{
		{Target: domain.TaskContext(a.ID()), At: base.Add(3 * time.Second)},
		{Target: domain.GroupContext(g.ID()), At: base.Add(2 * time.Second)},
	})
}

// TestNextOrderListsTasksAsNext: [application.OrderNext] lists pinned
// tasks first, then by urgency from urgent to low, then by creation time,
// then by ID, one page from the start whatever the cursor.
func TestNextOrderListsTasksAsNext(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	s := f.open()
	base := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	task := func(title string, pinned bool, u domain.Urgency, created time.Duration) domain.Task {
		r := f.newTask(s, title).Record()
		r.Pinned, r.Urgency = pinned, u
		r.CreatedAt, r.UpdatedAt = base.Add(created), base.Add(created)
		out, err := domain.RestoreTask(r)
		c.Assert(err, qt.IsNil)
		return out
	}
	// The IDs grow in the order the fixture makes them, so "urgent b"
	// follows "urgent a" by ID alone.
	tasks := []domain.Task{
		task("low", false, domain.UrgencyLow, 0),
		task("urgent a", false, domain.UrgencyUrgent, 3*time.Second),
		task("urgent b", false, domain.UrgencyUrgent, 3*time.Second),
		task("urgent older", false, domain.UrgencyUrgent, 2*time.Second),
		task("normal", false, domain.UrgencyNormal, time.Second),
		task("high", false, domain.UrgencyHigh, 5*time.Second),
		task("pinned low", true, domain.UrgencyLow, 0),
		task("pinned normal", true, domain.UrgencyNormal, 4*time.Second),
	}
	for _, t := range tasks {
		f.insert(s, t)
	}
	list := func(after application.Cursor, limit int) []string {
		got := view(c, s, func(ctx context.Context, tx application.ReadTx) ([]domain.Task, error) {
			return tx.Tasks(ctx, s.Info().Workspace,
				application.TaskFilter{Visibility: domain.VisibilityWorking, Order: application.OrderNext}, after, limit)
		})
		var titles []string
		for _, t := range got {
			titles = append(titles, t.Record().Title)
		}
		return titles
	}
	c.Assert(list(application.Cursor{}, 10), qt.DeepEquals, []string{
		"pinned normal", "pinned low", "urgent older", "urgent a", "urgent b", "high", "normal", "low",
	})
	c.Assert(list(application.Cursor{}, 3), qt.DeepEquals, []string{"pinned normal", "pinned low", "urgent older"})
	after := application.ListTasks{}.CursorAfter(tasks[7])
	c.Assert(list(after, 2), qt.DeepEquals, []string{"pinned normal", "pinned low"}, qt.Commentf("the order has no pages"))
}

// TestResumeMigrationKeepsTasksAndGroups: migration 0017 adds the resume
// columns empty to the tasks and the groups that exist, which then read
// back without a note, and no current context.
func TestResumeMigrationKeepsTasksAndGroups(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := newFixture(c)
	all := builtIn(c)
	f.base = all[:slicesIndex(c, all, "_resume_notes_and_context.sql")]
	s := f.open()
	ws, owner := s.Info().Workspace, s.Info().Owner
	c.Assert(s.Close(), qt.IsNil)
	// The rows are written with the columns of schema 16.
	const at = "2026-11-26T08:00:00.000000Z"
	task, group := f.taskID(), f.groupID()
	db := f.raw()
	_, err := db.ExecContext(bounded(c), `INSERT INTO groups (id, workspace_id, revision, parent_id, depth, parent_depth, name,
		name_key, sort_key, created_at, created_by, updated_at, updated_by)
		VALUES (?, ?, 1, NULL, 1, NULL, 'Work', 'work', 'V', ?, ?, ?, ?)`,
		group.String(), ws.String(), at, owner.String(), at, owner.String())
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(bounded(c), `INSERT INTO tasks (workspace_id, id, revision, title, status, urgency, created_at,
		created_by, updated_at, updated_by, activation_seq, pinned, deadline_kind, sort_key, organization_assignment, group_id)
		VALUES (?, ?, 1, 'Write the report', 'open', 'normal', ?, ?, ?, ?, 1, 0, 'none', 'V', 'inherited', ?)`,
		ws.String(), task.String(), at, owner.String(), at, owner.String(), group.String())
	c.Assert(err, qt.IsNil)

	f.base = nil
	upgraded := f.open()
	c.Assert(upgraded.Info().SchemaVersion, qt.Equals, newest(c))
	got := view(c, upgraded, func(ctx context.Context, tx application.ReadTx) ([]domain.ResumeNote, error) {
		tk, err := tx.Task(ctx, ws, task)
		if err != nil {
			return nil, err
		}
		g, err := tx.Group(ctx, ws, group)
		return []domain.ResumeNote{tk.Resume(), g.Resume()}, err
	})
	c.Assert(got, qt.DeepEquals, []domain.ResumeNote{{}, {}})
	_, ok := currentContext(c, upgraded)
	c.Assert(ok, qt.IsFalse)
}
