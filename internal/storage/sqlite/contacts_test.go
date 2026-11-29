package sqlite_test

import (
	"slices"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (f *fixture) contactID() domain.ContactID {
	f.c.Helper()
	u, err := f.ids.NewUUID()
	f.c.Assert(err, qt.IsNil)
	id, err := domain.ContactIDFrom(u)
	f.c.Assert(err, qt.IsNil)
	return id
}

// TestContactsAndLinksRoundTrip writes a contact, a task's contacts and
// links through the service and reads them back from the store: methods
// in their order, the rows of a task in theirs, the author of each row,
// and a source reference's origin among the task's evidence.
func TestContactsAndLinksRoundTrip(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(t)
	ada := e.f.contactID()
	_, err := e.svc.CreateContact(ctx, e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic", OrganizationName: "Acme", Note: "Two\nlines",
		Methods: []domain.ContactMethod{
			{Kind: domain.ContactPhone, Value: "+1 (555) 010-0000"}, {Kind: domain.ContactEmail, Value: "ada@example.test"},
		},
	})
	c.Assert(err, qt.IsNil)
	got, err := e.svc.GetContact(ctx, e.owner, e.ws, ada)
	c.Assert(err, qt.IsNil)
	r := got.Record()
	c.Assert([]string{r.DisplayName, r.OrganizationName, r.Note}, qt.DeepEquals, []string{"Ada Synthetic", "Acme", "Two\nlines"})
	c.Assert([]string{r.Methods[0].Value, r.Methods[1].Value}, qt.DeepEquals, []string{"+1 (555) 010-0000", "ada@example.test"})

	_, err = e.svc.UpdateContact(ctx, e.owner, application.UpdateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, ExpectedRevision: 1,
		Patch: domain.ContactPatch{
			Note: domain.Set(""), Methods: domain.Set([]domain.ContactMethod{{Kind: domain.ContactURL, Value: "https://ada.example.test"}}),
		},
	})
	c.Assert(err, qt.IsNil)
	list, err := e.svc.ListContacts(ctx, e.owner, e.ws)
	c.Assert(err, qt.IsNil)
	c.Assert(list, qt.HasLen, 1)
	r = list[0].Record()
	c.Assert(r.Note, qt.Equals, "")
	c.Assert(r.Methods, qt.HasLen, 1)
	c.Assert(column[int64](c, e.f.raw(), `SELECT count(*) FROM contact_methods`), qt.DeepEquals, []int64{1})
	c.Assert(column[string](c, e.f.raw(), `SELECT ifnull(note, 'NULL') FROM contacts`), qt.DeepEquals, []string{"NULL"})

	task := e.f.taskID()
	_, err = e.svc.CreateTask(ctx, e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: task, Title: "Plan"})
	c.Assert(err, qt.IsNil)
	origin := e.f.taskID().String()
	_, err = e.f.raw().ExecContext(ctx, `INSERT INTO source_origins (workspace_id, id, kind, source_ref, captured_at, scope)
		VALUES (?, ?, 'agent_cli', 'cli:notes', '2026-11-26T08:00:00.000000Z', 'personal')`, e.ws.String(), origin)
	c.Assert(err, qt.IsNil)
	originID, err := domain.ParseSourceOriginID(origin)
	c.Assert(err, qt.IsNil)
	zero := 0
	for _, cmd := range []application.AddTaskLink{
		{Kind: domain.LinkExternalURL, Target: "https://example.test/b", Label: "Brief"},
		{Kind: domain.LinkSourceReference, Target: "notes:7", SourceOrigin: originID, Position: &zero},
	} {
		cmd.Workspace, cmd.Key, cmd.Task = e.ws, e.f.key(), task
		_, err = e.svc.AddTaskLink(ctx, e.owner, cmd)
		c.Assert(err, qt.IsNil)
	}
	_, err = e.svc.AddTaskContact(ctx, e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: task, Contact: ada, Role: domain.RoleRequester,
	})
	c.Assert(err, qt.IsNil)

	d, err := e.svc.GetTaskDetail(ctx, e.owner, application.GetTask{Workspace: e.ws, ID: task})
	c.Assert(err, qt.IsNil)
	c.Assert(d.Task.Task.Revision(), qt.Equals, domain.Revision(4))
	c.Assert(d.Links, qt.HasLen, 2)
	first, second := d.Links[0].Record(), d.Links[1].Record()
	c.Assert([]string{first.Target, second.Target, second.Label}, qt.DeepEquals, []string{"notes:7", "https://example.test/b", "Brief"})
	c.Assert(first.SourceOrigin, qt.Equals, originID)
	c.Assert(first.Author, qt.Equals, domain.Author{Principal: e.owner.Principal, Kind: domain.ClientLocal, ClientName: "taskline-cli"})
	c.Assert(d.Contacts, qt.HasLen, 1)
	c.Assert(d.Contacts[0].DisplayName, qt.Equals, "Ada Synthetic")
	c.Assert(d.Contacts[0].Relation.Record().Role, qt.Equals, domain.RoleRequester)
	c.Assert(d.Origins.Origins.Origins(), qt.Contains, domain.PersonalOrigin())
}

// TestDeleteContact deletes a contact through the service: a task that
// relates it, a deleted one included, keeps it; once no task does, the
// contact and its methods leave the store, and a stale revision changes
// nothing.
func TestDeleteContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(t)
	ada := e.f.contactID()
	_, err := e.svc.CreateContact(ctx, e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic",
		Methods: []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "ada@example.test"}, {Kind: domain.ContactPhone, Value: "5550100"}},
	})
	c.Assert(err, qt.IsNil)
	task := e.f.taskID()
	_, err = e.svc.CreateTask(ctx, e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: task, Title: "Plan"})
	c.Assert(err, qt.IsNil)
	for _, role := range []domain.ContactRole{domain.RoleAssignee, domain.RoleRequester} {
		_, err = e.svc.AddTaskContact(ctx, e.owner, application.AddTaskContact{
			Workspace: e.ws, Key: e.f.key(), Task: task, Contact: ada, Role: role,
		})
		c.Assert(err, qt.IsNil)
	}
	_, err = e.svc.TransitionTask(ctx, e.owner, application.TransitionTask{
		Workspace: e.ws, Key: e.f.key(), ID: task, ExpectedRevision: 3, Transition: domain.Transition{Action: domain.ActionDelete},
	})
	c.Assert(err, qt.IsNil)
	del := func(rev domain.Revision) error {
		_, delErr := e.svc.DeleteContact(ctx, e.owner, application.DeleteContact{
			Workspace: e.ws, Key: e.f.key(), ID: ada, ExpectedRevision: rev,
		})
		return delErr
	}
	err = del(1)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(err, qt.ErrorMatches, `.*1 task relates the contact, deleted tasks included.*`)

	_, err = e.f.raw().ExecContext(ctx, `DELETE FROM task_contacts WHERE workspace_id = ?`, e.ws.String())
	c.Assert(err, qt.IsNil)
	c.Assert(del(2), qt.ErrorIs, application.ErrRevisionConflict)
	c.Assert(column[int64](c, e.f.raw(), `SELECT count(*) FROM contact_methods`), qt.DeepEquals, []int64{2},
		qt.Commentf("a refused delete keeps the methods"))
	c.Assert(del(1), qt.IsNil)
	c.Assert(column[int64](c, e.f.raw(), `SELECT count(*) FROM contacts`), qt.DeepEquals, []int64{0})
	c.Assert(column[int64](c, e.f.raw(), `SELECT count(*) FROM contact_methods`), qt.DeepEquals, []int64{0})
	_, err = e.svc.GetContact(ctx, e.owner, e.ws, ada)
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

// TestTaskReferenceToAMissingTaskReads reads a task whose task reference
// names a task the store no longer has, as a purge leaves it: the read
// does not resolve the target, so it returns the link with the ID.
func TestTaskReferenceToAMissingTaskReads(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(t)
	from, to := e.f.taskID(), e.f.taskID()
	for _, id := range []domain.TaskID{from, to} {
		_, err := e.svc.CreateTask(ctx, e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: id, Title: "Plan"})
		c.Assert(err, qt.IsNil)
	}
	_, err := e.svc.AddTaskLink(ctx, e.owner, application.AddTaskLink{
		Workspace: e.ws, Key: e.f.key(), Task: from, Kind: domain.LinkTaskReference, Target: to.String(),
	})
	c.Assert(err, qt.IsNil)
	gone := e.f.taskID().String()
	_, err = e.f.raw().ExecContext(ctx, `UPDATE task_links SET target = ? WHERE workspace_id = ?`, gone, e.ws.String())
	c.Assert(err, qt.IsNil)

	d, err := e.svc.GetTaskDetail(ctx, e.owner, application.GetTask{Workspace: e.ws, ID: from})
	c.Assert(err, qt.IsNil)
	c.Assert(d.Links, qt.HasLen, 1)
	c.Assert(d.Links[0].Record().Target, qt.Equals, gone)
	c.Assert(slices.Equal(d.DeletedTargets, []domain.TaskLinkID{d.Links[0].ID()}), qt.IsTrue,
		qt.Commentf("a target without a row reads as purged"))
}

// TestRawSQLCannotBreakContactsAndLinks writes rows with plain SQL, as
// another tool could, and checks that the schema refuses each row that
// breaks a rule of docs/data-model.md §6 without the core.
func TestRawSQLCannotBreakContactsAndLinks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(t)
	task := e.f.taskID()
	_, err := e.svc.CreateTask(ctx, e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: task, Title: "Plan"})
	c.Assert(err, qt.IsNil)
	ada := e.f.contactID()
	_, err = e.svc.CreateContact(ctx, e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic",
	})
	c.Assert(err, qt.IsNil)
	db := foreignKeys(c, e.f)
	ws, owner, at := e.ws.String(), e.owner.Principal.String(), "2026-11-26T08:00:00.000000Z"
	other := e.f.taskID().String()

	links := `INSERT INTO task_links (workspace_id, id, task_id, kind, target, label, source_origin_id, sort_key, actor_id,
		client_kind, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'local', ?, ?)`
	contacts := `INSERT INTO task_contacts (workspace_id, id, task_id, contact_id, role, sort_key, actor_id, client_kind, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'local', ?)`
	methods := `INSERT INTO contact_methods (workspace_id, id, contact_id, position, kind, value) VALUES (?, ?, ?, ?, ?, ?)`
	long := string(make([]byte, 2049))
	null := any(nil)
	for _, tc := range []struct {
		name  string
		query string
		args  []any
	}{
		{"an unknown link kind", links, []any{ws, e.f.taskID().String(), task.String(), "file", "x", null, null, "V", owner, at, at}},
		{"a source reference without its origin", links, []any{
			ws, e.f.taskID().String(), task.String(), "source_reference", "x", null, null, "V", owner, at, at,
		}},
		{"an origin on an external URL", links, []any{
			ws, e.f.taskID().String(), task.String(), "external_url", "https://x.test", null, e.f.taskID().String(), "V", owner, at, at,
		}},
		{"a target over 2048 bytes", links, []any{
			ws, e.f.taskID().String(), task.String(), "external_url", long, null, null, "V", owner, at, at,
		}},
		{"a bad sort key", links, []any{
			ws, e.f.taskID().String(), task.String(), "external_url", "https://x.test", null, null, "V0", owner, at, at,
		}},
		{"a link of a task the workspace lacks", links, []any{
			ws, e.f.taskID().String(), other, "external_url", "https://x.test", null, null, "V", owner, at, at,
		}},
		{"an unknown role", contacts, []any{ws, e.f.taskID().String(), task.String(), ada.String(), "owner", "V", owner, at}},
		{"a contact the workspace lacks", contacts, []any{ws, e.f.taskID().String(), task.String(), other, "external", "V", owner, at}},
		{"an eleventh method", methods, []any{ws, e.f.taskID().String(), ada.String(), 10, "email", "a@b"}},
		{"an unknown method kind", methods, []any{ws, e.f.taskID().String(), ada.String(), 0, "fax", "1"}},
	} {
		_, execErr := db.ExecContext(ctx, tc.query, tc.args...)
		c.Assert(execErr, qt.Not(qt.IsNil), qt.Commentf("%s", tc.name))
	}

	rel := e.f.taskID().String()
	_, err = db.ExecContext(ctx, contacts, ws, rel, task.String(), ada.String(), "external", "V", owner, at)
	c.Assert(err, qt.IsNil)
	_, err = db.ExecContext(ctx, contacts, ws, e.f.taskID().String(), task.String(), ada.String(), "external", "W", owner, at)
	c.Assert(err, qt.Not(qt.IsNil), qt.Commentf("the same contact in the same role"))
	_, err = db.ExecContext(ctx, `DELETE FROM tasks`)
	c.Assert(err, qt.Not(qt.IsNil), qt.Commentf("a task with contacts stays"))
}

// TestCorruptContactRowsRefuseTheRead plants rows the domain refuses and
// checks that the store reports them as corrupt.
func TestCorruptContactRowsRefuseTheRead(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	ctx := bounded(t)
	ada := e.f.contactID()
	_, err := e.svc.CreateContact(ctx, e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic",
		Methods: []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "ada@example.test"}},
	})
	c.Assert(err, qt.IsNil)
	_, err = e.f.raw().ExecContext(ctx, `UPDATE contact_methods SET value = char(7)`)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.GetContact(ctx, e.owner, e.ws, ada)
	assertCorrupt(c, err)
	_, err = e.svc.ListContacts(ctx, e.owner, e.ws)
	assertCorrupt(c, err)
}
