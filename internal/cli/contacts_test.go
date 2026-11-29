package cli_test

import (
	"slices"
	"testing"
	"uuid"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/ids"
)

// fakeContactID returns the n-th ID the fake contacts service generates;
// contacts and their methods share the sequence.
func fakeContactID(c *qt.C, n int) string {
	c.Helper()
	s := ids.NewSequence("fake-contacts")
	var u uuid.UUID
	for range n {
		var err error
		u, err = s.NewUUID()
		c.Assert(err, qt.IsNil)
	}
	return u.String()
}

// contactsEnv is a harness that serves the fake core with the fake
// contacts service, and the IDs of its two tasks.
type contactsEnv struct {
	h                *harness
	fc               *fakeContacts
	passport, report string
}

// contactsHarness serves the fake core with the fake contacts service and
// two tasks.
func contactsHarness(c *qt.C) contactsEnv {
	c.Helper()
	h, f := newHarness(c), newFakeCore(c)
	fc := newFakeContacts(f)
	h.serve(f)
	create := func(n int, title string) string {
		c.Helper()
		res, err := f.CreateTask(c.Context(), application.Actor{}, application.CreateTask{
			Workspace: f.workspaces[0], Key: must(c, key(c, 400+n), domain.ParseIdempotencyKey), Title: title,
		})
		c.Assert(err, qt.IsNil)
		return res.Task().ID().String()
	}
	return contactsEnv{h: h, fc: fc, passport: create(1, "Renew the passport"), report: create(2, "Draft report")}
}

// TestContactsTranscript runs the contact commands and the commands on a
// task's links and contacts through the protocol against the fake core,
// and compares what a user sees, output and errors, with
// testdata/contacts.golden: a contact with methods and one without, the
// list, a contact in full, an edit that looks up the revision and one that
// conflicts; links and contacts added last and at a position, with the IDs
// the CLI made; task show with them; a link relabeled, moved and removed
// and a contact removed; the JSON output that names the new link's ID; and
// the refusals. Run it with -update after a deliberate change of the
// output.
func TestContactsTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := contactsHarness(c)
	h, fc, passport, report := e.h, e.fc, e.passport, e.report
	// Ada's methods take the second and third IDs.
	ada, grace := fakeContactID(c, 1), fakeContactID(c, 4)
	// The CLI's IDs follow the idempotency keys of the commands before
	// them: an add takes a key, then the ID of its row.
	webLink, taskLink, adaRelation := key(c, 6), key(c, 8), key(c, 10)
	const missing = "7a1c0000-5555-4222-8333-444455556666"

	script := [][]string{
		{
			"contact", "add", "Ada", "Lovelace", "--org-name", "Acme", "--note", "Prefers mornings.",
			"--email", "ada@example.com", "--phone", "+1 555 0100",
		},
		{"contact", "add", "Grace", "Hopper"},
		{"contact", "list"},
		{"contact", "show", ada},
		{"contact", "edit", ada, "--name", "Ada King", "--clear-note"},
		{"contact", "edit", "--revision", "1", ada, "--note", "Evenings"},
		{"contact", "edit", ada},
		{"task", "link", "add", passport, "https://example.com/passport", "--label", "Appointment form"},
		{"task", "link", "add", "--position", "0", passport, report},
		{"task", "contact", "add", "--role", "requester", passport, ada},
		{"task", "contact", "add", "--role", "assignee", "--revision", "4", passport, grace},
		{"task", "show", passport},
		{"task", "link", "edit", passport, webLink, "--clear-label"},
		{"task", "link", "edit", passport, webLink, "--position", "0"},
		{"task", "link", "rm", passport, taskLink},
		{"task", "contact", "rm", passport, adaRelation},
		{"task", "show", "--json", passport},
		{"task", "link", "add", "--json", report, "https://example.com/report"},
		{"task", "contact", "add", passport, ada},
		{"task", "link", "add", passport, "ftp://example.com/file"},
		{"task", "link", "edit", passport, webLink},
		{"task", "link", "add", "--revision", "1", passport, "https://example.com/other"},
		{"task", "link", "add", "--position", "-1", passport, "https://example.com/other"},
		{"contact", "show", missing},
		{"contact", "delete", grace},
		{"contact", "delete", "--revision", "1", ada},
		{"contact", "delete", ada},
		{"contact", "list"},
		{"task", "link", "add", report, "notes:7", "--source-origin", missing},
	}
	// The fake services' IDs and times are fixed, so the transcript is too.
	matchGolden(c, "contacts.golden", h.transcript(script))

	// The core received the IDs the CLI printed.
	var links []application.AddTaskLink
	var relations []application.AddTaskContact
	var deletes []application.DeleteContact
	fc.core.mu.Lock()
	requests := slices.Clone(fc.requests)
	fc.core.mu.Unlock()
	for _, r := range requests {
		switch r := r.(type) {
		case application.AddTaskLink:
			links = append(links, r)
		case application.AddTaskContact:
			relations = append(relations, r)
		case application.DeleteContact:
			deletes = append(deletes, r)
		}
	}
	c.Assert(links, qt.Not(qt.HasLen), 0)
	c.Check(links[0].ID.String(), qt.Equals, webLink)
	c.Check(links[0].Position, qt.IsNil)
	c.Check(links[1].ID.String(), qt.Equals, taskLink)
	c.Check(links[1].Kind, qt.Equals, domain.LinkTaskReference)
	c.Assert(links[1].Position, qt.IsNotNil)
	c.Check(*links[1].Position, qt.Equals, 0)
	c.Assert(relations, qt.HasLen, 2)
	c.Check(relations[0].ID.String(), qt.Equals, adaRelation)
	c.Check(relations[0].ExpectedRevision, qt.Equals, domain.Revision(0))
	c.Check(relations[1].ExpectedRevision, qt.Equals, domain.Revision(4))
	last := links[len(links)-1]
	c.Check(last.Kind, qt.Equals, domain.LinkSourceReference, qt.Commentf("--source-origin makes a source reference"))
	c.Check(last.SourceOrigin.String(), qt.Equals, missing)
	c.Assert(deletes, qt.HasLen, 3)
	c.Check(deletes[2].ExpectedRevision, qt.Equals, domain.Revision(2), qt.Commentf("the revision it looked up"))
}

// TestTaskShowMarksADeletedReference: task show says that a task
// reference's target is deleted, after the ID, while the target is in
// Recently Deleted, and stops once it is restored; --json carries
// target_deleted.
func TestTaskShowMarksADeletedReference(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	e := contactsHarness(c)
	h := e.h
	h.ok("task", "link", "add", e.passport, e.report)
	c.Assert(h.ok("task", "show", e.passport), qt.Not(qt.Contains), "deleted task")
	h.ok("task", "delete", "--revision", "1", e.report)
	c.Assert(h.ok("task", "show", e.passport), qt.Contains, e.report+" (deleted task)")
	c.Assert(h.ok("task", "show", "--json", e.passport), qt.Contains, `"target_deleted": true`)
	h.ok("task", "restore", "--revision", "2", e.report)
	c.Assert(h.ok("task", "show", e.passport), qt.Not(qt.Contains), "deleted task")
}
