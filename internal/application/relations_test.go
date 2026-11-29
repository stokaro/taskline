package application_test

import (
	neturl "net/url"
	"slices"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (e *env) contactID() domain.ContactID {
	e.c.Helper()
	id, err := domain.ContactIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) linkID() domain.TaskLinkID {
	e.c.Helper()
	id, err := domain.TaskLinkIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

func (e *env) relationID() domain.TaskContactID {
	e.c.Helper()
	id, err := domain.TaskContactIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	return id
}

// createContact creates a contact with the display name and returns it.
func (e *env) createContact(name string, methods ...domain.ContactMethod) domain.Contact {
	e.c.Helper()
	res, err := e.svc.CreateContact(e.c.Context(), e.actor, application.CreateContact{
		Workspace: e.ws, Key: e.key(), ID: e.contactID(), DisplayName: name, Methods: methods,
	})
	e.c.Assert(err, qt.IsNil)
	ce, ok := res.Entity.(application.ContactEntity)
	e.c.Assert(ok, qt.IsTrue, qt.Commentf("the result carries %T", res.Entity))
	return ce.Contact
}

// detail reads the task with its contacts, links and origins.
func (e *env) detail(id domain.TaskID) application.TaskDetail {
	e.c.Helper()
	d, err := e.svc.GetTaskDetail(e.c.Context(), e.actor, application.GetTask{Workspace: e.ws, ID: id})
	e.c.Assert(err, qt.IsNil)
	return d
}

// addLink adds an external URL link at the position, nil for last.
func (e *env) addLink(task domain.TaskID, target string, at *int) (domain.TaskLinkID, application.MutationResult, error) {
	e.c.Helper()
	id := e.linkID()
	res, err := e.svc.AddTaskLink(e.c.Context(), e.actor, application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task, ID: id, Kind: domain.LinkExternalURL, Target: target, Position: at,
	})
	return id, res, err
}

func targets(d application.TaskDetail) []string {
	out := make([]string, 0, len(d.Links))
	for i := range d.Links {
		out = append(out, d.Links[i].Record().Target)
	}
	return out
}

func TestContactCommands(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)

	ada := e.createContact(" Ada Synthetic ", domain.ContactMethod{Kind: domain.ContactEmail, Value: " ada@example.test "})
	c.Assert(ada.DisplayName(), qt.Equals, "Ada Synthetic")
	methods := ada.Record().Methods
	c.Assert(methods, qt.HasLen, 1)
	c.Assert(methods[0].ID.IsZero(), qt.IsFalse, qt.Commentf("the service gives a method without an ID one"))
	c.Assert(methods[0].Value, qt.Equals, "ada@example.test")
	audit := e.lastAudit()
	c.Assert(audit.Affected, qt.DeepEquals, []application.AuditEntry{{
		Kind: "contact", ID: ada.ID().String(), After: 1, Fields: []string{"display_name", "methods"},
	}})

	res, err := e.svc.UpdateContact(t.Context(), e.actor, application.UpdateContact{
		Workspace: e.ws, Key: e.key(), ID: ada.ID(), ExpectedRevision: 1,
		Patch: domain.ContactPatch{OrganizationName: domain.Set("Acme"), Methods: domain.Clear[[]domain.ContactMethod]()},
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "contact", ID: ada.ID().String(), Revision: 2}})
	got, err := e.svc.GetContact(t.Context(), e.actor, e.ws, ada.ID())
	c.Assert(err, qt.IsNil)
	c.Assert(got.Record().OrganizationName, qt.Equals, "Acme")
	c.Assert(got.Record().Methods, qt.HasLen, 0)

	_, err = e.svc.UpdateContact(t.Context(), e.actor, application.UpdateContact{
		Workspace: e.ws, Key: e.key(), ID: ada.ID(), ExpectedRevision: 1, Patch: domain.ContactPatch{Note: domain.Set("Late")},
	})
	c.Assert(err, qt.ErrorIs, application.ErrRevisionConflict)

	e.createContact("bob Synthetic")
	e.createContact("Carol Synthetic")
	list, err := e.svc.ListContacts(t.Context(), e.actor, e.ws)
	c.Assert(err, qt.IsNil)
	names := make([]string, 0, len(list))
	for _, l := range list {
		names = append(names, l.DisplayName())
	}
	c.Assert(names, qt.DeepEquals, []string{"Ada Synthetic", "bob Synthetic", "Carol Synthetic"})

	_, err = e.svc.GetContact(t.Context(), e.actor, e.workspace(), ada.ID())
	c.Assert(err, qt.ErrorIs, application.ErrNotFound)
}

func TestTaskLinks(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()

	first, res, err := e.addLink(task.ID(), "https://example.test/b", nil)
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	c.Assert(res.CommandType, qt.Equals, "tasks.add_link")
	c.Assert(res.Affected, qt.DeepEquals, []application.Affected{{Kind: "task", ID: task.ID().String(), Revision: 2}})
	c.Assert(e.lastAudit().Affected, qt.DeepEquals, []application.AuditEntry{{
		Kind: "task", ID: task.ID().String(), Before: 1, After: 2, Fields: []string{"links"},
	}})
	zero := 0
	_, _, err = e.addLink(task.ID(), "https://example.test/a", &zero)
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(task.ID(), "https://example.test/c", nil)
	c.Assert(err, qt.IsNil)
	d := e.detail(task.ID())
	c.Assert(targets(d), qt.DeepEquals, []string{"https://example.test/a", "https://example.test/b", "https://example.test/c"})
	c.Assert(d.Task.Task.Revision(), qt.Equals, domain.Revision(4))

	two := 2
	res, err = e.svc.UpdateTaskLink(t.Context(), e.actor, application.UpdateTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: first, Label: domain.Set("Brief"), Position: &two,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeApplied)
	d = e.detail(task.ID())
	c.Assert(targets(d), qt.DeepEquals, []string{"https://example.test/a", "https://example.test/c", "https://example.test/b"})
	c.Assert(d.Links[2].Record().Label, qt.Equals, "Brief")

	res, err = e.svc.UpdateTaskLink(t.Context(), e.actor, application.UpdateTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: first, Label: domain.Set(" Brief "),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(res.Outcome, qt.Equals, application.OutcomeUnchanged)

	_, err = e.svc.RemoveTaskLink(t.Context(), e.actor, application.RemoveTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: first, ExpectedRevision: d.Task.Task.Revision(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(targets(e.detail(task.ID())), qt.DeepEquals, []string{"https://example.test/a", "https://example.test/c"})

	_, err = e.svc.RemoveTaskLink(t.Context(), e.actor, application.RemoveTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: first,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

func TestTaskLinkRefusals(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	other := e.create("Other").Task()
	_, _, err := e.addLink(task.ID(), "https://example.test/a", nil)
	c.Assert(err, qt.IsNil)
	origin, err := domain.SourceOriginIDFrom(e.uuid())
	c.Assert(err, qt.IsNil)
	nine := 9

	url := func(target string) application.AddTaskLink {
		return application.AddTaskLink{Kind: domain.LinkExternalURL, Target: target}
	}
	withPassword := (&neturl.URL{Scheme: "https", Host: "example.test", User: neturl.UserPassword("u", "p")}).String()
	stale, past, elsewhere := url("https://x.test"), url("https://x.test"), url("https://x.test")
	stale.ExpectedRevision, past.Position, elsewhere.Task = 1, &nine, e.taskID()
	for _, tc := range []struct {
		name  string
		cmd   application.AddTaskLink
		class error
	}{
		{"a duplicate target", url("https://example.test/a"), domain.ErrValidation},
		{"a URL with a password", url(withPassword), domain.ErrValidation},
		{"a URL with a token", url("https://x.test/?access_token=1"), domain.ErrValidation},
		{"a file URL", url("file:///etc/hosts"), domain.ErrValidation},
		{
			"a task the workspace lacks",
			application.AddTaskLink{Kind: domain.LinkTaskReference, Target: e.taskID().String()},
			domain.ErrValidation,
		},
		{"the task itself", application.AddTaskLink{Kind: domain.LinkTaskReference, Target: task.ID().String()}, domain.ErrValidation},
		{"a source origin the workspace lacks", application.AddTaskLink{
			Kind: domain.LinkSourceReference, Target: "mail:1", SourceOrigin: origin,
		}, domain.ErrValidation},
		{
			"a source reference without an origin",
			application.AddTaskLink{Kind: domain.LinkSourceReference, Target: "mail:1"},
			domain.ErrValidation,
		},
		{"an unknown kind", application.AddTaskLink{Kind: "file", Target: "x"}, domain.ErrValidation},
		{"a position past the end", past, domain.ErrValidation},
		{"a stale revision", stale, application.ErrRevisionConflict},
		{"a task the workspace lacks", elsewhere, application.ErrNotFound},
	} {
		cmd := tc.cmd
		cmd.Workspace, cmd.Key = e.ws, e.key()
		if cmd.Task.IsZero() {
			cmd.Task = task.ID()
		}
		_, addErr := e.svc.AddTaskLink(t.Context(), e.actor, cmd)
		c.Assert(addErr, qt.ErrorIs, tc.class, qt.Commentf("%s", tc.name))
	}
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), Kind: domain.LinkTaskReference, Target: other.ID().String(),
	})
	c.Assert(err, qt.IsNil, qt.Commentf("a task reference to another task of the workspace"))

	gone, err := e.transition(other.ID(), other.Revision(), domain.Transition{Action: domain.ActionDelete})
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(gone.Task().ID(), "https://example.test/d", nil)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
}

func TestTaskLinksStopAtTheCap(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	for i := range domain.MaxTaskLinks {
		_, _, err := e.addLink(task.ID(), "https://example.test/"+strconv.Itoa(i), nil)
		c.Assert(err, qt.IsNil)
	}
	_, _, err := e.addLink(task.ID(), "https://example.test/over", nil)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(e.detail(task.ID()).Links, qt.HasLen, domain.MaxTaskLinks)
}

func TestTaskLinksKeepOrderAcrossManyInsertsAtTheFront(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	zero := 0
	var want []string
	for i := range 60 {
		target := "https://example.test/" + strconv.Itoa(i)
		_, _, err := e.addLink(task.ID(), target, &zero)
		c.Assert(err, qt.IsNil)
		want = append([]string{target}, want...)
	}
	c.Assert(targets(e.detail(task.ID())), qt.DeepEquals, want)
}

func TestTaskContacts(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	ada, bob := e.createContact("Ada Synthetic"), e.createContact("Bob Synthetic")

	add := func(contact domain.Contact, role domain.ContactRole, at *int) (domain.TaskContactID, error) {
		c.Helper()
		id := e.relationID()
		_, err := e.svc.AddTaskContact(t.Context(), e.actor, application.AddTaskContact{
			Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: id, Contact: contact.ID(), Role: role, Position: at,
		})
		return id, err
	}
	_, err := add(ada, domain.RoleAssignee, nil)
	c.Assert(err, qt.IsNil)
	zero := 0
	bobID, err := add(bob, domain.RoleAssignee, &zero)
	c.Assert(err, qt.IsNil, qt.Commentf("two assignees"))
	_, err = add(ada, domain.RoleRequester, nil)
	c.Assert(err, qt.IsNil, qt.Commentf("one contact in two roles"))
	_, err = add(ada, domain.RoleAssignee, nil)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("the same contact in the same role"))
	_, err = add(domain.Contact{}, domain.RoleAssignee, nil)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	_, err = e.svc.AddTaskContact(t.Context(), e.actor, application.AddTaskContact{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), Contact: e.contactID(), Role: domain.RoleExternal,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation, qt.Commentf("a contact the workspace lacks"))
	_, err = add(bob, "owner", nil)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)

	_, err = e.svc.UpdateContact(t.Context(), e.actor, application.UpdateContact{
		Workspace: e.ws, Key: e.key(), ID: bob.ID(), ExpectedRevision: 1, Patch: domain.ContactPatch{DisplayName: domain.Set("Robert")},
	})
	c.Assert(err, qt.IsNil)
	d := e.detail(task.ID())
	var got []string
	for _, s := range d.Contacts {
		got = append(got, s.DisplayName+" "+string(s.Relation.Record().Role))
	}
	c.Assert(got, qt.DeepEquals, []string{"Robert assignee", "Ada Synthetic assignee", "Ada Synthetic requester"})
	c.Assert(d.Task.Task.Revision(), qt.Equals, domain.Revision(4), qt.Commentf("a contact edit keeps the task's revision"))

	_, err = e.svc.RemoveTaskContact(t.Context(), e.actor, application.RemoveTaskContact{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: bobID,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.detail(task.ID()).Contacts, qt.HasLen, 2)
	_, err = e.svc.RemoveTaskContact(t.Context(), e.actor, application.RemoveTaskContact{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: bobID,
	})
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
}

// summarizedTask stores a task whose only content is a summary of a
// source of the organization: a creation edge that names its origin, and
// no typed content.
func (e *env) summarizedTask(acme domain.Organization) domain.Task {
	e.c.Helper()
	at := e.clock.Now()
	task, err := domain.CreateTask(domain.NewTask{ID: e.taskID(), WorkspaceID: e.ws, Title: "Summary", At: at, By: e.actor.Principal})
	e.c.Assert(err, qt.IsNil)
	e.store.put(task)
	origin := e.origin(domain.OrganizationOrigin(acme.ID()))
	edgeID, err := domain.ProvenanceEdgeIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	edge, err := domain.NewProvenanceEdge(domain.ProvenanceEdgeRecord{
		ID: edgeID, WorkspaceID: e.ws, TaskID: task.ID(), Relation: domain.RelationSummarized, SourceOrigin: origin.ID(),
		Author: domain.Author{Principal: e.actor.Principal, Kind: domain.ClientSystem}, OutputRevision: 1, CreatedAt: at,
	})
	e.c.Assert(err, qt.IsNil)
	e.store.addEvidence(origin, edge)
	return task
}

// origin stores a source origin with the origin and returns it.
func (e *env) origin(o domain.Origin) domain.SourceOrigin {
	e.c.Helper()
	id, err := domain.SourceOriginIDFrom(e.uuid())
	e.c.Assert(err, qt.IsNil)
	origin, err := domain.NewSourceOrigin(domain.SourceOriginRecord{
		ID: id, WorkspaceID: e.ws, Kind: domain.SourceAgentCLI, SourceRef: "cli:notes", CapturedAt: e.clock.Now(), Origin: o,
	})
	e.c.Assert(err, qt.IsNil)
	e.store.addOrigin(origin)
	return origin
}

func (m *memStore) addOrigin(o domain.SourceOrigin) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.origins[o.ID()] = o
}

func scopes(n domain.NoteOrigins) []string {
	var out []string
	for _, o := range n.Origins.Origins() {
		out = append(out, string(o.Scope))
	}
	return out
}

// TestRelationsCountAsTypedContent checks that a contact or a link makes
// a task's content typed, which adds the task's effective organization to
// its origins, and that a source reference adds the origin it names.
func TestRelationsCountAsTypedContent(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	acme := e.createOrg("Acme")

	linked := e.summarizedTask(acme)
	c.Assert(scopes(e.originsOf(linked.ID())), qt.DeepEquals, []string{"organization"})
	_, _, err := e.addLink(linked.ID(), "https://example.test", nil)
	c.Assert(err, qt.IsNil)
	c.Assert(scopes(e.originsOf(linked.ID())), qt.DeepEquals, []string{"organization", "personal"},
		qt.Commentf("the link is typed content of the personal task"))

	related := e.summarizedTask(acme)
	_, err = e.svc.AddTaskContact(t.Context(), e.actor, application.AddTaskContact{
		Workspace: e.ws, Key: e.key(), Task: related.ID(), Contact: e.createContact("Ada Synthetic").ID(), Role: domain.RoleExternal,
	})
	c.Assert(err, qt.IsNil)
	c.Assert(scopes(e.originsOf(related.ID())), qt.DeepEquals, []string{"organization", "personal"})

	res, err := e.assignOrg(e.actor, linked.ID(), e.current(linked.ID()).Revision(),
		domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: acme.ID()})
	c.Assert(err, qt.IsNil)
	c.Assert(keys(e.originsOf(linked.ID()), acme), qt.DeepEquals, []bool{true})
	personal := e.origin(domain.PersonalOrigin())
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: linked.ID(), ExpectedRevision: res.Task().Revision(),
		Kind: domain.LinkSourceReference, Target: "notes:7", SourceOrigin: personal.ID(),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(keys(e.originsOf(linked.ID()), acme), qt.DeepEquals, []bool{false},
		qt.Commentf("the personal source of the link refuses the organization's key"))
}

func TestRelationCommandsReplay(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	task := e.create("Plan").Task()
	cmd := application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: task.ID(), ID: e.linkID(), Kind: domain.LinkExternalURL, Target: "https://example.test",
	}
	first, err := e.svc.AddTaskLink(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	again, err := e.svc.AddTaskLink(t.Context(), e.actor, cmd)
	c.Assert(err, qt.IsNil)
	c.Assert(again.Replayed, qt.IsTrue)
	c.Assert(again.Task().Revision(), qt.Equals, first.Task().Revision())
	cmd.Label = "Other"
	_, err = e.svc.AddTaskLink(t.Context(), e.actor, cmd)
	c.Assert(err, qt.ErrorIs, application.ErrIdempotencyConflict)
	c.Assert(e.detail(task.ID()).Links, qt.HasLen, 1)
}

// TestTaskReferenceReadsTheTargetsDeletion: a task reference names its
// target as deleted while the target is in Recently Deleted, not once it
// is restored, and again once the purge removed it, when the reference
// still reads with its target ID. Other links are never marked, and the
// referring task's revision stays.
func TestTaskReferenceReadsTheTargetsDeletion(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newEnv(c)
	from, to := e.create("Plan").Task(), e.create("Book the room").Task()
	ref := e.linkID()
	_, err := e.svc.AddTaskLink(t.Context(), e.actor, application.AddTaskLink{
		Workspace: e.ws, Key: e.key(), Task: from.ID(), ID: ref, Kind: domain.LinkTaskReference, Target: to.ID().String(),
	})
	c.Assert(err, qt.IsNil)
	_, _, err = e.addLink(from.ID(), "https://example.test/brief", nil)
	c.Assert(err, qt.IsNil)
	before := e.detail(from.ID())
	c.Assert(before.DeletedTargets, qt.HasLen, 0)

	deleted := e.deleteTask(to)
	marked := func() []domain.TaskLinkID {
		c.Helper()
		d := e.detail(from.ID())
		c.Assert(d.Task.Task.Revision(), qt.Equals, before.Task.Task.Revision())
		return d.DeletedTargets
	}
	c.Assert(slices.Equal(marked(), []domain.TaskLinkID{ref}), qt.IsTrue, qt.Commentf("in Recently Deleted"))
	res, err := e.transition(to.ID(), deleted.Revision(), domain.Transition{Action: domain.ActionRestore})
	c.Assert(err, qt.IsNil)
	c.Assert(marked(), qt.HasLen, 0, qt.Commentf("restored"))

	e.deleteTask(res.Task())
	e.clock.advance(day)
	c.Assert(e.purge().Tasks, qt.Equals, 1)
	c.Assert(slices.Equal(marked(), []domain.TaskLinkID{ref}), qt.IsTrue, qt.Commentf("purged"))
	c.Assert(targets(e.detail(from.ID())), qt.DeepEquals, []string{to.ID().String(), "https://example.test/brief"})
}
