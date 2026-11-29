package cli_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// TestShowTranscript shows tasks through the protocol against the fake
// core and compares what a user sees with testdata/show.golden: a task
// with a deadline, an excerpt and details whose line breaks and carriage
// returns the output keeps from moving the cursor; the organization's own
// task, which its key may process; a task with personal evidence, which no
// organization's key may; an archived and deleted personal task; and a
// task with no content. Run it with -update after a deliberate change of
// the output.
func TestShowTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h, f, _ := placementHarness(c)
	acme, work := fakeID(c, 1), fakeID(c, 2)
	create := func(n int, cmd application.CreateTask) string {
		c.Helper()
		cmd.Workspace, cmd.Key = f.workspaces[0], must(c, key(c, 300+n), domain.ParseIdempotencyKey)
		res, err := f.CreateTask(c.Context(), application.Actor{}, cmd)
		c.Assert(err, qt.IsNil)
		return res.Task().ID().String()
	}
	passport := create(1, application.CreateTask{
		Title: "Renew the passport", Excerpt: "Book a slot.\nBring the old one.", Details: "Photos first.\r\nThen the form.\rDone\n",
		Urgency: domain.UrgencyHigh, Pinned: true,
		Deadline: &domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"},
	})
	report := create(2, application.CreateTask{Title: "Draft report", Group: must(c, work, domain.ParseGroupID)})
	contract := create(3, application.CreateTask{
		Title:        "Renew contract",
		Organization: domain.TaskOrganization{Assignment: domain.AssignmentExplicit, ID: must(c, acme, domain.ParseOrganizationID)},
	})
	plants := create(4, application.CreateTask{Title: "Water the plants"})
	empty := create(5, application.CreateTask{Title: "Nothing yet"})
	h.lookedUp(1, "task", "archive", plants)
	h.lookedUp(2, "task", "delete", plants)
	f.mu.Lock()
	f.content = map[domain.TaskID]domain.TaskContent{
		must(c, contract, domain.ParseTaskID): {Typed: true, Evidence: []domain.Origin{domain.PersonalOrigin()}},
		must(c, empty, domain.ParseTaskID):    {},
	}
	f.mu.Unlock()
	const missing = "7a1c0000-5555-4222-8333-444455556666"

	script := [][]string{
		{"task", "show", passport},
		{"task", "show", "--provenance", report},
		{"task", "show", "--provenance", contract},
		{"task", "show", "--provenance", plants},
		{"task", "show", "--provenance", empty},
		{"task", "show", "--json", contract},
		{"task", "show", missing},
		{"task", "show"},
	}
	// The fake services' IDs and times are fixed, so the transcript is too.
	matchGolden(c, "show.golden", h.transcript(script))
}
