package cli_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestEditTranscript runs task add and task edit through the protocol
// against the fake core and compares what a user sees with
// testdata/edit.golden. Run it with -update after a deliberate change of
// the output.
func TestEditTranscript(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	a := seed(c, f, 1)[0]

	script := [][]string{
		{"task", "add", "--pin", "--urgency", "high", "Pinned", "at", "once"},
		{"task", "edit", a},
		{"task", "edit", "--title", "Renamed", "--excerpt", "Short.", "--details", "Long.", a},
		{"task", "edit", "--clear-excerpt", "--pin", "--revision", "2", a},
		{"task", "edit", "--urgency", "normal", "--revision", "3", a},
		{"task", "edit", "--unpin", "--revision", "2", a},
		{"task", "edit", "--pin", "--unpin", a},
		{"task", "edit", "--excerpt", "x", "--clear-excerpt", a},
		{"task", "edit", "--title", " ", "--urgency", "soon", a},
		{"task", "edit", "--json", "--unpin", "--clear-details", a},
		{"task", "add", "--due", "2026-12-04", "Due", "on", "Friday"},
		{"task", "add", "--due-local", "2026-12-04 14:30", "--tz", "Asia/Kolkata", "Call", "at", "two"},
		{"task", "edit", "--due-at", "2026-12-04T14:30:00Z", "--tz", "America/New_York", a},
		{"task", "edit", "--due-local", "2026-10-25 02:30", "--tz", "Europe/Prague", a},
		{"task", "edit", "--due-local", "2026-03-29 02:30", a},
		{"task", "edit", "--due", "2026-02-29", "--tz", "Local", a},
		{"task", "edit", "--tz", "Asia/Kolkata", a},
		{"task", "edit", "--no-due", "--tz", "UTC", a},
		{"task", "edit", "--due", "2026-12-04", "--due-at", "2026-12-04T14:30:00Z", a},
		{"task", "edit", "--json", "--due", "2026-12-04", "--tz", "Pacific/Kiritimati", a},
		{"task", "edit", "--no-due", a},
		{"task", "add", "--no-due", "Never", "due"},
		{"task", "delete", a},
		{"task", "edit", "--title", "Too late", a},
	}
	matchGolden(c, "edit.golden", h.transcript(script))
}

// TestEditSendsOnlyTheFlagsGiven checks the patch each edit sends: a flag
// left out keeps its field, a --clear flag sends null and an empty value
// is a value. An edit that names no field, or two flags for one field, is
// refused before anything is sent.
func TestEditSendsOnlyTheFlagsGiven(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]

	h.ok("task", "edit", "--revision", "1", "--title", "T", "--urgency", "low", id)
	h.lookedUp(2, "task", "edit", "--excerpt", "", "--clear-details", "--pin", id)
	h.ok("task", "edit", "--revision", "3", "--unpin", "--details", "D", "--clear-excerpt", id)
	c.Assert(f.updates, qt.HasLen, 3)
	want := []domain.TaskPatch{
		{Title: domain.Set("T"), Urgency: domain.Set(domain.UrgencyLow)},
		{Excerpt: domain.Set(""), Details: domain.Clear[string](), Pinned: domain.Set(true)},
		{Excerpt: domain.Clear[string](), Details: domain.Set("D"), Pinned: domain.Set(false)},
	}
	for i, w := range want {
		got := f.updates[i]
		c.Assert(got.Patch, qt.Equals, w, qt.Commentf("edit %d", i))
		c.Assert(got.ExpectedRevision, qt.Equals, domain.Revision(i+1))
		c.Assert([]string{got.Workspace.String(), got.ID.String()}, qt.DeepEquals, []string{wsID, id})
	}

	gets := len(f.gets)
	c.Assert(h.fails("task", "edit", id), qt.Equals, "taskline: nothing to change: pass --title, --excerpt, --clear-excerpt, "+
		"--details, --clear-details, --urgency, --pin, --unpin, --due, --due-at, --due-local or --no-due\n")
	c.Assert(h.fails("task", "edit", "--pin=false", id), qt.Contains, "nothing to change", qt.Commentf("--pin=false asks for nothing"))
	c.Assert(h.fails("task", "edit", "--details", "x", "--clear-details", id), qt.Contains,
		"if any flags in the group [details clear-details] are set none of the others can be")
	c.Assert(h.fails("task", "edit", "--revision", "0", "--title", "x", id), qt.Equals,
		"taskline: --revision: the revision must be 1 or more\n")
	c.Assert(f.updates, qt.HasLen, 3, qt.Commentf("a refused edit sends nothing"))
	c.Assert(f.gets, qt.HasLen, gets, qt.Commentf("and looks nothing up"))

	add := decode[ipc.MutationResult](c, h.ok("task", "add", "--json", "--pin", "Pinned"))
	c.Assert(add.Task.Pinned, qt.IsTrue)
	add = decode[ipc.MutationResult](c, h.ok("task", "add", "--json", "Not pinned"))
	c.Assert(add.Task.Pinned, qt.IsFalse)

	help := h.ok("task", "edit", "--help")
	for _, flag := range []string{"--title", "--excerpt", "--clear-excerpt", "--details", "--clear-details", "--urgency", "--pin", "--unpin"} {
		c.Assert(help, qt.Contains, flag+" ")
	}
	c.Assert(help, qt.Contains, "scripts and agents should pass --revision")
	c.Assert(h.ok("task", "--help"), qt.Contains, "  edit ")
}

func TestEditSourceDeadlinePinsBothRevisions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]
	const evidence = "aaaaaaaa-0000-4000-8000-00000000000f"
	c.Assert(h.fails("task", "edit", id, "--deadline-evidence", evidence+"@4", "--due", "2026-12-12", "--tz", "UTC"),
		qt.Contains, "requires the reviewed task's --revision")
	c.Assert(h.fails("task", "edit", id, "--deadline-evidence", evidence+"@0", "--revision", "1", "--no-due"),
		qt.Contains, "requires an evidence UUID@REVISION")
	c.Assert(h.fails("task", "edit", id, "--deadline-evidence", evidence+"@4", "--revision", "1", "--no-due"),
		qt.Contains, "requires the verified deadline")
	c.Assert(f.updates, qt.HasLen, 0)
	h.ok("task", "edit", id, "--deadline-evidence", evidence+"@4", "--revision", "1", "--due", "2026-12-12", "--tz", "UTC")
	c.Assert(f.updates, qt.HasLen, 1)
	got := f.updates[0]
	c.Assert(got.ExpectedRevision, qt.Equals, domain.Revision(1))
	c.Assert(got.DeadlineEvidence.Evidence.String(), qt.Equals, evidence)
	c.Assert(got.DeadlineEvidence.Revision, qt.Equals, domain.Revision(4))
}
