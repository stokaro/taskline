package sqlite_test

import (
	"path/filepath"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/storage/sqlite"
)

// relationTables are the tables of contacts, task links and the key
// routing records.
var relationTables = []string{
	"contact_methods", "contacts", "credential_endpoints", "credential_eligibilities", "credential_models",
	"source_access_profile_capabilities", "source_access_profiles", "source_connection_resources", "source_connections",
	"task_contacts", "task_links",
}

// TestExportAndRestoreKeepRelationsAndRouting: an export holds every row
// of the contact, link and routing tables, and a backup restored over a
// store that changed since brings them back as they were: the manifest of
// the restored store equals the one of the backed-up store, and the task
// reads with its contact and link through the service.
func TestExportAndRestoreKeepRelationsAndRouting(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := newProvenanceEnv(c)
	e.insertRouting(c, e.routingRecords(c))
	task := e.f.taskID()
	_, err := e.svc.CreateTask(bounded(t), e.owner, application.CreateTask{Workspace: e.ws, Key: e.f.key(), ID: task, Title: "Plan"})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AddTaskLink(bounded(t), e.owner, application.AddTaskLink{
		Workspace: e.ws, Key: e.f.key(), Task: task, Kind: domain.LinkExternalURL, Target: "https://example.test/brief",
	})
	c.Assert(err, qt.IsNil)
	ada := e.f.contactID()
	_, err = e.svc.CreateContact(bounded(t), e.owner, application.CreateContact{
		Workspace: e.ws, Key: e.f.key(), ID: ada, DisplayName: "Ada Synthetic",
		Methods: []domain.ContactMethod{{Kind: domain.ContactEmail, Value: "ada@example.test"}},
	})
	c.Assert(err, qt.IsNil)
	_, err = e.svc.AddTaskContact(bounded(t), e.owner, application.AddTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: task, Contact: ada, Role: domain.RoleRequester,
	})
	c.Assert(err, qt.IsNil)

	_, want := export(c, e.s)
	for _, table := range relationTables {
		c.Assert(want.Tables[table].Rows > 0, qt.IsTrue, qt.Commentf("%s", table))
	}
	backup := filepath.Join(c.TempDir(), "backup.sqlite")
	_, err = e.s.Backup(bounded(t), backup)
	c.Assert(err, qt.IsNil)
	_, err = e.svc.RemoveTaskContact(bounded(t), e.owner, application.RemoveTaskContact{
		Workspace: e.ws, Key: e.f.key(), Task: task, ID: contactRelation(c, e, task),
	})
	c.Assert(err, qt.IsNil)
	c.Assert(e.s.Close(), qt.IsNil)

	r, err := sqlite.Restore(bounded(t), backup, e.f.options(nil), keepAll)
	c.Assert(err, qt.IsNil)
	c.Assert(r.Manifest.Tables, qt.DeepEquals, want.Tables, qt.Commentf("the restored data is the backed-up data"))
	restored := e.f.open()
	d, err := e.f.service(restored).GetTaskDetail(bounded(t), e.owner, application.GetTask{Workspace: e.ws, ID: task})
	c.Assert(err, qt.IsNil)
	c.Assert(d.Contacts, qt.HasLen, 1)
	c.Assert(d.Contacts[0].DisplayName, qt.Equals, "Ada Synthetic")
	c.Assert(d.Links, qt.HasLen, 1)
	c.Assert(d.Links[0].Record().Target, qt.Equals, "https://example.test/brief")
}

// contactRelation returns the ID of the task's one contact relation.
func contactRelation(c *qt.C, e *provenanceEnv, task domain.TaskID) domain.TaskContactID {
	c.Helper()
	d, err := e.svc.GetTaskDetail(bounded(c), e.owner, application.GetTask{Workspace: e.ws, ID: task})
	c.Assert(err, qt.IsNil)
	c.Assert(d.Contacts, qt.HasLen, 1)
	return d.Contacts[0].Relation.ID()
}
