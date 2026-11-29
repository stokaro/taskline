package local_test

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/go-extras/errx"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Synthetic contact, contact method, link, relation and source origin
// identifiers.
const (
	contactA  = "eeeeeeee-0000-4000-8000-000000000001"
	methodA   = "eeeeeeee-0000-4000-8000-000000000002"
	linkA     = "eeeeeeee-0000-4000-8000-000000000003"
	relationA = "eeeeeeee-0000-4000-8000-000000000004"
	originA   = "eeeeeeee-0000-4000-8000-000000000005"
)

// fakeContacts records the command or query each contacts method, and
// each method on a task's contacts and links, passes on, and answers with
// res and err, or with the contacts.
type fakeContacts struct {
	mu       sync.Mutex
	got      any
	res      application.MutationResult
	err      error
	contacts []domain.Contact
}

func (f *fakeContacts) answer(cmd any) (application.MutationResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = cmd
	return f.res, f.err
}

func (f *fakeContacts) command() any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got
}

func (f *fakeContacts) CreateContact(
	_ context.Context, _ application.Actor, cmd application.CreateContact,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) UpdateContact(
	_ context.Context, _ application.Actor, cmd application.UpdateContact,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) DeleteContact(
	_ context.Context, _ application.Actor, cmd application.DeleteContact,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) ListContacts(_ context.Context, _ application.Actor, ws domain.WorkspaceID) ([]domain.Contact, error) {
	_, err := f.answer(ws)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.contacts, err
}

// contactQuery is what contacts.get passes on.
type contactQuery struct {
	ws domain.WorkspaceID
	id domain.ContactID
}

func (f *fakeContacts) GetContact(
	_ context.Context, _ application.Actor, ws domain.WorkspaceID, id domain.ContactID,
) (domain.Contact, error) {
	_, err := f.answer(contactQuery{ws, id})
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.contacts {
		if f.contacts[i].ID() == id {
			return f.contacts[i], err
		}
	}
	return domain.Contact{}, errx.ClassifyNew("the contact does not exist", application.ErrNotFound)
}

func (f *fakeContacts) AddTaskLink(
	_ context.Context, _ application.Actor, cmd application.AddTaskLink,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) UpdateTaskLink(
	_ context.Context, _ application.Actor, cmd application.UpdateTaskLink,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) RemoveTaskLink(
	_ context.Context, _ application.Actor, cmd application.RemoveTaskLink,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) AddTaskContact(
	_ context.Context, _ application.Actor, cmd application.AddTaskContact,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

func (f *fakeContacts) RemoveTaskContact(
	_ context.Context, _ application.Actor, cmd application.RemoveTaskContact,
) (application.MutationResult, error) {
	return f.answer(cmd)
}

// contactsPeer returns a connected peer of a server whose contact service
// is f.
func contactsPeer(c *qt.C, f *fakeContacts) *peer {
	c.Helper()
	fake := newFake(c)
	fake.ContactService = f
	p := connect(c, newServer(c, fake))
	p.hello()
	return p
}

// newContact is the contact Ada Lovelace of Acme with one email.
func newContact(c *qt.C) domain.Contact {
	c.Helper()
	contact, err := domain.CreateContact(domain.NewContact{
		ID: mustParse(c, contactA, domain.ParseContactID), WorkspaceID: mustParse(c, wsID, domain.ParseWorkspaceID),
		DisplayName: "Ada Lovelace", OrganizationName: "Acme", Note: "Prefers mornings.",
		Methods: []domain.ContactMethod{{
			ID: mustParse(c, methodA, domain.ParseContactMethodID), Kind: domain.ContactEmail, Value: "ada@example.com",
		}},
		At: at, By: owner(c).Principal,
	})
	c.Assert(err, qt.IsNil)
	return contact
}

// cmpContacts compares the commands of contacts and of a task's contacts
// and links, whose domain values keep their fields unexported.
var cmpContacts = qt.CmpEquals(
	cmpopts.EquateComparable(domain.WorkspaceID{}, domain.IdempotencyKey{}, domain.TaskID{}, domain.ContactID{},
		domain.ContactMethodID{}, domain.TaskLinkID{}, domain.TaskContactID{}, domain.SourceOriginID{}, domain.Patch[string]{}),
	cmp.AllowUnexported(domain.Patch[[]domain.ContactMethod]{}),
)

// TestContactMethodsPassTheirCommands sends each contacts mutation and
// each method on a task's contacts and links with members absent, null
// and set, and checks the command each becomes: an absent method ID stays
// zero for the command layer to fill, an absent position puts a link or
// a contact last, and a null label removes a link's label.
func TestContactMethodsPassTheirCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	ws, key := mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, keyA, domain.ParseIdempotencyKey)
	contact, method := mustParse(c, contactA, domain.ParseContactID), mustParse(c, methodA, domain.ParseContactMethodID)
	taskID := mustParse(c, taskA, domain.ParseTaskID)
	link, relation := mustParse(c, linkA, domain.ParseTaskLinkID), mustParse(c, relationA, domain.ParseTaskContactID)
	origin := mustParse(c, originA, domain.ParseSourceOriginID)
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	edit := base + `,"id":"` + contactA + `","expected_revision":2`
	onTask := base + `,"task_id":"` + taskA + `"`
	tests := []struct {
		name   string
		method string
		params string
		want   any
	}{
		{
			"contact with a server ID", ipc.MethodContactsCreate, `{` + base + `,"display_name":"Ada Lovelace"}`,
			application.CreateContact{Workspace: ws, Key: key, DisplayName: "Ada Lovelace"},
		},
		{
			"contact with every member", ipc.MethodContactsCreate,
			`{` + base + `,"id":"` + contactA + `","display_name":"Ada","organization_name":"Acme","note":"Mornings",` +
				`"methods":[{"kind":"email","value":"ada@example.com"},{"id":"` + methodA + `","kind":"phone","value":"+1 555 0100"}]}`,
			application.CreateContact{
				Workspace: ws, Key: key, ID: contact, DisplayName: "Ada", OrganizationName: "Acme", Note: "Mornings",
				Methods: []domain.ContactMethod{
					{Kind: domain.ContactEmail, Value: "ada@example.com"},
					{ID: method, Kind: domain.ContactPhone, Value: "+1 555 0100"},
				},
			},
		},
		{
			"contact update of nothing", ipc.MethodContactsUpdate, `{` + edit + `}`,
			application.UpdateContact{Workspace: ws, Key: key, ID: contact, ExpectedRevision: 2},
		},
		{
			// The command layer refuses a cleared display name with its field.
			"contact update clearing", ipc.MethodContactsUpdate,
			`{` + edit + `,"display_name":null,"organization_name":null,"note":null,"methods":null}`,
			application.UpdateContact{
				Workspace: ws, Key: key, ID: contact, ExpectedRevision: 2,
				Patch: domain.ContactPatch{
					DisplayName: domain.Clear[string](), OrganizationName: domain.Clear[string](), Note: domain.Clear[string](),
					Methods: domain.Clear[[]domain.ContactMethod](),
				},
			},
		},
		{
			"contact update replacing the methods", ipc.MethodContactsUpdate,
			`{` + edit + `,"display_name":"Ada King","methods":[{"id":"` + methodA + `","kind":"url","value":"https://example.com"}]}`,
			application.UpdateContact{
				Workspace: ws, Key: key, ID: contact, ExpectedRevision: 2,
				Patch: domain.ContactPatch{
					DisplayName: domain.Set("Ada King"),
					Methods:     domain.Set([]domain.ContactMethod{{ID: method, Kind: domain.ContactURL, Value: "https://example.com"}}),
				},
			},
		},
		{
			"contact deleted", ipc.MethodContactsDelete, `{` + edit + `}`,
			application.DeleteContact{Workspace: ws, Key: key, ID: contact, ExpectedRevision: 2},
		},
		{
			"link placed last", ipc.MethodTasksAddLink, `{` + onTask + `,"kind":"external_url","target":"https://example.com"}`,
			application.AddTaskLink{Workspace: ws, Key: key, Task: taskID, Kind: domain.LinkExternalURL, Target: "https://example.com"},
		},
		{
			"source reference placed first", ipc.MethodTasksAddLink,
			`{` + onTask + `,"expected_revision":4,"id":"` + linkA + `","kind":"source_reference","target":"mail:42",` +
				`"label":"Thread","source_origin_id":"` + originA + `","position":0}`,
			application.AddTaskLink{
				Workspace: ws, Key: key, Task: taskID, ExpectedRevision: 4, ID: link, Kind: domain.LinkSourceReference,
				Target: "mail:42", Label: "Thread", SourceOrigin: origin, Position: new(0),
			},
		},
		{
			"link relabeled", ipc.MethodTasksUpdateLink, `{` + onTask + `,"id":"` + linkA + `","label":"Form"}`,
			application.UpdateTaskLink{Workspace: ws, Key: key, Task: taskID, ID: link, Label: domain.Set("Form")},
		},
		{
			"link label removed and moved", ipc.MethodTasksUpdateLink,
			`{` + onTask + `,"expected_revision":4,"id":"` + linkA + `","label":null,"position":2}`,
			application.UpdateTaskLink{
				Workspace: ws, Key: key, Task: taskID, ExpectedRevision: 4, ID: link, Label: domain.Clear[string](), Position: new(2),
			},
		},
		{
			"link removed", ipc.MethodTasksRemoveLink, `{` + onTask + `,"expected_revision":4,"id":"` + linkA + `"}`,
			application.RemoveTaskLink{Workspace: ws, Key: key, Task: taskID, ExpectedRevision: 4, ID: link},
		},
		{
			"contact related last", ipc.MethodTasksAddContact, `{` + onTask + `,"contact_id":"` + contactA + `","role":"requester"}`,
			application.AddTaskContact{Workspace: ws, Key: key, Task: taskID, Contact: contact, Role: domain.RoleRequester},
		},
		{
			"contact related first with a client ID", ipc.MethodTasksAddContact,
			`{` + onTask + `,"expected_revision":4,"id":"` + relationA + `","contact_id":"` + contactA + `","role":"assignee","position":0}`,
			application.AddTaskContact{
				Workspace: ws, Key: key, Task: taskID, ExpectedRevision: 4, ID: relation, Contact: contact, Role: domain.RoleAssignee,
				Position: new(0),
			},
		},
		{
			"contact unrelated", ipc.MethodTasksRemoveContact, `{` + onTask + `,"id":"` + relationA + `"}`,
			application.RemoveTaskContact{Workspace: ws, Key: key, Task: taskID, ID: relation},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			var entity application.Entity = application.TaskEntity{Task: task(c, 1, "")}
			if strings.HasPrefix(tc.method, "contacts.") {
				entity = application.ContactEntity{Contact: newContact(c)}
			}
			f := &fakeContacts{res: application.MutationResult{
				Outcome: application.OutcomeApplied, CommandType: tc.method, CommitSeq: 7, Entity: entity,
			}}
			p := contactsPeer(c, f)
			res := result[ipc.MutationResult](c, p.call(1, tc.method, jsontext.Value(tc.params)))
			c.Assert(f.command(), cmpContacts, tc.want)
			if strings.HasPrefix(tc.method, "contacts.") {
				c.Assert(res.Contact, qt.DeepEquals, &ipc.Contact{
					ID: contactA, WorkspaceID: wsID, Revision: 1, DisplayName: "Ada Lovelace", OrganizationName: "Acme",
					Note: "Prefers mornings.", Methods: []ipc.ContactMethod{{ID: methodA, Kind: "email", Value: "ada@example.com"}},
					CreatedAt: at, CreatedBy: ownerID, UpdatedAt: at, UpdatedBy: ownerID,
				})
				c.Check(res.Task, qt.IsNil)
				return
			}
			c.Assert(res.Task, qt.IsNotNil, qt.Commentf("a command on a task's relations leaves the task"))
			c.Check(res.Contact, qt.IsNil)
		})
	}
}

// TestContactReads lists the contacts as summaries and reads one in full.
func TestContactReads(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := &fakeContacts{contacts: []domain.Contact{newContact(c)}}
	p := contactsPeer(c, f)

	list := result[ipc.ListContactsResult](c, p.call(1, ipc.MethodContactsList, map[string]any{"workspace_id": wsID}))
	c.Assert(list, qt.DeepEquals, ipc.ListContactsResult{
		Contacts: []ipc.ContactSummary{{ID: contactA, Revision: 1, DisplayName: "Ada Lovelace"}},
	})
	c.Assert(f.command(), qt.Equals, mustParse(c, wsID, domain.ParseWorkspaceID))

	got := result[ipc.Contact](c, p.call(2, ipc.MethodContactsGet, map[string]any{"workspace_id": wsID, "id": contactA}))
	c.Assert(got, qt.DeepEquals, ipc.ContactOf(newContact(c)))
	c.Assert(got.Methods, qt.HasLen, 1)
	c.Assert(f.command(), qt.Equals, contactQuery{mustParse(c, wsID, domain.ParseWorkspaceID), mustParse(c, contactA, domain.ParseContactID)})

	r := p.call(3, ipc.MethodContactsGet, map[string]any{"workspace_id": wsID, "id": methodA})
	c.Assert(code(c, r), qt.Equals, ipc.CodeNotFound)

	// An empty list is an empty array, never null.
	f.mu.Lock()
	f.contacts = nil
	f.mu.Unlock()
	r = p.call(4, ipc.MethodContactsList, map[string]any{"workspace_id": wsID})
	c.Assert(r.Error, qt.IsNil)
	c.Assert(string(r.Result), qt.Equals, `{"contacts":[]}`)
}

// TestContactConflictCarriesTheContact: a revision conflict over a
// contact carries the stored contact, and no task.
func TestContactConflictCarriesTheContact(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := &fakeContacts{err: &application.RevisionConflictError{Expected: 1, Current: application.ContactEntity{Contact: newContact(c)}}}
	p := contactsPeer(c, f)
	r := p.call(1, ipc.MethodContactsUpdate, map[string]any{
		"workspace_id": wsID, "idempotency_key": keyA, "id": contactA, "expected_revision": 1, "note": "Evenings",
	})
	c.Assert(code(c, r), qt.Equals, ipc.CodeRevisionConflict)
	c.Assert(r.Error.Data.CurrentContact, qt.IsNotNil)
	c.Assert(*r.Error.Data.CurrentContact, qt.DeepEquals, ipc.ContactOf(newContact(c)))
	c.Assert(r.Error.Data.Current, qt.IsNil)
}

// TestContactMethodsReportEveryInvalidMember: a request whose identifiers
// do not parse never reaches the command layer, so the transport reports
// each of them, a method's ID by its index. A member a version does not
// define is refused at any depth.
func TestContactMethodsReportEveryInvalidMember(t *testing.T) {
	t.Parallel()
	base := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `"`
	tests := []struct {
		name   string
		method string
		params string
		want   [][2]string
	}{
		{
			"create", ipc.MethodContactsCreate,
			`{"workspace_id":"bogus","idempotency_key":"` + keyA + `","id":"bogus","display_name":"Ada",` +
				`"methods":[{"kind":"email","value":"a@example.com"},{"id":"bogus","kind":"email","value":"b@example.com"}]}`,
			[][2]string{{"workspace_id", "invalid_id"}, {"id", "invalid_id"}, {"methods[1].id", "invalid_id"}},
		},
		{
			"update", ipc.MethodContactsUpdate,
			`{` + base + `,"id":"","expected_revision":1,"methods":[{"id":"bogus","kind":"url","value":"https://example.com"}]}`,
			[][2]string{{"id", "required"}, {"methods[0].id", "invalid_id"}},
		},
		{"list", ipc.MethodContactsList, `{}`, [][2]string{{"workspace_id", "required"}}},
		{"get", ipc.MethodContactsGet, `{"workspace_id":"` + wsID + `","id":"bogus"}`, [][2]string{{"id", "invalid_id"}}},
		{
			"add link", ipc.MethodTasksAddLink,
			`{` + base + `,"task_id":"","id":"bogus","kind":"source_reference","target":"mail:1","source_origin_id":"bogus"}`,
			[][2]string{{"task_id", "required"}, {"id", "invalid_id"}, {"source_origin_id", "invalid_id"}},
		},
		{
			"update link", ipc.MethodTasksUpdateLink, `{` + base + `,"task_id":"` + taskA + `","label":"x"}`,
			[][2]string{{"id", "required"}},
		},
		{
			"remove link", ipc.MethodTasksRemoveLink, `{` + base + `,"task_id":"bogus"}`,
			[][2]string{{"task_id", "invalid_id"}, {"id", "required"}},
		},
		{
			"add contact", ipc.MethodTasksAddContact,
			`{` + base + `,"task_id":"` + taskA + `","id":"bogus","contact_id":"","role":"requester"}`,
			[][2]string{{"id", "invalid_id"}, {"contact_id", "required"}},
		},
		{
			"remove contact", ipc.MethodTasksRemoveContact,
			`{"workspace_id":"` + wsID + `","idempotency_key":"bogus","task_id":"` + taskA + `","id":"bogus"}`,
			[][2]string{{"idempotency_key", "invalid_id"}, {"id", "invalid_id"}},
		},
		{
			"delete contact", ipc.MethodContactsDelete, `{` + base + `,"id":"bogus","expected_revision":1}`,
			[][2]string{{"id", "invalid_id"}},
		},
		{
			// Zero is never a revision; only an absent member applies the
			// command to the task as it is.
			"add link at revision 0", ipc.MethodTasksAddLink,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":0,"kind":"external_url","target":"https://example.com"}`,
			[][2]string{{"expected_revision", "invalid_value"}},
		},
		{
			"update link at revision 0", ipc.MethodTasksUpdateLink,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":0,"id":"` + linkA + `","label":"x"}`,
			[][2]string{{"expected_revision", "invalid_value"}},
		},
		{
			"remove link at revision 0", ipc.MethodTasksRemoveLink,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":0,"id":"` + linkA + `"}`,
			[][2]string{{"expected_revision", "invalid_value"}},
		},
		{
			"add contact at revision 0", ipc.MethodTasksAddContact,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":0,"contact_id":"` + contactA + `","role":"requester"}`,
			[][2]string{{"expected_revision", "invalid_value"}},
		},
		{
			"remove contact at revision 0", ipc.MethodTasksRemoveContact,
			`{` + base + `,"task_id":"` + taskA + `","expected_revision":0,"id":"` + linkA + `"}`,
			[][2]string{{"expected_revision", "invalid_value"}},
		},
		{
			"unknown member of a method", ipc.MethodContactsCreate,
			`{` + base + `,"display_name":"Ada","methods":[{"kind":"email","value":"a@example.com","primary":true}]}`,
			nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			f := &fakeContacts{}
			p := contactsPeer(c, f)
			r := p.call(1, tc.method, jsontext.Value(tc.params))
			c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
			var got [][2]string
			for _, fe := range r.Error.Data.Fields {
				got = append(got, [2]string{fe.Field, fe.Reason})
			}
			c.Assert(got, qt.DeepEquals, tc.want)
			c.Assert(f.command(), qt.IsNil, qt.Commentf("the command layer saw the request"))
		})
	}
}

// TestGetTaskWithRelations reads a task with its contacts and links in
// the order the command layer gives them, each contact with its current
// display name.
func TestGetTaskWithRelations(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	ws := mustParse(c, wsID, domain.ParseWorkspaceID)
	want := application.TaskEntity{Task: task(c, 1, "")}
	author := domain.Author{Principal: owner(c).Principal, Kind: domain.ClientLocal}
	web, err := domain.CreateTaskLink(domain.NewTaskLink{
		ID: mustParse(c, linkA, domain.ParseTaskLinkID), WorkspaceID: ws, TaskID: want.Task.ID(), Kind: domain.LinkExternalURL,
		Target: "https://example.com/form", Label: "Form", SortKey: "V", Author: author, At: at,
	})
	c.Assert(err, qt.IsNil)
	source, err := domain.CreateTaskLink(domain.NewTaskLink{
		ID: mustParse(c, methodA, domain.ParseTaskLinkID), WorkspaceID: ws, TaskID: want.Task.ID(), Kind: domain.LinkSourceReference,
		Target: "mail:42", SourceOrigin: mustParse(c, originA, domain.ParseSourceOriginID), SortKey: "W", Author: author, At: at,
	})
	c.Assert(err, qt.IsNil)
	relation, err := domain.NewTaskContact(domain.TaskContactRecord{
		ID: mustParse(c, relationA, domain.ParseTaskContactID), WorkspaceID: ws, TaskID: want.Task.ID(),
		ContactID: mustParse(c, contactA, domain.ParseContactID), Role: domain.RoleExternal, SortKey: "V", Author: author, CreatedAt: at,
	})
	c.Assert(err, qt.IsNil)
	fake.get = func(context.Context, application.GetTask) (application.TaskDetail, error) {
		return application.TaskDetail{
			Task:     want,
			Contacts: []application.TaskContactSummary{{Relation: relation, DisplayName: "Ada King"}},
			Links:    []domain.TaskLink{web, source},
		}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	res := result[ipc.TaskDetail](c, p.call(1, ipc.MethodTasksGet, map[string]any{"workspace_id": wsID, "id": want.Task.ID().String()}))
	c.Assert(res.Contacts, qt.DeepEquals, []ipc.TaskContact{
		{ID: relationA, ContactID: contactA, DisplayName: "Ada King", Role: "external"},
	})
	c.Assert(res.Links, qt.DeepEquals, []ipc.TaskLink{
		{ID: linkA, Kind: "external_url", Target: "https://example.com/form", Label: "Form", CreatedAt: at, UpdatedAt: at},
		{ID: methodA, Kind: "source_reference", Target: "mail:42", SourceOriginID: originA, CreatedAt: at, UpdatedAt: at},
	})
}
