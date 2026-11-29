package application_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"testing"
	"testing/synctest"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) transition(id domain.TaskID, rev domain.Revision, tr domain.Transition) (application.MutationResult, error) {
	return e.svc.TransitionTask(e.c.Context(), e.actor, application.TransitionTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: rev, Transition: tr,
	})
}

// TestTransitionTaskCommands runs each lifecycle command once on a new task
// and checks what the service reports and stores.
func TestTransitionTaskCommands(t *testing.T) {
	t.Parallel()
	tests := []struct {
		tr      domain.Transition
		command string
		status  domain.Status
		vis     domain.Visibility
	}{
		{domain.Transition{Action: domain.ActionComplete}, "tasks.complete", domain.StatusCompleted, domain.VisibilityWorking},
		{domain.Transition{Action: domain.ActionCancel}, "tasks.cancel", domain.StatusCanceled, domain.VisibilityWorking},
		{
			domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting},
			"tasks.set_status", domain.StatusWaiting, domain.VisibilityWorking,
		},
		{domain.Transition{Action: domain.ActionArchive}, "tasks.archive", domain.StatusOpen, domain.VisibilityArchived},
		{domain.Transition{Action: domain.ActionDelete}, "tasks.delete", domain.StatusOpen, domain.VisibilityDeleted},
	}
	for _, tc := range tests {
		t.Run(string(tc.tr.Action), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)

			created := e.create("Changing").Task()
			cmd := application.TransitionTask{Workspace: e.ws, Key: e.key(), ID: created.ID(), ExpectedRevision: 1, Transition: tc.tr}
			res, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
			c.Assert(err, qt.IsNil)
			c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
			c.Assert(res.CommandType, qt.Equals, tc.command)
			c.Assert(res.CommitSeq, qt.Equals, int64(2))
			c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: created.ID().String(), Revision: 2}})
			c.Assert(res.Task().Status(), qt.Equals, tc.status)
			c.Assert(res.Task().Visibility(), qt.Equals, tc.vis)
			c.Assert(res.Task().Record().UpdatedBy, qt.Equals, e.actor.Principal)
			state := e.store.snapshot()
			c.Assert(state.tasks[created.ID()], qt.Equals, res.Task())
			receipt := state.receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: cmd.Key}]
			c.Assert(receipt.CommandType, qt.Equals, tc.command)

			again, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
			c.Assert(err, qt.IsNil, qt.Commentf("a replay is not a revision conflict"))
			c.Assert(again.Replayed, qt.IsTrue)
			c.Assert(again.Task(), qt.Equals, res.Task())

			// The same change at the new revision changes nothing.
			same, err := e.transition(created.ID(), 2, tc.tr)
			c.Assert(err, qt.IsNil)
			c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
			c.Assert(same.Task(), qt.Equals, res.Task())
			c.Assert(same.CommitSeq, qt.Equals, int64(2), qt.Commentf("a no-op does not advance the change sequence"))
		})
	}
}

// TestReopenAndRestoreReactivate walks a task out of the alertable state and
// back: the activation sequence grows with each return and with nothing
// else.
func TestReopenAndRestoreReactivate(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Back again").Task().ID()
	steps := []struct {
		tr         domain.Transition
		status     domain.Status
		activation int64
	}{
		{domain.Transition{Action: domain.ActionCancel}, domain.StatusCanceled, 1},
		{domain.Transition{Action: domain.ActionReopen, Status: domain.StatusInProgress}, domain.StatusInProgress, 2},
		{domain.Transition{Action: domain.ActionDelete}, domain.StatusInProgress, 2},
		{domain.Transition{Action: domain.ActionRestore}, domain.StatusInProgress, 3},
		{domain.Transition{Action: domain.ActionArchive}, domain.StatusInProgress, 3},
		{domain.Transition{Action: domain.ActionUnarchive}, domain.StatusInProgress, 4},
	}
	for i, step := range steps {
		res, err := e.transition(id, domain.Revision(i+1), step.tr)
		c.Assert(err, qt.IsNil, qt.Commentf("step %d", i))
		c.Assert(res.Task().Status(), qt.Equals, step.status, qt.Commentf("step %d", i))
		c.Assert(res.Task().ActivationSeq(), qt.Equals, step.activation, qt.Commentf("step %d", i))
		c.Assert(res.CommandType, qt.Equals, "tasks."+string(step.tr.Action))
	}
}

// TestRefusedTransitionsStoreNothing covers the refusals of the lifecycle:
// each leaves the store as it was, so a retry after a fix can succeed.
func TestRefusedTransitionsStoreNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Refusing").Task().ID()
	_, err := e.transition(id, 1, domain.Transition{Action: domain.ActionComplete})
	c.Assert(err, qt.IsNil)
	before := e.store.snapshot()

	_, err = e.transition(id, 2, domain.Transition{Action: domain.ActionCancel})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition, qt.Commentf("terminal to terminal"))
	_, err = e.transition(id, 2, domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)

	_, err = e.transition(id, 2, domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	before = e.store.snapshot()
	for _, tr := range []domain.Transition{
		{Action: domain.ActionComplete}, {Action: domain.ActionReopen}, {Action: domain.ActionArchive}, {Action: domain.ActionUnarchive},
	} {
		_, err = e.transition(id, 3, tr)
		c.Assert(err, qt.ErrorIs, domain.ErrDeleted, qt.Commentf("%s", tr.Action))
	}
	// The revision comes first: a stale command on a deleted task is a
	// conflict, which tells the caller to read the task again.
	_, err = e.transition(id, 2, domain.Transition{Action: domain.ActionComplete})
	c.Assert(conflictTask(c, err).Deleted(), qt.IsTrue)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
}

func TestTransitionTaskRejects(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("x").Task().ID()
	cancel := domain.Transition{Action: domain.ActionCancel}
	tests := []struct {
		name   string
		cmd    application.TransitionTask
		field  string
		reason string
	}{
		{
			"no workspace",
			application.TransitionTask{Key: e.key(), ID: id, ExpectedRevision: 1, Transition: cancel},
			"workspace_id", domain.ReasonRequired,
		},
		{
			"no key",
			application.TransitionTask{Workspace: e.ws, ID: id, ExpectedRevision: 1, Transition: cancel},
			"idempotency_key", domain.ReasonRequired,
		},
		{
			"no ID",
			application.TransitionTask{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1, Transition: cancel},
			"id", domain.ReasonRequired,
		},
		{
			"no revision",
			application.TransitionTask{Workspace: e.ws, Key: e.key(), ID: id, Transition: cancel},
			"expected_revision", domain.ReasonInvalidValue,
		},
		{
			"no action",
			application.TransitionTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1},
			"action", domain.ReasonInvalidValue,
		},
		{
			"terminal target",
			application.TransitionTask{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1,
				Transition: domain.Transition{Action: domain.ActionReopen, Status: domain.StatusCompleted},
			},
			"status", domain.ReasonInvalidValue,
		},
	}
	for _, tc := range tests {
		_, err := e.svc.TransitionTask(t.Context(), e.actor, tc.cmd)
		assertFieldError(c, err, tc.field, tc.reason)
	}
	c.Assert(e.store.snapshot().receipts, qt.HasLen, 1, qt.Commentf("only the create"))

	_, err := e.transition(e.taskID(), 1, cancel)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// TestTransitionKeysNameOneCommand reuses a key for another action or
// another target: the request hash covers both, so each is refused as a
// different request.
func TestTransitionKeysNameOneCommand(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Keyed").Task().ID()
	key := e.key()
	c.Assert(e.send(key, id, 1, domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting}), qt.IsNil)
	for _, tr := range []domain.Transition{
		{Action: domain.ActionSetStatus, Status: domain.StatusInProgress},
		{Action: domain.ActionReopen, Status: domain.StatusWaiting},
		{Action: domain.ActionCancel},
	} {
		c.Assert(e.send(key, id, 1, tr), qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("%+v", tr))
	}

	// An explicit target is part of the request even when it names the
	// default: the hash covers what the caller sent.
	canceled, err := e.transition(id, 2, domain.Transition{Action: domain.ActionCancel})
	c.Assert(err, qt.IsNil)
	key = e.key()
	rev := canceled.Task().Revision()
	c.Assert(e.send(key, id, rev, domain.Transition{Action: domain.ActionReopen}), qt.IsNil)
	c.Assert(e.send(key, id, rev, domain.Transition{Action: domain.ActionReopen, Status: domain.StatusOpen}),
		qt.ErrorIs, application.ErrIdempotencyConflict)
}

// send runs a transition under a given key and returns only the error.
func (e *env) send(key domain.IdempotencyKey, id domain.TaskID, rev domain.Revision, tr domain.Transition) error {
	e.c.Helper()
	_, err := e.svc.TransitionTask(e.c.Context(), e.actor, application.TransitionTask{
		Workspace: e.ws, Key: key, ID: id, ExpectedRevision: rev, Transition: tr,
	})
	return err
}

// TestCompleteKeepsItsRequestHash pins the request hash of tasks.complete to
// the form it had before the other transitions existed, so a client that
// retries a completion across the upgrade replays it instead of getting
// idempotency_conflict.
func TestCompleteKeepsItsRequestHash(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Pinned hash").Task().ID()
	key := e.key()
	_, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: key, ID: id, ExpectedRevision: 1})
	c.Assert(err, qt.IsNil)
	canonical := `{"command":"tasks.complete","version":1,"workspace_id":"` + e.ws.String() +
		`","args":{"id":"` + id.String() + `","expected_revision":1}}`
	sum := sha256.Sum256([]byte(canonical))
	receipt := e.store.snapshot().receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: key}]
	c.Assert(receipt.RequestHash, qt.Equals, hex.EncodeToString(sum[:]))

	// The same request through TransitionTask is the same command.
	again, err := e.svc.TransitionTask(t.Context(), e.actor, application.TransitionTask{
		Workspace: e.ws, Key: key, ID: id, ExpectedRevision: 1, Transition: domain.Transition{Action: domain.ActionComplete},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
}

// TestOwnerOnlyTransitions checks the MCP surface of docs/api-and-mcp.md:
// an MCP client may cancel, reopen and change the status of a task, and
// may not archive, unarchive, delete or restore one.
func TestOwnerOnlyTransitions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		e := newClientEnv(c)
		_, tok := e.register("codex-personal", 0)
		agent := e.login("codex-personal", tok)

		id := e.create("Shared").Task().ID()
		rev := domain.Revision(1)
		for _, tr := range []domain.Transition{
			{Action: domain.ActionSetStatus, Status: domain.StatusInProgress},
			{Action: domain.ActionCancel},
			{Action: domain.ActionReopen},
			{Action: domain.ActionComplete},
		} {
			res, err := e.svc.TransitionTask(t.Context(), agent, application.TransitionTask{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: rev, Transition: tr,
			})
			c.Assert(err, qt.IsNil, qt.Commentf("%s", tr.Action))
			rev = res.Task().Revision()
		}
		for _, a := range []domain.Action{domain.ActionArchive, domain.ActionUnarchive, domain.ActionDelete, domain.ActionRestore} {
			// The refusal comes before any other check, so an agent
			// learns nothing about the request from it. Only its audit
			// is written, once the writers are done.
			before := e.store.snapshot()
			_, err := e.svc.TransitionTask(t.Context(), agent, application.TransitionTask{Transition: domain.Transition{Action: a}})
			c.Assert(err, qt.ErrorIs, application.ErrForbidden, qt.Commentf("%s", a))
			c.Assert(err, qt.ErrorMatches, "only the owner archives, unarchives, deletes and restores tasks, from the taskline command line")
			synctest.Wait()
			c.Assert(deniedOnce(before, e.store.snapshot(), "tasks."+string(a), application.ReasonOwnerOnly), qt.IsTrue,
				qt.Commentf("%s", a))
		}
		res, err := e.svc.TransitionTask(t.Context(), e.actor, application.TransitionTask{
			Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: rev, Transition: domain.Transition{Action: domain.ActionArchive},
		})
		c.Assert(err, qt.IsNil)
		c.Assert(res.Task().Archived(), qt.IsTrue)
	})
}

// TestListTasksByVisibilityAndStatus lists each view of a mixed set of
// tasks.
func TestListTasksByVisibilityAndStatus(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	ids := map[string]domain.TaskID{}
	for _, name := range []string{"open", "waiting", "completed", "archived", "archived-done", "deleted", "deleted-archived"} {
		ids[name] = e.create(name).Task().ID()
	}
	change := func(name string, trs ...domain.Transition) {
		for i, tr := range trs {
			_, err := e.transition(ids[name], domain.Revision(i+1), tr)
			c.Assert(err, qt.IsNil)
		}
	}
	change("waiting", domain.Transition{Action: domain.ActionSetStatus, Status: domain.StatusWaiting})
	change("completed", domain.Transition{Action: domain.ActionComplete})
	change("archived", domain.Transition{Action: domain.ActionArchive})
	change("archived-done", domain.Transition{Action: domain.ActionComplete}, domain.Transition{Action: domain.ActionArchive})
	change("deleted", domain.Transition{Action: domain.ActionDelete})
	change("deleted-archived", domain.Transition{Action: domain.ActionArchive}, domain.Transition{Action: domain.ActionDelete})

	list := func(q application.ListTasks) []string {
		c.Helper()
		q.Workspace = e.ws
		page, err := e.svc.ListTasks(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		var out []string
		for _, task := range page.Tasks {
			out = append(out, task.Task.Record().Title)
		}
		return out
	}
	c.Assert(list(application.ListTasks{}), qt.DeepEquals, []string{"open", "waiting", "completed"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityWorking}), qt.DeepEquals, []string{"open", "waiting", "completed"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityArchived}), qt.DeepEquals, []string{"archived", "archived-done"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityDeleted}), qt.DeepEquals, []string{"deleted", "deleted-archived"})
	c.Assert(list(application.ListTasks{Statuses: []domain.Status{domain.StatusWaiting, domain.StatusOpen}}), qt.DeepEquals,
		[]string{"open", "waiting"})
	c.Assert(list(application.ListTasks{Visibility: domain.VisibilityArchived, Statuses: []domain.Status{domain.StatusCompleted}}),
		qt.DeepEquals, []string{"archived-done"})
	c.Assert(list(application.ListTasks{Statuses: domain.Statuses()}), qt.DeepEquals, []string{"open", "waiting", "completed"})
	c.Assert(list(application.ListTasks{Statuses: []domain.Status{domain.StatusCanceled}}), qt.IsNil)
}

func TestListTasksRejectsAFilter(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	tests := []struct {
		q     application.ListTasks
		field string
		msg   string
	}{
		{application.ListTasks{Visibility: "trash"}, "scope", "the scope must be working, archived or deleted"},
		{application.ListTasks{Statuses: []domain.Status{"snoozed"}}, "statuses", `unknown status "snoozed"`},
		{
			application.ListTasks{Statuses: []domain.Status{domain.StatusOpen, domain.StatusWaiting, domain.StatusOpen}},
			"statuses", "the status open is listed twice",
		},
		{
			application.ListTasks{Statuses: append(domain.Statuses(), domain.StatusOpen)},
			"statuses", "at most 5 statuses can be listed",
		},
	}
	for _, tc := range tests {
		tc.q.Workspace = e.ws
		_, err := e.svc.ListTasks(t.Context(), e.actor, tc.q)
		assertFieldError(c, err, tc.field, domain.ReasonInvalidValue)
		c.Assert(err, qt.ErrorMatches, tc.field+": "+tc.msg)
	}
}

// TestReceiptResultsKeepTheLifecycle stores an archived and deleted task in
// a receipt and replays it; a result stored before the lifecycle fields
// existed replays with the defaults.
func TestReceiptResultsKeepTheLifecycle(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Stored").Task().ID()
	_, err := e.transition(id, 1, domain.Transition{Action: domain.ActionArchive})
	c.Assert(err, qt.IsNil)
	cmd := application.TransitionTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 2, Transition: domain.Transition{Action: domain.ActionDelete},
	}
	deleted, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Task(), qt.Equals, deleted.Task())
	c.Assert(again.Task().Archived() && again.Task().Deleted(), qt.IsTrue)

	// A result stored by schema 2 has none of the lifecycle members.
	create := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Old receipt"}
	old, err := e.svc.CreateTask(t.Context(), e.actor, create)
	c.Assert(err, qt.IsNil)
	e.store.setResults(func(b []byte) []byte {
		var m map[string]any
		c.Assert(json.Unmarshal(b, &m), qt.IsNil)
		delete(m, "activation_seq")
		out, merr := json.Marshal(m)
		c.Assert(merr, qt.IsNil)
		return out
	})
	replayed, err := e.svc.CreateTask(t.Context(), e.actor, create)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Task(), qt.Equals, old.Task())
	c.Assert(replayed.Task().ActivationSeq(), qt.Equals, int64(1))
	replayed, err = e.svc.TransitionTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Task(), qt.Equals, deleted.Task(), qt.Commentf("the archive and delete times survive; the sequence was 1"))
}

// legacyCanceled is the spelling of the canceled status in receipt results
// that earlier builds stored.
const legacyCanceled = "cancelled" //nolint:misspell // the spelling of results stored by earlier builds

// TestReceiptResultsWithTheOldCanceledSpelling stores a canceled task in a
// receipt with the new spelling, then replays a result stored with the old
// one: the replay returns the canceled task with the current spelling.
func TestReceiptResultsWithTheOldCanceledSpelling(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Canceled").Task().ID()
	cmd := application.TransitionTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Transition: domain.Transition{Action: domain.ActionCancel},
	}
	canceled, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	rewritten := 0
	e.store.setResults(func(b []byte) []byte {
		var m map[string]any
		c.Assert(json.Unmarshal(b, &m), qt.IsNil)
		if m["status"] != string(domain.StatusCanceled) {
			return b
		}
		rewritten++
		m["status"] = legacyCanceled
		out, merr := json.Marshal(m)
		c.Assert(merr, qt.IsNil)
		return out
	})
	c.Assert(rewritten, qt.Equals, 1, qt.Commentf("a new result stores the new spelling"))

	replayed, err := e.svc.TransitionTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Replayed, qt.IsTrue)
	c.Assert(replayed.Task(), qt.Equals, canceled.Task())
	c.Assert(replayed.Task().Status(), qt.Equals, domain.StatusCanceled)
}
