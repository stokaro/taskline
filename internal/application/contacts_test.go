package application_test

import (
	"errors"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// relate relates the contact to the task in the role and returns the
// relation's ID.
func (e *env) relate(task domain.TaskID, contact domain.ContactID, role domain.ContactRole) domain.TaskContactID {
	e.c.Helper()
	id := e.relationID()
	_, err := e.svc.AddTaskContact(e.c.Context(), e.actor, application.AddTaskContact{
		Workspace: e.ws, Key: e.key(), Task: task, ID: id, Contact: contact, Role: role,
	})
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) deleteContact(id domain.ContactID, rev domain.Revision, key domain.IdempotencyKey) (application.MutationResult, error) {
	return e.svc.DeleteContact(e.c.Context(), e.actor, application.DeleteContact{
		Workspace: e.ws, Key: key, ID: id, ExpectedRevision: rev,
	})
}

// resultContact returns the contact a result carries, and fails without
// one.
func resultContact(c *qt.C, res application.MutationResult) domain.Contact {
	c.Helper()
	ce, ok := res.Entity.(application.ContactEntity)
	c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return ce.Contact
}

// fieldError returns the field error err carries, and fails without one.
func fieldError(c *qt.C, err error) *domain.FieldError {
	c.Helper()
	fe, ok := errors.AsType[*domain.FieldError](err)
	c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
	return fe
}

// TestDeleteContact deletes a contact once no task relates it: the refusal
// names how many tasks do, counting a task with the contact in two roles
// once; the delete leaves the contact one revision on in the result, the
// audit record and the change feed, and a read of it then fails.
func TestDeleteContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	ada := e.createContact("Ada Synthetic", domain.ContactMethod{Kind: domain.ContactEmail, Value: "ada@example.test"})
	plan, call := e.create("Plan").Task(), e.create("Call").Task()
	first := e.relate(plan.ID(), ada.ID(), domain.RoleAssignee)
	second := e.relate(plan.ID(), ada.ID(), domain.RoleRequester)
	third := e.relate(call.ID(), ada.ID(), domain.RoleExternal)

	_, err := e.deleteContact(ada.ID(), 1, e.key())
	fe := fieldError(c, err)
	c.Assert(fe.Reason, qt.Equals, domain.ReasonInUse)
	c.Assert(fe.Field, qt.Equals, "id")
	c.Assert(fe.Message, qt.Equals, "2 tasks relate the contact, deleted tasks included; remove it from them first")

	for _, r := range []struct {
		task domain.TaskID
		id   domain.TaskContactID
	}{{plan.ID(), first}, {plan.ID(), second}} {
		_, err = e.svc.RemoveTaskContact(t.Context(), e.actor, application.RemoveTaskContact{
			Workspace: e.ws, Key: e.key(), Task: r.task, ID: r.id,
		})
		c.Assert(err, qt.IsNil)
	}
	_, err = e.deleteContact(ada.ID(), 1, e.key())
	c.Assert(fieldError(c, err).Message, qt.Equals, "1 task relates the contact, deleted tasks included; remove it from them first")
	_, err = e.svc.RemoveTaskContact(t.Context(), e.actor, application.RemoveTaskContact{
		Workspace: e.ws, Key: e.key(), Task: call.ID(), ID: third,
	})
	c.Assert(err, qt.IsNil)

	_, err = e.deleteContact(ada.ID(), 2, e.key())
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)
	seen := len(e.store.snapshot().changes)
	key := e.key()
	res, err := e.deleteContact(ada.ID(), 1, key)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "contact", ID: ada.ID().String(), Revision: 2}})
	gone := resultContact(c, res)
	c.Assert(gone.Revision(), qt.Equals, domain.Revision(2))
	c.Assert(gone.DisplayName(), qt.Equals, "Ada Synthetic")
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{{
		Kind: "contact", ID: ada.ID().String(), Before: 1, After: 2,
	}})
	changes := e.changesSince(seen)
	c.Assert(changes, qt.HasLen, 1)
	c.Assert([]any{changes[0].Kind, changes[0].ID, changes[0].Revision}, qt.DeepEquals,
		[]any{"contact", ada.ID().String(), domain.Revision(2)})

	_, err = e.svc.GetContact(t.Context(), e.actor, e.ws, ada.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
	list, err := e.svc.ListContacts(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 0)

	again, err := e.deleteContact(ada.ID(), 1, key)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue, qt.Commentf("a repeat with the key replays the receipt"))
	c.Assert(resultContact(c, again).Revision(), qt.Equals, domain.Revision(2))
	_, err = e.deleteContact(ada.ID(), 1, e.key())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)

	_, err = e.deleteContact(domain.ContactID{}, 1, e.key())
	c.Assert(fieldError(c, err).Field, qt.Equals, "id")

	_, err = e.deleteContact(ada.ID(), 0, e.key())
	c.Assert(fieldError(c, err).Field, qt.Equals, "expected_revision")
}

// TestDeleteContactIsTheOwners refuses a delete through an MCP client: a
// delete cannot be undone.
func TestDeleteContactIsTheOwners(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newClientEnv(c)
	bob := e.createContact("Bob Synthetic")
	_, tok := e.register("codex-personal", 0)
	_, err := e.svc.DeleteContact(t.Context(), e.login("codex-personal", tok), application.DeleteContact{
		Workspace: e.ws, Key: e.key(), ID: bob.ID(), ExpectedRevision: 1,
	})
	c.Assert(err, qt.ErrorIs, application.ErrForbidden)
	c.Assert(err, qt.ErrorMatches, "only the owner deletes contacts, from the taskline command line")
	_, err = e.svc.GetContact(t.Context(), e.actor, e.ws, bob.ID())
	c.Assert(err, qt.IsNil)
}

// TestDeleteContactRefusesWhileADeletedTaskRelatesIt keeps a contact that
// a deleted task relates: the task can be restored with its contacts.
func TestDeleteContactRefusesWhileADeletedTaskRelatesIt(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	ada := e.createContact("Ada Synthetic")
	task := e.create("Plan").Task()
	e.relate(task.ID(), ada.ID(), domain.RoleAssignee)
	_, err := e.transition(task.ID(), 2, domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	_, err = e.deleteContact(ada.ID(), 1, e.key())
	c.Assert(fieldError(c, err).Reason, qt.Equals, domain.ReasonInUse)
}

// TestContactsStopAtTheCap fills a workspace with contacts: the one after
// the cap is refused, and deleting one makes room for another.
func TestContactsStopAtTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	var last domain.Contact
	for i := range domain.MaxContacts {
		last = e.createContact("Person " + strconv.Itoa(i))
	}
	create := func() error {
		_, err := e.svc.CreateContact(t.Context(), e.actor, application.CreateContact{
			Workspace: e.ws, Key: e.key(), ID: e.contactID(), DisplayName: "One more",
		})
		return err
	}
	err := create()
	fe := fieldError(c, err)
	c.Assert(fe.Reason, qt.Equals, domain.ReasonTooMany)
	c.Assert(fe.Message, qt.Equals, "the workspace has 500 contacts, the most it can hold")

	_, err = e.deleteContact(last.ID(), 1, e.key())
	c.Assert(err, qt.IsNil)
	c.Assert(create(), qt.IsNil, qt.Commentf("a delete frees a place"))
	c.Assert(fieldError(c, create()).Reason, qt.Equals, domain.ReasonTooMany)
}

// TestTaskContactsStopAtTheCap relates the most contacts a task holds:
// the next relation is refused, and removing one makes room.
func TestTaskContactsStopAtTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	var last domain.TaskContactID
	for i := range domain.MaxTaskContacts {
		last = e.relate(task.ID(), e.createContact("Person "+strconv.Itoa(i)).ID(), domain.RoleCollaborator)
	}
	extra := e.createContact("One more")
	add := func() error {
		_, err := e.svc.AddTaskContact(t.Context(), e.actor, application.AddTaskContact{
			Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: e.relationID(), Contact: extra.ID(), Role: domain.RoleExternal,
		})
		return err
	}
	fe := fieldError(c, add())
	c.Assert(fe.Reason, qt.Equals, domain.ReasonTooMany)
	c.Assert(fe.Field, qt.Equals, "task_id")
	c.Assert(e.detail(task.ID()).Contacts, qt.HasLen, domain.MaxTaskContacts)

	_, err := e.svc.RemoveTaskContact(t.Context(), e.actor, application.RemoveTaskContact{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: last,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(add(), qt.IsNil, qt.Commentf("a removal frees a place"))
}

// TestEditKeepsTheIDsOfMethodsSentAgain sends a contact's methods without
// their IDs, as `taskline contact edit --email` does: the same methods
// change nothing, and a list with a new method keeps the IDs of the
// methods the contact had.
func TestEditKeepsTheIDsOfMethodsSentAgain(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	email := domain.ContactMethod{Kind: domain.ContactEmail, Value: "ada@example.test"}
	ada := e.createContact("Ada Synthetic", email)
	had := ada.Record().Methods[0].ID
	edit := func(rev domain.Revision, methods ...domain.ContactMethod) application.MutationResult {
		c.Helper()
		res, err := e.svc.UpdateContact(t.Context(), e.actor, application.UpdateContact{
			Workspace: e.ws, Key: e.key(), ID: ada.ID(), ExpectedRevision: rev,
			Patch: domain.ContactPatch{Methods: domain.Set(methods)},
		})
		c.Assert(err, qt.IsNil)
		return res
	}

	res := edit(1, domain.ContactMethod{Kind: domain.ContactEmail, Value: " ada@example.test "})
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)
	c.Assert(resultContact(c, res).Revision(), qt.Equals, domain.Revision(1))

	phone := domain.ContactMethod{Kind: domain.ContactPhone, Value: "+1 555 0100"}
	res = edit(1, phone, email)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	methods := resultContact(c, res).Record().Methods
	c.Assert(methods, qt.HasLen, 2)
	c.Assert(methods[1].ID, qt.Equals, had, qt.Commentf("the email keeps its ID in its new place"))
	c.Assert(methods[0].ID, qt.Not(qt.Equals), had)

	res = edit(2, domain.ContactMethod{ID: had, Kind: domain.ContactEmail, Value: "ada@example.test"}, email)
	got := resultContact(c, res).Record().Methods
	c.Assert(got[0].ID, qt.Equals, had, qt.Commentf("an ID the edit names stays with its method"))
	c.Assert(got[1].ID, qt.Not(qt.Equals), had, qt.Commentf("a second copy of the method gets an ID of its own"))

	res = edit(3, email, email)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged,
		qt.Commentf("two copies of a method sent again keep their IDs in order"))
}
