package sqlite_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// window is the retention window of these tests.
const window = time.Hour

// sorted returns the strings in order.
func sorted(s ...string) []string {
	slices.Sort(s)
	return s
}

// transition runs the lifecycle action on the task at rev.
func (e *provenanceEnv) transition(c *qt.C, id domain.TaskID, rev domain.Revision, action domain.Action) domain.Task {
	c.Helper()
	res, err := e.svc.TransitionTask(bounded(c), e.owner, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: id, ExpectedRevision: rev, Transition: domain.Transition{Action: action},
	})
	c.Assert(err, qt.IsNil)
	return res.Task()
}

// addEvidence stores a source origin, unless it is there, and a copied
// edge of the task's details that names it, with plain SQL, as
// acquisition will.
func (e *provenanceEnv) addEvidence(c *qt.C, db *sql.Conn, task domain.TaskID, origin string) {
	c.Helper()
	ws, at := e.ws.String(), "2026-11-26T08:00:00.000000Z"
	_, err := db.ExecContext(bounded(c), `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
		VALUES (?, ?, 'agent_cli', 'cli:work', ?, 'personal') ON CONFLICT DO NOTHING`, ws, origin, at)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(bounded(c), `INSERT INTO provenance_edges (workspace_id, id, task_id, field, relation, source_origin_id,
		actor_id, client_kind, input_revision, output_revision, created_at)
		VALUES (?, ?, ?, 'details', 'copied', ?, ?, 'system', 1, 1, ?)`,
		ws, e.f.taskID().String(), task.String(), origin, e.s.Info().Owner.String(), at)
	c.Assert(err, qt.IsNil)
}

// TestPurgeRemovesADeletedTaskAndWhatRefersToIt runs the purge end to end
// on a real store. A task restored just before its window passed is kept;
// deleted again, it is purged once the window passed, with its field
// overrides, its reminders and their occurrences, provenance edges,
// contact relations and links, the source origins that only its edge, its
// override or its link named and the results of its receipts, while an
// origin that another task's edge or link names stays, and so does the
// contact. No row of a table whose foreign key refers to tasks names it,
// the ledger holds it, another task's reference to it still reads, and a
// read, an edit, a create with a new key, a replay and a plain insert of
// its ID all fail to bring it back.
func TestPurgeRemovesADeletedTaskAndWhatRefersToIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	db := foreignKeys(c, e.f)
	gone, kept := e.f.taskID(), e.f.taskID()
	create := application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: gone, Title: "Gone", Group: e.work}
	_, err := e.svc.CreateTask(bounded(t), e.owner, create)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: kept, Title: "Kept"})
	c.Assert(err, qt.IsNil)
	e.assign(c, gone, 1, domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: e.beta})
	_, err = e.svc.SnoozeTask(bounded(t), e.owner, application.SnoozeTask{
		Workspace: e.ws, Key: e.f.key(), ID: gone, Until: e.f.clock.Now().Add(time.Hour),
	})
	c.Assert(err, qt.IsNil)
	reminders := column[string](c, db, `SELECT id FROM reminders WHERE task_id = ?`, gone.String())
	c.Assert(reminders, qt.HasLen, 1)
	review := setTaskReview(c, e, gone, 0, e.f.clock.Now().Add(time.Hour), true)
	c.Assert(review.Reminder.IsZero(), qt.IsFalse)
	only, shared := e.f.taskID().String(), e.f.taskID().String()
	e.addEvidence(c, db, gone, only)
	e.addEvidence(c, db, gone, shared)
	e.addEvidence(c, db, kept, shared)
	c.Assert(column[int](c, db, `SELECT count(*) FROM field_overrides WHERE task_id = ?`, gone.String()), qt.DeepEquals, []int{1})
	based := e.f.taskID().String()
	_, err = db.ExecContext(bounded(t), `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
		VALUES (?, ?, 'agent_cli', 'cli:work', '2026-11-26T08:00:00.000000Z', 'personal')`, e.ws.String(), based)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(bounded(t), `UPDATE field_overrides SET base_origin_id = ? WHERE task_id = ?`, based, gone.String())
	c.Assert(err, qt.IsNil)
	linked, linkShared := e.f.taskID().String(), e.f.taskID().String()
	for _, origin := range []string{linked, linkShared} {
		_, err = db.ExecContext(bounded(t), `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
			VALUES (?, ?, 'agent_cli', 'cli:notes', '2026-11-26T08:00:00.000000Z', 'personal')`, e.ws.String(), origin)
		c.Assert(err, qt.IsNil)
	}
	originID := func(s string) domain.SourceOriginID {
		c.Helper()
		id, parseErr := domain.ParseSourceOriginID(s)
		c.Assert(parseErr, qt.IsNil)
		return id
	}
	for _, l := range []application.AddTaskLink{
		{Task: gone, Kind: domain.LinkExternalURL, Target: "https://example.test/brief"},
		{Task: gone, Kind: domain.LinkSourceReference, Target: "notes:1", SourceOrigin: originID(linked)},
		{Task: gone, Kind: domain.LinkSourceReference, Target: "notes:2", SourceOrigin: originID(linkShared)},
		{Task: kept, Kind: domain.LinkSourceReference, Target: "notes:2", SourceOrigin: originID(linkShared)},
		{Task: kept, Kind: domain.LinkTaskReference, Target: gone.String()},
	} {
		l.Workspace, l.Key = e.ws, e.f.key()
		_, err = e.svc.AddTaskLink(bounded(t), e.owner, l)
		c.Assert(err, qt.IsNil)
	}
	ada := e.f.contactID()
	_, err = e.svc.CreateContact(bounded(t), e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic",
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AddTaskContact(bounded(t), e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: gone, Contact: ada, Role: domain.RoleRequester,
	})
	c.Assert(err, qt.IsNil)
	before, err := e.svc.GetTask(bounded(t), e.owner, application.GetTask{Workspace: e.ws, ID: gone})
	c.Assert(err, qt.IsNil)

	deleted := e.transition(c, gone, before.Task.Revision(), domain.ActionDelete)
	e.f.clock.advance(window - time.Second)
	restored := e.transition(c, gone, deleted.Revision(), domain.ActionRestore)
	r, err := e.svc.PurgeDeleted(bounded(t), e.owner.Principal, window)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Purged{}, qt.Commentf("restored in time"))
	deleted = e.transition(c, gone, restored.Revision(), domain.ActionDelete)
	e.f.clock.advance(window - time.Second)
	r, err = e.svc.PurgeDeleted(bounded(t), e.owner.Principal, window)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Purged{}, qt.Commentf("the window counts from the last deletion"))
	e.f.clock.advance(time.Second)
	r, err = e.svc.PurgeDeleted(bounded(t), e.owner.Principal, window)
	c.Assert(err, qt.IsNil)
	c.Assert(r, qt.Equals, application.Purged{Tasks: 1, Commits: 1})

	c.Assert(column[string](c, db, `SELECT id FROM tasks`), qt.DeepEquals, []string{kept.String()})
	refs := taskReferences(c, db, e.f)
	c.Assert(refs, qt.DeepEquals,
		[]string{
			"capture_proposals", "field_overrides", "provenance_edges", "reminders", "review_conditions",
			"source_interpretations", "task_contacts", "task_links",
		},
		qt.Commentf("a new reference needs a purge step"))
	c.Assert(column[int](c, db, `SELECT count(*) FROM reminder_occurrences WHERE reminder_id = ?`, reminders[0]), qt.DeepEquals,
		[]int{0}, qt.Commentf("the occurrences go with their reminder"))
	c.Assert(column[int](c, db, `SELECT count(*) FROM reminder_occurrences WHERE reminder_id = ?`, review.Reminder.String()),
		qt.DeepEquals, []int{0})
	c.Assert(column[int](c, db, `SELECT CAST(result IS NULL AS INTEGER) FROM command_receipts WHERE command_type = 'reviews.set'`),
		qt.DeepEquals, []int{1}, qt.Commentf("a stored review result must not outlive the task"))
	originRefs := originReferences(c, db, e.f)
	c.Assert(originRefs, qt.DeepEquals,
		[]string{"field_overrides.base_origin_id", "provenance_edges.source_origin_id", "task_links.source_origin_id"},
		qt.Commentf("a new reference to source origins needs its place in the purge's origin queries"))
	for _, table := range refs {
		c.Assert(column[int](c, db, `SELECT count(*) FROM `+table+` WHERE task_id = ?`, gone.String()), qt.DeepEquals, []int{0},
			qt.Commentf("%s", table))
	}
	c.Assert(column[string](c, db, `SELECT id FROM source_origins ORDER BY id`), qt.DeepEquals, sorted(shared, linkShared))
	c.Assert(column[int](c, db, `SELECT count(*) FROM provenance_edges WHERE task_id = ?`, kept.String()), qt.DeepEquals, []int{2})
	c.Assert(column[string](c, db, `SELECT id FROM contacts`), qt.DeepEquals, []string{ada.String()},
		qt.Commentf("a contact belongs to the workspace and outlives the task"))
	d, err := e.svc.GetTaskDetail(bounded(t), e.owner, application.GetTask{Workspace: e.ws, ID: kept})
	c.Assert(err, qt.IsNil, qt.Commentf("a reference to a purged task still reads"))
	c.Assert(d.Links, qt.HasLen, 2)
	c.Assert(d.Links[1].Record().Target, qt.Equals, gone.String())
	c.Assert(slices.Equal(d.DeletedTargets, []domain.TaskLinkID{d.Links[1].ID()}), qt.IsTrue, qt.Commentf("and reads as a deleted task"))
	pruned := `SELECT ifnull(result, 'pruned') FROM command_receipts
  WHERE EXISTS (SELECT 1 FROM json_each(affected) WHERE json_extract(value, '$.id') = ?)`
	if e.f.pg != nil {
		pruned = `SELECT coalesce(result, 'pruned') FROM command_receipts
 WHERE EXISTS(SELECT 1 FROM json_array_elements(affected::json) x WHERE x->>'id'=?)`
	}
	c.Assert(column[string](c, db, pruned, gone.String()), qt.DeepEquals, slices.Repeat([]string{"pruned"}, 10),
		qt.Commentf("six task commands, three links, one contact"))
	c.Assert(column[int](c, db, `SELECT count(*) FROM command_receipts WHERE result IS NOT NULL`), qt.Not(qt.DeepEquals), []int{0},
		qt.Commentf("the other receipts keep their results"))
	var ledger struct {
		ws, kind, id        string
		rev                 int64
		deletedAt, purgedAt string
	}
	err = db.QueryRowContext(bounded(t), `SELECT workspace_id, entity_kind, id, revision, deleted_at, purged_at FROM deleted_ids`).
		Scan(&ledger.ws, &ledger.kind, &ledger.id, &ledger.rev, &ledger.deletedAt, &ledger.purgedAt)
	c.Assert(err, qt.IsNil)
	c.Assert([]any{ledger.ws, ledger.kind, ledger.id, ledger.rev, ledger.deletedAt < ledger.purgedAt}, qt.DeepEquals,
		[]any{e.ws.String(), "task", gone.String(), int64(deleted.Revision() + 1), true})
	if e.f.pg != nil {
		c.Assert(column[int](c, db, `SELECT count(*) FROM pg_constraint k JOIN pg_namespace n ON k.connamespace=n.oid
 WHERE n.nspname='taskline' AND NOT k.convalidated`), qt.DeepEquals, []int{0})
	} else {
		c.Assert(column[string](c, db, `PRAGMA foreign_key_check`), qt.HasLen, 0)
		c.Assert(column[string](c, db, `PRAGMA integrity_check`), qt.DeepEquals, []string{"ok"})
	}
	feed, err := e.svc.ListChanges(bounded(t), e.owner, application.ListChanges{Workspace: e.ws, Limit: application.MaxPageSize})
	c.Assert(err, qt.IsNil)
	last := feed.Changes[len(feed.Changes)-1]
	c.Assert([]any{last.ID, last.Revision, last.Op}, qt.DeepEquals, []any{gone.String(), deleted.Revision() + 1, application.ChangeChanged})

	_, err = e.svc.GetTask(bounded(t), e.owner, application.GetTask{Workspace: e.ws, ID: gone})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, ".*the task "+gone.String()+" was deleted and purged after its retention window")
	_, err = e.svc.GetTask(bounded(t), e.owner, application.GetTask{Workspace: e.ws, ID: e.f.taskID()})
	c.Assert(err, qt.ErrorMatches, ".*the task .* does not exist", qt.Commentf("an ID never used is not called purged"))
	_, err = e.svc.UpdateTask(bounded(t), e.owner, application.UpdateTask{
		Workspace: e.ws, Key: e.f.key(), ID: gone, ExpectedRevision: deleted.Revision(), Patch: domain.TaskPatch{Title: domain.Set("Back")},
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: gone, Title: "Back"})
	c.Assert(err, qt.ErrorMatches, "id: the task ID belonged to a task that was deleted and purged, and is never used again")
	replay, err := e.svc.CreateTask(bounded(t), e.owner, create)
	c.Assert(err, qt.IsNil)
	c.Assert(replay.Outcome, qt.Equals, application.OutcomeAlreadyApplied)
	c.Assert(replay.Refetch, qt.DeepEquals, []application.Ref{{Kind: "task", ID: gone.String()}})
	// Once the replay horizon removed the create's receipt too, a
	// connector that replays the create is refused by the ledger.
	_, err = db.ExecContext(bounded(t), `DELETE FROM command_receipts WHERE idempotency_key = ?`, create.Key.String())
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CreateTask(bounded(t), e.owner, create)
	c.Assert(err, qt.ErrorMatches, "id: the task ID belonged to a task that was deleted and purged, and is never used again")
	err = e.s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error { return tx.InsertTask(ctx, deleted) })
	c.Assert(err, qt.ErrorIs, application.ErrPurged)
	_, err = db.ExecContext(bounded(t), `INSERT INTO tasks SELECT * FROM tasks WHERE id = ?`, kept.String())
	duplicate := ".*UNIQUE constraint failed.*"
	if e.f.pg != nil {
		duplicate = ".*duplicate key value violates unique constraint.*23505.*"
	}
	c.Assert(err, qt.ErrorMatches, duplicate, qt.Commentf("a taken ID is a duplicate, not a purged one"))
	c.Assert(column[string](c, db, `SELECT id FROM tasks`), qt.DeepEquals, []string{kept.String()})
}

// TestPurgeTasksRefusesATaskThatChanged: the store purges only a task that
// is deleted and still at the revision the purge read; anything else is a
// revision conflict that removes nothing. A plain delete of a task row,
// outside the purge, is refused, whether the task is deleted or not.
func TestPurgeTasksRefusesATaskThatChanged(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	db := foreignKeys(c, e.f)
	id := e.f.taskID()
	res, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Back"})
	c.Assert(err, qt.IsNil)
	live := res.Task()
	e.addEvidence(c, db, id, e.f.taskID().String())
	edges := column[int](c, db, `SELECT count(*) FROM provenance_edges`)
	c.Assert(edges[0] > 1, qt.IsTrue, qt.Commentf("the creation edge and the evidence"))
	deleted := e.transition(c, id, live.Revision(), domain.ActionDelete)
	e.transition(c, id, deleted.Revision(), domain.ActionRestore)
	for _, stale := range []domain.Task{live, deleted} {
		purgeErr := e.s.Update(bounded(t), func(ctx context.Context, tx application.Tx) error {
			return tx.PurgeTasks(ctx, e.ws, []domain.Task{stale}, e.f.clock.Now())
		})
		c.Assert(purgeErr, qt.ErrorIs, application.ErrRevisionConflict)
	}
	c.Assert(column[int](c, db, `SELECT count(*) FROM provenance_edges`), qt.DeepEquals, edges)
	c.Assert(column[int](c, db, `SELECT count(*) FROM deleted_ids`), qt.DeepEquals, []int{0})

	// A plain delete of a live task's provenance is refused too, and
	// allowed once the task is deleted.
	_, err = db.ExecContext(bounded(t), `DELETE FROM provenance_edges`)
	c.Assert(err, qt.ErrorMatches, ".*a provenance edge is removed only with its deleted task.*")
	_, err = db.ExecContext(bounded(t), `DELETE FROM tasks`)
	c.Assert(err, qt.ErrorMatches, ".*a task is removed only by the purge of a deleted task.*")
	e.transition(c, id, deleted.Revision()+1, domain.ActionDelete)
	_, err = db.ExecContext(bounded(t), `DELETE FROM provenance_edges`)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(bounded(t), `DELETE FROM tasks`)
	c.Assert(err, qt.ErrorMatches, ".*a task is removed only by the purge of a deleted task.*",
		qt.Commentf("a deleted task without its ledger row stays"))
}

func taskReferences(c *qt.C, db *sql.Conn, f *fixture) []string {
	c.Helper()
	query := `SELECT DISTINCT m.name FROM sqlite_schema AS m, pragma_foreign_key_list(m.name) AS fk
  WHERE m.type = 'table' AND fk."table" = 'tasks' ORDER BY m.name`
	if f.pg != nil {
		query = `SELECT DISTINCT m.relname::text COLLATE "C" FROM pg_class m JOIN pg_constraint k ON k.conrelid=m.oid
  WHERE k.confrelid='tasks'::regclass AND m.relname<>'search_terms' ORDER BY 1`
	}
	return column[string](c, db, query)
}

func originReferences(c *qt.C, db *sql.Conn, f *fixture) []string {
	c.Helper()
	query := `SELECT DISTINCT m.name || '.' || fk."from"
  FROM sqlite_schema AS m, pragma_foreign_key_list(m.name) AS fk
  WHERE m.type = 'table' AND fk."table" = 'source_origins' AND fk."from" <> 'workspace_id' ORDER BY 1`
	if f.pg != nil {
		query = `SELECT DISTINCT (m.relname||'.'||a.attname) COLLATE "C" FROM pg_class m JOIN pg_constraint k ON k.conrelid=m.oid
  JOIN pg_attribute a ON a.attrelid=m.oid AND a.attnum=ANY(k.conkey)
  WHERE k.confrelid='source_origins'::regclass AND a.attname<>'workspace_id' ORDER BY 1`
	}
	return column[string](c, db, query)
}
