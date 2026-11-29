package main_test

import (
	"slices"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestDeadlinesThroughTheBinary sets deadlines with the CLI against a core
// whose own zone is Pacific/Chatham, which no deadline uses: the core
// resolves every deadline in the zone it is given. The CLI takes the zone
// from TZ when --tz is absent, says so, and refuses a TZ that is a POSIX
// rule rather than an IANA name.
func TestDeadlinesThroughTheBinary(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	w := newWorld(c)
	base := slices.Clone(w.env)
	w.env = append(slices.Clone(base), "TZ=Pacific/Chatham")
	w.core()

	w.env = append(slices.Clone(base), "TZ=Asia/Kolkata")
	out, errOut, code := w.run("task", "add", "--json", "--due", "2026-12-04", "Due on Friday")
	c.Assert(code, qt.Equals, 0, qt.Commentf("%s", errOut))
	c.Assert(errOut, qt.Equals, "taskline: the deadline is in Asia/Kolkata, the system time zone; pass --tz to choose another\n")
	due := decode[ipc.MutationResult](c, out)
	c.Assert(due.Task.Deadline, qt.Equals, ipc.Deadline{Kind: "date", Date: "2026-12-04", TimeZone: "Asia/Kolkata"})
	c.Assert(due.Task.OverdueAt, qt.Equals, time.Date(2026, 12, 4, 18, 30, 0, 0, time.UTC))

	id := due.Task.ID
	_, errOut, code = w.run("task", "edit", "--revision", "1", "--due-local", "2026-10-25 02:30", "--tz", "Europe/Prague", id)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains,
		"to choose one, pass --due-at 2026-10-25T02:30:00+02:00 or --due-at 2026-10-25T02:30:00+01:00 in place of --due-local\n")
	c.Assert(w.ok("task", "edit", "--revision", "1", "--due-at", "2026-10-25T02:30:00+01:00", "--tz", "Europe/Prague", id), qt.Equals,
		id+" open, due 2026-10-25T02:30:00+01:00 (Europe/Prague), revision 1 -> 2 (applied)\n")

	w.env = append(slices.Clone(base), "TZ=CET-1CEST,M3.5.0,M10.5.0/3")
	_, errOut, code = w.run("task", "edit", "--revision", "2", "--due", "2026-12-04", id)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Matches, `taskline: TZ is "CET-1CEST,M3.5.0,M10.5.0/3", which is not an IANA .*; `+
		`pass --tz, such as --tz Europe/Prague\n`)
	c.Assert(w.ok("task", "edit", "--revision", "2", "--no-due", id), qt.Equals, id+" open, revision 2 -> 3 (applied)\n")

	// The last day of a leap year in a zone with daylight saving time,
	// which once held the core in a loop that did not end.
	c.Assert(w.ok("task", "edit", "--revision", "3", "--due", "2040-12-31", "--tz", "Europe/Prague", id), qt.Equals,
		id+" open, due 2040-12-31 (Europe/Prague), revision 3 -> 4 (applied)\n")

	// Europe/Dublin had offsets with seconds in 1916. The message and the
	// text output keep them; the hint names the instant in UTC, as the core
	// sends it, and --due-at takes both forms.
	_, errOut, code = w.run("task", "edit", "--revision", "4", "--due-local", "1916-05-21 02:30", "--tz", "Europe/Dublin", id)
	c.Assert(code, qt.Equals, 1)
	c.Assert(errOut, qt.Contains, "the next valid time is 1916-05-21T03:00:00+00:34:39")
	c.Assert(errOut, qt.Contains, "to take the next valid time, pass --due-at 1916-05-21T02:25:21Z in place of --due-local\n")
	c.Assert(w.ok("task", "edit", "--revision", "4", "--due-at", "1916-05-21T02:25:21Z", "--tz", "Europe/Dublin", id), qt.Equals,
		id+" open, due 1916-05-21T03:00:00+00:34:39 (Europe/Dublin), revision 4 -> 5 (applied)\n")
	c.Assert(w.ok("task", "edit", "--revision", "5", "--due-at", "1916-05-21T03:00:00+00:34:39", "--tz", "Europe/Dublin", id),
		qt.Equals, id+" open, due 1916-05-21T03:00:00+00:34:39 (Europe/Dublin), revision 5 -> 5 (unchanged)\n")
}
