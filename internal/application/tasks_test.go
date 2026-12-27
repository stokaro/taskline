package application_test

import (
	"encoding/json/v2"
	"errors"
	"strconv"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
	"github.com/stokaro/taskline/internal/platform/tz"
)

const lineage = "store-7e1d"

type env struct {
	c     *qt.C
	store *memStore
	// hub is the publisher of svc.
	hub   *application.Hub
	svc   *application.Service
	ws    domain.WorkspaceID
	actor application.Actor
	seq   *ids.Sequence
	clock *stepClock
}

func newEnv(c *qt.C) *env {
	c.Helper()
	seq := ids.NewSequence(c.Name())
	e := &env{c: c, store: newMemStore(), seq: seq, clock: &stepClock{now: time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)}}
	e.ws = e.workspace()
	e.actor = application.Actor{Principal: e.principal()}
	e.store.addMember(e.ws, e.actor.Principal)
	e.hub = application.NewHub(application.HubConfig{Store: e.store})
	e.svc = application.New(application.Config{
		Store: e.store, Clock: e.clock, IDs: ids.NewSequence("service"), Lineage: lineage, Version: version, BuildID: buildID,
		Zones: tz.Database{}, Publisher: e.hub,
	})
	c.Cleanup(e.svc.Close)
	return e
}

// The build that the services of these tests run as.
const (
	version = "v0.0.0-test"
	buildID = "sha256:synthetic-build"
)

func (e *env) uuid() uuid.UUID {
	e.c.Helper()
	u, err := e.seq.NewUUID()
	e.c.Assert(err, qt.IsNil)
	return u
}

func (e *env) workspace() domain.WorkspaceID {
	e.c.Helper()
	id, err := domain.WorkspaceIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) principal() domain.PrincipalID {
	e.c.Helper()
	id, err := domain.PrincipalIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) taskID() domain.TaskID {
	e.c.Helper()
	id, err := domain.TaskIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) key() domain.IdempotencyKey {
	e.c.Helper()
	k, err := domain.IdempotencyKeyFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return k
}

func (e *env) create(title string) application.MutationResult {
	e.c.Helper()
	res, err := e.svc.CreateTask(e.c.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: title,
	})
	e.c.Assert(err, qt.IsNil)
	return res
}

func TestCreateTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.taskID()
	cmd := application.CreateTask{
		Workspace: e.ws, Key: e.key(), ID: id,
		Title: " Write the synthetic summary ", Excerpt: "Short.", Details: "Long.", Urgency: domain.UrgencyHigh,
	}
	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.Replayed, qt.IsFalse)
	c.Assert(res.CommandType, qt.Equals, "tasks.create")
	c.Assert(res.CommitSeq, qt.Equals, int64(1))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: id.String(), Revision: 1}})
	c.Assert(res.Refetch, qt.IsNil)

	r := res.Task().Record()
	c.Assert(r.ID, qt.Equals, id)
	c.Assert(r.WorkspaceID, qt.Equals, e.ws)
	c.Assert(r.Title, qt.Equals, "Write the synthetic summary")
	c.Assert(r.Excerpt, qt.Equals, "Short.")
	c.Assert(r.Details, qt.Equals, "Long.")
	c.Assert(r.Urgency, qt.Equals, domain.UrgencyHigh)
	c.Assert(r.CreatedBy, qt.Equals, e.actor.Principal)
	c.Assert(r.CreatedAt, qt.Equals, time.Date(2026, 11, 26, 8, 0, 0, int(time.Millisecond), time.UTC))

	state := e.store.snapshot()
	c.Assert(state.tasks, qt.HasLen, 1)
	c.Assert(state.tasks[id], qt.Equals, res.Task())
	c.Assert(state.seq[e.ws], qt.Equals, int64(1))
	receipt := state.receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: cmd.Key}]
	c.Assert(receipt.CommandType, qt.Equals, "tasks.create")
	c.Assert(receipt.WorkspaceID, qt.Equals, e.ws)
	c.Assert(receipt.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(receipt.CommitSeq, qt.Equals, int64(1))
	c.Assert(receipt.RequestHash, qt.Matches, "[0-9a-f]{64}")
	c.Assert(receipt.Result, qt.Not(qt.HasLen), 0)
	c.Assert(receipt.CreatedAt.IsZero(), qt.IsFalse)
}

func TestCreateTaskGeneratesAMissingID(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "Generated"}
	first, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	want, err := ids.NewSequence("service").NewUUID()
	c.Assert(err, qt.IsNil)
	c.Assert(first.Task().ID().UUID(), qt.Equals, want)

	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Task().ID(), qt.Equals, first.Task().ID(), qt.Commentf("a retry without an ID gets the task the first attempt created"))
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 1)
}

type failingIDs struct{ err error }

func (f failingIDs) NewUUID() (uuid.UUID, error) { return uuid.Nil(), f.err }

type fixedIDs struct{ u uuid.UUID }

func (f fixedIDs) NewUUID() (uuid.UUID, error) { return f.u, nil }

func TestCreateTaskReportsIDSourceFailures(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	boom := errors.New("entropy exhausted")
	svc := application.New(application.Config{Store: e.store, Clock: e.clock, IDs: failingIDs{boom}, Lineage: lineage})
	_, err := svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "x"})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(err, qt.ErrorMatches, "generate a task ID: entropy exhausted")

	svc = application.New(application.Config{Store: e.store, Clock: e.clock, IDs: fixedIDs{uuid.NewV7()}, Lineage: lineage})
	_, err = svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "x"})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidID)
	c.Assert(e.store.snapshot().receipts, qt.HasLen, 0)
}

func TestReplayReturnsTheOriginalResult(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Once"}
	first, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	before := e.store.snapshot()

	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	again.Replayed = false
	c.Assert(again, qt.CmpEquals(cmpDomain), first)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("a replay changes nothing"))
}

func TestReplayAfterTheTaskChangedStillReturnsTheOriginal(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Snapshot"}
	first, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: cmd.ID, ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)

	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Task(), qt.Equals, first.Task(), qt.Commentf("the receipt holds the result of the original request"))
	c.Assert(again.Task().Status(), qt.Equals, domain.StatusOpen)
}

func TestIdempotencyConflicts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	key := e.key()
	id := e.taskID()
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: key, ID: id, Title: "A"})
	c.Assert(err, qt.IsNil)
	before := e.store.snapshot()

	changes := map[string]application.CreateTask{
		"title":   {Workspace: e.ws, Key: key, ID: id, Title: "B"},
		"spacing": {Workspace: e.ws, Key: key, ID: id, Title: " A"},
		"excerpt": {Workspace: e.ws, Key: key, ID: id, Title: "A", Excerpt: "x"},
		"details": {Workspace: e.ws, Key: key, ID: id, Title: "A", Details: "x"},
		"urgency": {Workspace: e.ws, Key: key, ID: id, Title: "A", Urgency: domain.UrgencyNormal},
		"no ID":   {Workspace: e.ws, Key: key, Title: "A"},
	}
	for name, cmd := range changes {
		_, err = e.svc.CreateTask(t.Context(), e.actor, cmd)
		c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("%s", name))
	}
	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: key, ID: id, ExpectedRevision: 1})
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("a key cannot be reused for another command"))
	c.Assert(err, qt.ErrorMatches, "the idempotency key was already used for a different request")

	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)
}

func TestReceiptsAreKeyedByActor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	second := application.Actor{Principal: e.principal()}
	e.store.addMember(e.ws, second.Principal)
	key := e.key()
	a, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: key, ID: e.taskID(), Title: "A"})
	c.Assert(err, qt.IsNil)
	b, err := e.svc.CreateTask(t.Context(), second, application.CreateTask{Workspace: e.ws, Key: key, ID: e.taskID(), Title: "B"})
	c.Assert(err, qt.IsNil)
	c.Assert(b.Replayed, qt.IsFalse)
	c.Assert(b.Task().ID(), qt.Not(qt.Equals), a.Task().ID())
}

func TestFailedCommandsStoreNoReceipt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "  "}
	_, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.store.snapshot().receipts, qt.HasLen, 0)

	cmd.Title = "Fixed"
	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil, qt.Commentf("the same key works once the input is fixed"))
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
}

// A failed append can leave entries beyond the end of a shared log.
// Neither a subsequent transaction nor an old snapshot may see them.
func TestStoreRollbackPreservesEarlierRecords(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("First")
	e.create("Second")
	e.create("Third")
	before := e.store.snapshot()
	failed := errors.New("write failed")
	e.store.fail = failed
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
		Workspace: e.ws, Key: e.key(), Title: "Rolled back",
	})
	c.Assert(err, qt.ErrorIs, failed)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before)

	last := e.create("Committed").Task()
	after := e.store.snapshot()
	c.Assert(after.changes, qt.HasLen, len(before.changes)+1)
	c.Assert(after.changes[len(before.changes)].ID, qt.Equals, last.ID().String())
	c.Assert(after.audits, qt.HasLen, len(before.audits)+1)
	before.changes[0].ID = "edited snapshot"
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), after)
}

func TestStoreFailureReturnsNoResult(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	boom := errors.New("disk full")
	e.store.fail = boom
	res, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "x"})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(res, qt.CmpEquals(cmpDomain), application.MutationResult{})
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 0)

	e.store.fail = boom
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(page.Tasks, qt.IsNil)

	e.store.fail = boom
	ws, err := e.svc.Workspaces(t.Context(), e.actor)
	c.Assert(err, qt.ErrorIs, boom)
	c.Assert(ws, qt.IsNil)
}

func TestCreateTaskRejects(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	taken := e.create("Taken").Task().ID()
	tests := []struct {
		name   string
		cmd    application.CreateTask
		field  string
		reason string
	}{
		{"no workspace", application.CreateTask{Key: e.key(), Title: "x"}, "workspace_id", domain.ReasonRequired},
		{"no key", application.CreateTask{Workspace: e.ws, Title: "x"}, "idempotency_key", domain.ReasonRequired},
		{"bad title", application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "a\nb"}, "title", domain.ReasonInvalidText},
		{"taken ID", application.CreateTask{Workspace: e.ws, Key: e.key(), ID: taken, Title: "x"}, "id", domain.ReasonDuplicate},
	}
	for _, tc := range tests {
		_, err := e.svc.CreateTask(t.Context(), e.actor, tc.cmd)
		assertFieldError(c, err, tc.field, tc.reason)
	}
}

func TestNonMembersSeeNothing(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	task := e.create("Private").Task()
	stranger := application.Actor{Principal: e.principal()}
	unknown := e.workspace()

	_, err := e.svc.CreateTask(t.Context(), stranger, application.CreateTask{Workspace: e.ws, Key: e.key(), Title: "x"})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: unknown, Key: e.key(), Title: "x"})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(err, qt.ErrorMatches, "the workspace does not exist")
	_, err = e.svc.CompleteTask(t.Context(), stranger, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: task.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	_, err = e.svc.ListTasks(t.Context(), stranger, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	ws, err := e.svc.Workspaces(t.Context(), stranger)
	c.Assert(err, qt.IsNil)
	c.Assert(ws, qt.HasLen, 0)
	c.Assert(e.store.snapshot().receipts, qt.HasLen, 1)
}

func TestWorkspaces(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	ws, err := e.svc.Workspaces(t.Context(), e.actor)
	c.Assert(err, qt.IsNil)
	c.Assert(ws, qt.CmpEquals(cmpDomain), []domain.WorkspaceID{e.ws})
}

func TestCompleteTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	created := e.create("Finish me").Task()
	key := e.key()
	cmd := application.CompleteTask{Workspace: e.ws, Key: key, ID: created.ID(), ExpectedRevision: 1}
	res, err := e.svc.CompleteTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "tasks.complete")
	c.Assert(res.CommitSeq, qt.Equals, int64(2))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: created.ID().String(), Revision: 2}})
	c.Assert(res.Task().Status(), qt.Equals, domain.StatusCompleted)
	c.Assert(res.Task().Revision(), qt.Equals, domain.Revision(2))
	c.Assert(res.Task().Record().CompletedAt.After(created.Record().CreatedAt), qt.IsTrue)
	c.Assert(e.store.snapshot().tasks[created.ID()], qt.Equals, res.Task())

	again, err := e.svc.CompleteTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil, qt.Commentf("a replay of the completion is not a revision conflict"))
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.Equals, res.Task())
}

func TestCompleteTaskTwiceIsUnchanged(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Done").Task().ID()
	first, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1,
	})
	c.Assert(err, qt.IsNil)

	key := e.key()
	second, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: key, ID: id, ExpectedRevision: 2})
	c.Assert(err, qt.IsNil)
	c.Assert(second.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(second.Task(), qt.Equals, first.Task())
	c.Assert(second.CommitSeq, qt.Equals, first.CommitSeq, qt.Commentf("a no-op does not advance the change sequence"))
	c.Assert(second.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: id.String(), Revision: 2}})

	replayed, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: key, ID: id, ExpectedRevision: 2})
	c.Assert(err, qt.IsNil)
	c.Assert(replayed.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(replayed.Replayed, qt.IsTrue)
}

func TestCompleteTaskAtAStaleRevision(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Contended").Task().ID()
	done, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1})
	c.Assert(err, qt.IsNil)
	before := e.store.snapshot()

	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	var rc *application.RevisionConflictError
	c.Assert(errors.As(err, &rc), qt.IsTrue)
	c.Assert(rc.Expected, qt.Equals, domain.Revision(1))
	c.Assert(conflictTask(c, err), qt.Equals, done.Task(), qt.Commentf("the conflict carries the current state"))
	c.Assert(err, qt.ErrorMatches, "expected revision 1, but the task is at revision 2")
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("a conflict stores no receipt"))

	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 7})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict, qt.Commentf("a revision from the future conflicts too"))
}

func TestCompleteTaskRejects(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("x").Task().ID()
	tests := []struct {
		name   string
		cmd    application.CompleteTask
		field  string
		reason string
	}{
		{"no workspace", application.CompleteTask{Key: e.key(), ID: id, ExpectedRevision: 1}, "workspace_id", domain.ReasonRequired},
		{"no key", application.CompleteTask{Workspace: e.ws, ID: id, ExpectedRevision: 1}, "idempotency_key", domain.ReasonRequired},
		{"no ID", application.CompleteTask{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1}, "id", domain.ReasonRequired},
		{"no revision", application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: id}, "expected_revision", domain.ReasonInvalidValue},
		{
			"negative revision",
			application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: -1},
			"expected_revision", domain.ReasonInvalidValue,
		},
	}
	for _, tc := range tests {
		_, err := e.svc.CompleteTask(t.Context(), e.actor, tc.cmd)
		assertFieldError(c, err, tc.field, tc.reason)
	}

	_, err := e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{
		Workspace: e.ws, Key: e.key(), ID: e.taskID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestCompleteACanceledTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	r := e.create("Dropped").Task().Record()
	r.Status = domain.StatusCanceled
	r.CanceledAt = r.UpdatedAt
	dropped, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	e.store.put(dropped)

	_, err = e.svc.CompleteTask(t.Context(), e.actor, application.CompleteTask{Workspace: e.ws, Key: e.key(), ID: r.ID, ExpectedRevision: 1})
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	c.Assert(e.store.snapshot().receipts, qt.HasLen, 1)
}

func TestPrunedReplayIsAlreadyApplied(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Bulky"}
	first, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	e.store.prune()

	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Outcome, qt.Equals, application.OutcomeAlreadyApplied)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.CommandType, qt.Equals, first.CommandType)
	c.Assert(again.Affected, qt.DeepEquals, first.Affected)
	c.Assert(again.CommitSeq, qt.Equals, first.CommitSeq)
	c.Assert(again.Task(), qt.Equals, domain.Task{})
	c.Assert(again.Refetch, qt.DeepEquals, []application.Ref{{Kind: "task", ID: cmd.ID.String()}})
	c.Assert(e.store.snapshot().tasks, qt.HasLen, 1, qt.Commentf("a pruned replay never executes again"))

	cmd.Title = "Different"
	_, err = e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("pruning keeps the request hash"))
}

// TestCorruptReceiptResult tampers with stored results so that each check
// of the decoder trips, including the identifier and title validators. The
// replay must report corruption and nothing that looks like invalid input.
func TestCorruptReceiptResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(c *qt.C, result []byte) []byte
		msg    string
	}{{
		name:   "not a task document",
		change: func(*qt.C, []byte) []byte { return []byte(`{"unknown":1}`) },
		msg:    `decode the receipt result: .*unknown.*`,
	}, {
		name:   "malformed ID",
		change: func(c *qt.C, b []byte) []byte { return replaceField(c, b, "id", "not an id") },
		msg:    `decode the receipt result: id: the identifier is not a lowercase canonical UUID`,
	}, {
		name:   "malformed workspace",
		change: func(c *qt.C, b []byte) []byte { return replaceField(c, b, "workspace_id", "") },
		msg:    `decode the receipt result: workspace_id: .*`,
	}, {
		name:   "malformed creator",
		change: func(c *qt.C, b []byte) []byte { return replaceField(c, b, "created_by", "x") },
		msg:    `decode the receipt result: created_by: .*`,
	}, {
		name:   "malformed updater",
		change: func(c *qt.C, b []byte) []byte { return replaceField(c, b, "updated_by", "x") },
		msg:    `decode the receipt result: updated_by: .*`,
	}, {
		name:   "empty title",
		change: func(c *qt.C, b []byte) []byte { return replaceField(c, b, "title", "") },
		msg:    `decode the receipt result: restore task [-0-9a-f]+: title: the title is empty`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			e := newEnv(c)

			cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "x"}
			_, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
			c.Assert(err, qt.IsNil)
			e.store.setResults(func(b []byte) []byte { return tc.change(c, b) })
			_, err = e.svc.CreateTask(t.Context(), e.actor, cmd)
			c.Assert(err, qt.ErrorMatches, tc.msg)
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
			c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrInvalidID)
			_, isField := errors.AsType[*domain.FieldError](err)
			c.Assert(isField, qt.IsFalse)
		})
	}
}

// replaceField sets one string member of a JSON object.
func replaceField(c *qt.C, doc []byte, name, value string) []byte {
	c.Helper()
	var m map[string]any
	c.Assert(json.Unmarshal(doc, &m), qt.IsNil)
	_, ok := m[name]
	c.Assert(ok, qt.IsTrue, qt.Commentf("the stored result has no %q", name))
	m[name] = value
	out, err := json.Marshal(m)
	c.Assert(err, qt.IsNil)
	return out
}

func TestListTasksPages(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	var want []domain.TaskID
	for i := range 7 {
		want = append(want, e.create("Task "+strconv.Itoa(i)).Task().ID())
	}
	other := e.workspace()
	e.store.addMember(other, e.actor.Principal)
	_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{Workspace: other, Key: e.key(), Title: "Elsewhere"})
	c.Assert(err, qt.IsNil)

	var got []domain.TaskID
	q := application.ListTasks{Workspace: e.ws, Limit: 3}
	pages := 0
	for {
		page, err := e.svc.ListTasks(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		pages++
		// 7 tasks at 3 per page make 3 pages, so a cursor that does not
		// advance fails here instead of paging forever.
		c.Assert(pages <= 3, qt.IsTrue, qt.Commentf("page %d", pages))
		for _, task := range page.Tasks {
			got = append(got, task.Task.ID())
		}
		if !page.More {
			c.Assert(len(page.Tasks) <= 3, qt.IsTrue)
			break
		}
		c.Assert(page.Tasks, qt.HasLen, 3)
		q.After = q.CursorAfter(page.Tasks[len(page.Tasks)-1].Task)
	}
	c.Assert(pages, qt.Equals, 3)
	c.Assert(got, qt.CmpEquals(cmpDomain), want)
}

func TestListTasksExactPage(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	for range 2 {
		e.create("x")
	}
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Limit: 2})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 2)
	c.Assert(page.More, qt.IsFalse, qt.Commentf("a full last page does not claim more"))

	page, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, 2, qt.Commentf("limit zero uses the default page size"))
}

func TestListTasksDefaultAndMaximumLimits(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	for range application.DefaultPageSize + 1 {
		e.create("x")
	}
	page, err := e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, application.DefaultPageSize)
	c.Assert(page.More, qt.IsTrue)

	page, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Limit: application.MaxPageSize})
	c.Assert(err, qt.IsNil)
	c.Assert(page.Tasks, qt.HasLen, application.DefaultPageSize+1)
	c.Assert(page.More, qt.IsFalse)

	page, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Limit: 1})
	c.Assert(err, qt.IsNil, qt.Commentf("the smallest page is one task"))
	c.Assert(page.Tasks, qt.HasLen, 1)
	c.Assert(page.More, qt.IsTrue)

	for _, limit := range []int{-1, application.MaxPageSize + 1} {
		_, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{Workspace: e.ws, Limit: limit})
		assertFieldError(c, err, "limit", domain.ReasonInvalidValue)
	}
	_, err = e.svc.ListTasks(t.Context(), e.actor, application.ListTasks{})
	assertFieldError(c, err, "workspace_id", domain.ReasonRequired)
}

func assertFieldError(c *qt.C, err error, field, reason string) {
	c.Helper()
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	var fe *domain.FieldError
	c.Assert(errors.As(err, &fe), qt.IsTrue)
	c.Assert(fe.Field, qt.Equals, field)
	c.Assert(fe.Reason, qt.Equals, reason)
}

// TestCheckReceipt checks stored receipts the way a store does after a
// migration: a kept result must decode to a valid task, and a pruned one
// has nothing to check.
func TestCheckReceipt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	e.create("Checked")
	var stored application.Receipt
	for _, r := range e.store.snapshot().receipts {
		stored = r
	}
	c.Assert(stored.Result, qt.Not(qt.HasLen), 0)
	c.Assert(application.CheckReceipt(stored), qt.IsNil)

	pruned := stored
	pruned.Result = nil
	c.Assert(application.CheckReceipt(pruned), qt.IsNil)

	broken := stored
	broken.Result = []byte(`{"id": "not a task ID"}`)
	err := application.CheckReceipt(broken)
	c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
	c.Assert(err, qt.ErrorMatches, `decode the receipt result: id: .*`)
}

// TestListTasksRefusesACursorOfAnotherList continues lists with cursors
// that other lists issued: another scope or another status filter is
// refused, while the same list with its statuses in another order or with
// its default scope spelled out goes on.
func TestListTasksRefusesACursorOfAnotherList(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	for range 3 {
		e.create("x")
	}
	first := func(q application.ListTasks) application.Cursor {
		c.Helper()
		q.Workspace, q.Limit = e.ws, 1
		page, err := e.svc.ListTasks(t.Context(), e.actor, q)
		c.Assert(err, qt.IsNil)
		c.Assert(page.More, qt.IsTrue)
		return q.CursorAfter(page.Tasks[0].Task)
	}
	next := func(q application.ListTasks, after application.Cursor) error {
		c.Helper()
		q.Workspace, q.After = e.ws, after
		_, err := e.svc.ListTasks(t.Context(), e.actor, q)
		return err
	}
	working := first(application.ListTasks{})
	open := []domain.Status{domain.StatusOpen}
	assertFieldError(c, next(application.ListTasks{Visibility: domain.VisibilityArchived}, working), "cursor", domain.ReasonInvalidValue)
	assertFieldError(c, next(application.ListTasks{Statuses: open}, working), "cursor", domain.ReasonInvalidValue)
	c.Assert(next(application.ListTasks{Visibility: domain.VisibilityWorking}, working), qt.IsNil)

	filtered := first(application.ListTasks{Statuses: []domain.Status{domain.StatusOpen, domain.StatusWaiting}})
	c.Assert(next(application.ListTasks{Statuses: []domain.Status{domain.StatusWaiting, domain.StatusOpen}}, filtered), qt.IsNil)
	assertFieldError(c, next(application.ListTasks{Statuses: open}, filtered), "cursor", domain.ReasonInvalidValue)
	assertFieldError(c, next(application.ListTasks{}, filtered), "cursor", domain.ReasonInvalidValue)
}

// conflictTask returns the current task that the revision conflict err
// carries.
func conflictTask(c *qt.C, err error) domain.Task {
	c.Helper()
	rc, ok := errors.AsType[*application.RevisionConflictError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	e, ok := rc.Current.(application.TaskEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the conflict carries %T", rc.Current))
	return e.Task
}
