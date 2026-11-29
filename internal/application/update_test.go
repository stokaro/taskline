package application_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) update(
	key domain.IdempotencyKey, id domain.TaskID, rev domain.Revision, p domain.TaskPatch,
) (application.MutationResult, error) {
	return e.svc.UpdateTask(e.c.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: key, ID: id, ExpectedRevision: rev, Patch: p,
	})
}

// TestUpdateTask edits a task once and checks what the service reports
// and stores: the result, the change record, and an audit record that
// names the changed fields without their values.
func TestUpdateTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Before").Task().ID()
	key := e.key()
	p := domain.TaskPatch{
		Title: domain.Set(" After "), Excerpt: domain.Set("Secret excerpt."), Urgency: domain.Set(domain.UrgencyUrgent),
		Pinned: domain.Set(true), Details: domain.Clear[string](),
	}
	res, err := e.update(key, id, 1, p)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "tasks.update")
	c.Assert(res.CommitSeq, qt.Equals, int64(2))
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: id.String(), Revision: 2}})
	r := res.Task().Record()
	c.Assert(r.Title, qt.Equals, "After")
	c.Assert(r.Excerpt, qt.Equals, "Secret excerpt.")
	c.Assert(r.Urgency, qt.Equals, domain.UrgencyUrgent)
	c.Assert(r.Pinned, qt.IsTrue)
	c.Assert(r.UpdatedBy, qt.Equals, e.actor.Principal)

	state := e.store.snapshot()
	c.Assert(state.tasks[id], qt.Equals, res.Task())
	c.Assert(state.changes[len(state.changes)-1].Seq, qt.Equals, int64(2))
	audit := state.audits[len(state.audits)-1]
	c.Assert(audit.CommandType, qt.Equals, "tasks.update")
	c.Assert(audit.Affected, qt.DeepEquals, []application.AuditEntry{{
		Kind: "task", ID: id.String(), Before: 1, After: 2, Fields: []string{"title", "excerpt", "urgency", "pinned"},
	}})

	again, err := e.update(key, id, 1, p)
	c.Assert(err, qt.IsNil, qt.Commentf("a replay is not a revision conflict"))
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.Equals, res.Task())

	same, err := e.update(e.key(), id, 2, domain.TaskPatch{Title: domain.Set("After"), Pinned: domain.Set(true)})
	c.Assert(err, qt.IsNil)
	c.Assert(same.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(same.Task(), qt.Equals, res.Task())
	c.Assert(same.CommitSeq, qt.Equals, int64(2), qt.Commentf("an edit that changes nothing advances no sequence"))
	last := e.store.snapshot().audits
	c.Assert(last[len(last)-1].Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(last[len(last)-1].Affected[0].Fields, qt.IsNil)
}

func TestUpdateTaskRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Kept").Task().ID()
	before := e.store.snapshot()
	pin := domain.TaskPatch{Pinned: domain.Set(true)}
	tests := []struct {
		name   string
		cmd    application.UpdateTask
		field  string
		reason string
	}{
		{"no workspace", application.UpdateTask{Key: e.key(), ID: id, ExpectedRevision: 1, Patch: pin}, "workspace_id", domain.ReasonRequired},
		{"no key", application.UpdateTask{Workspace: e.ws, ID: id, ExpectedRevision: 1, Patch: pin}, "idempotency_key", domain.ReasonRequired},
		{"no ID", application.UpdateTask{Workspace: e.ws, Key: e.key(), ExpectedRevision: 1, Patch: pin}, "id", domain.ReasonRequired},
		{
			"no revision",
			application.UpdateTask{Workspace: e.ws, Key: e.key(), ID: id, Patch: pin},
			"expected_revision", domain.ReasonInvalidValue,
		},
		{
			"cleared title",
			application.UpdateTask{
				Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Patch: domain.TaskPatch{Title: domain.Clear[string]()},
			},
			"title", domain.ReasonRequired,
		},
	}
	for _, tc := range tests {
		_, err := e.svc.UpdateTask(t.Context(), e.actor, tc.cmd)
		assertFieldError(c, err, tc.field, tc.reason)
	}
	// A request that names no task reports the invalid members of its
	// patch with it, so a client learns all of them at once.
	_, err := e.svc.UpdateTask(t.Context(), e.actor, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: id, Patch: domain.TaskPatch{
			Title: domain.Clear[string](), Urgency: domain.Set(domain.Urgency("soon")),
			Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Mars/Base"}),
		},
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(invalidFields(err), qt.DeepEquals, []string{"expected_revision", "title", "urgency", "deadline.time_zone"})
	_, err = e.update(e.key(), id, 2, pin)
	c.Assert(conflictTask(c, err).Revision(), qt.Equals, domain.Revision(1))
	_, err = e.update(e.key(), e.taskID(), 1, pin)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	c.Assert(e.store.snapshot(), qt.CmpEquals(cmpState...), before, qt.Commentf("a refused edit stores nothing"))

	_, err = e.transition(id, 1, domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	_, err = e.update(e.key(), id, 2, pin)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	_, err = e.update(e.key(), id, 2, domain.TaskPatch{Title: domain.Clear[string]()})
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted, qt.Commentf("an invalid field does not hide the deletion"))
}

// invalidFields returns the fields of every field error in the tree of err,
// in order.
func invalidFields(err error) []string {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var out []string
		for _, e := range joined.Unwrap() {
			out = append(out, invalidFields(e)...)
		}
		return out
	}
	if fe, ok := errors.AsType[*domain.FieldError](err); ok {
		return []string{fe.Field}
	}
	return nil
}

// TestUpdateKeysNameOnePatch reuses a key for other patches: a member left
// out, one that clears and one that sets name different requests, even
// where they would leave the task the same.
func TestUpdateKeysNameOnePatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Keyed").Task().ID()
	key := e.key()
	_, err := e.update(key, id, 1, domain.TaskPatch{Excerpt: domain.Clear[string]()})
	c.Assert(err, qt.IsNil)
	for _, p := range []domain.TaskPatch{
		{},
		{Excerpt: domain.Set("")},
		{Details: domain.Clear[string]()},
		{Excerpt: domain.Clear[string](), Pinned: domain.Set(false)},
	} {
		_, conflict := e.update(key, id, 1, p)
		c.Assert(conflict, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("%+v", p))
	}
	_, err = e.update(key, id, 2, domain.TaskPatch{Excerpt: domain.Clear[string]()})
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict, qt.Commentf("the revision is part of the request"))
}

// TestUpdateRequestHash pins the canonical form a patch hashes in: the
// members it keeps are left out, a cleared one is null.
func TestUpdateRequestHash(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	id := e.create("Hashed").Task().ID()
	key := e.key()
	_, err := e.update(key, id, 1, domain.TaskPatch{
		Title: domain.Set("New"), Details: domain.Clear[string](), Urgency: domain.Set(domain.UrgencyLow), Pinned: domain.Set(false),
	})
	c.Assert(err, qt.IsNil)
	canonical := `{"command":"tasks.update","version":1,"workspace_id":"` + e.ws.String() +
		`","args":{"id":"` + id.String() + `","expected_revision":1,"title":"New","details":null,"urgency":"low","pinned":false}}`
	sum := sha256.Sum256([]byte(canonical))
	receipt := e.store.snapshot().receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: key}]
	c.Assert(receipt.RequestHash, qt.Equals, hex.EncodeToString(sum[:]))
}

// TestCreateKeepsItsRequestHash pins the request hash of a tasks.create
// that uses no member added after schema 4, so a client that retries a
// create across the upgrade replays it instead of getting
// idempotency_conflict; a pinned create hashes the new member.
func TestCreateKeepsItsRequestHash(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	for _, pinned := range []bool{false, true} {
		id, key := e.taskID(), e.key()
		_, err := e.svc.CreateTask(t.Context(), e.actor, application.CreateTask{
			Workspace: e.ws, Key: key, ID: id, Title: "Pinned hash", Urgency: domain.UrgencyHigh, Pinned: pinned,
		})
		c.Assert(err, qt.IsNil)
		args := `{"id":"` + id.String() + `","title":"Pinned hash","excerpt":"","details":"","urgency":"high"`
		if pinned {
			args += `,"pinned":true`
		}
		canonical := `{"command":"tasks.create","version":1,"workspace_id":"` + e.ws.String() + `","args":` + args + `}}`
		sum := sha256.Sum256([]byte(canonical))
		receipt := e.store.snapshot().receipts[application.ReceiptKey{Lineage: lineage, Actor: e.actor.Principal, Key: key}]
		c.Assert(receipt.RequestHash, qt.Equals, hex.EncodeToString(sum[:]), qt.Commentf("pinned %v", pinned))
	}
}

// TestCreateTaskPinned creates a pinned task; its stored result replays
// with the pin.
func TestCreateTaskPinned(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	cmd := application.CreateTask{Workspace: e.ws, Key: e.key(), ID: e.taskID(), Title: "Pinned", Pinned: true}
	res, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Pinned(), qt.IsTrue)
	again, err := e.svc.CreateTask(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task(), qt.Equals, res.Task())
}

// TestAnMCPClientEditsTasks: editing, pinning included, is part of the
// write scope (docs/api-and-mcp.md); a client with read scope only is
// refused.
func TestAnMCPClientEditsTasks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	_, tok := e.register("codex-personal", 0)
	agent := e.login("codex-personal", tok)

	id := e.create("Shared").Task().ID()
	res, err := e.svc.UpdateTask(t.Context(), agent, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 1, Patch: domain.TaskPatch{Pinned: domain.Set(true)},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Task().Pinned(), qt.IsTrue)

	_, readTok := e.register("reader", domain.ScopeRead)
	reader := e.login("reader", readTok)
	_, err = e.svc.UpdateTask(t.Context(), reader, application.UpdateTask{
		Workspace: e.ws, Key: e.key(), ID: id, ExpectedRevision: 2, Patch: domain.TaskPatch{Pinned: domain.Set(false)},
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
}
