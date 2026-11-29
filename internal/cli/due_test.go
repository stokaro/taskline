package cli_test

import (
	"errors"
	"strconv"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

// TestDueFlagsSendTheDeadline checks the deadline each flag sends: the
// zone of --tz, or the system zone with a note on standard error, a space
// in --due-local sent as a T, and null for --no-due.
func TestDueFlagsSendTheDeadline(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]

	const note = "taskline: the deadline is in Europe/Prague, the system time zone; pass --tz to choose another\n"
	tests := []struct {
		args []string
		note string
		want domain.Patch[domain.DeadlineInput]
	}{
		{
			[]string{"--due", "2026-12-04", "--tz", "Asia/Kolkata"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Asia/Kolkata"}),
		},
		{
			[]string{"--due-at", "2026-12-04T14:30:00+01:00"},
			note,
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T14:30:00+01:00", TimeZone: "Europe/Prague"}),
		},
		{
			[]string{"--due-local", " 2026-12-04 14:30 ", "--tz", "UTC"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-12-04T14:30", TimeZone: "UTC"}),
		},
		{[]string{"--no-due"}, "", domain.Clear[domain.DeadlineInput]()},
		// An offset with seconds, as the command line prints one, goes to
		// the core in UTC; RFC 3339 has no such offset.
		{
			[]string{"--due-at", "1916-05-21T03:00:00+00:34:39", "--tz", "Europe/Dublin"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "1916-05-21T02:25:21Z", TimeZone: "Europe/Dublin"}),
		},
		{
			[]string{"--due-at", "1916-05-21T02:00:00.5-00:25:21", "--tz", "Europe/Dublin"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "1916-05-21T02:25:21.5Z", TimeZone: "Europe/Dublin"}),
		},
		{
			[]string{"--due-at", "2026-12-04t14:30:00+01:00:00", "--tz", "UTC"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00Z", TimeZone: "UTC"}),
		},
		{
			[]string{"--due-at", "2026-12-04T14:30:00+01:00:59", "--tz", "UTC"},
			"",
			domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:29:01Z", TimeZone: "UTC"}),
		},
	}
	for i, tc := range tests {
		args := append([]string{"task", "edit", "--revision", strconv.Itoa(i + 1)}, append(tc.args, id)...)
		_, errOut, code := h.run(args...)
		c.Assert(code, qt.Equals, 0, qt.Commentf("%v: %s", args, errOut))
		c.Assert(errOut, qt.Equals, tc.note, qt.Commentf("%v", args))
		c.Assert(f.updates, qt.HasLen, i+1)
		c.Assert(f.updates[i].Patch, qt.Equals, domain.TaskPatch{Deadline: tc.want}, qt.Commentf("%v", args))
	}

	// A value with seconds in its offset that is not RFC 3339 otherwise goes
	// as it is, and the core refuses it.
	for _, at := range []string{
		"2026-12-04T4:30:00+01:00:00", "2026-12-04T14:30:00+01:00:60", "2026-12-04T14:30:00+24:00:00", "14:30:00+01:00:00",
	} {
		_, errOut, code := h.run("task", "edit", "--revision", strconv.Itoa(len(tests)+1), "--due-at", at, "--tz", "UTC", id)
		c.Assert(code, qt.Equals, 1, qt.Commentf("%s", at))
		c.Assert(errOut, qt.Contains, "deadline.at: the instant must be RFC 3339 with an offset", qt.Commentf("%s", at))
	}

	_, errOut, code := h.run("task", "add", "--due", "2026-12-04", "Due")
	c.Assert([]any{code, errOut}, qt.DeepEquals, []any{0, note})
	c.Assert(*f.creates[len(f.creates)-1].Deadline, qt.Equals,
		domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"})
	h.ok("task", "add", "Undated")
	c.Assert(f.creates[len(f.creates)-1].Deadline, qt.IsNil, qt.Commentf("no flag, no deadline member"))
}

// TestDueFlagsWithoutASystemZone: when the system has no IANA zone name, a
// deadline without --tz is refused with the reason, and nothing is sent;
// with --tz, or without a deadline flag, the system zone is not needed.
func TestDueFlagsWithoutASystemZone(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	h := newHarness(c)
	asked := 0
	h.env.Zone = func() (string, error) {
		asked++
		return "", errors.New(`TZ is "CET-1CEST", which is not an IANA zone name`)
	}
	f := newFakeCore(c)
	h.serve(f)
	id := seed(c, f, 1)[0]
	seeded := len(f.creates)

	c.Assert(h.fails("task", "edit", "--revision", "1", "--due", "2026-12-04", id), qt.Equals,
		"taskline: TZ is \"CET-1CEST\", which is not an IANA zone name; pass --tz, such as --tz Europe/Prague\n")
	c.Assert(h.fails("task", "add", "--due-local", "2026-12-04 14:30", "Due"), qt.Contains, "pass --tz")
	c.Assert(f.updates, qt.HasLen, 0)
	c.Assert(f.creates, qt.HasLen, seeded)
	c.Assert(asked, qt.Equals, 2)

	h.ok("task", "edit", "--revision", "1", "--due", "2026-12-04", "--tz", "UTC", id)
	h.ok("task", "edit", "--revision", "2", "--no-due", id)
	h.ok("task", "add", "Undated")
	c.Assert(asked, qt.Equals, 2, qt.Commentf("the system zone is read only for a deadline without --tz"))

	h.env.Zone = nil
	c.Assert(h.fails("task", "add", "--due", "2026-12-04", "Due"), qt.Equals,
		"taskline: the system time zone is unknown; pass --tz, such as --tz Europe/Prague\n")
}
