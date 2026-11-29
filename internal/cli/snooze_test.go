package cli_test

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// atTime runs test in a synctest bubble whose clock reads now. The
// commands read the time from Env.Clock, a real clock, which follows the
// bubble, so the end that --for or the default names is fixed. Time stands
// still once a core serves, since a goroutine that waits on a socket is not
// durably blocked, so the clock is set first.
func atTime(t *testing.T, now time.Time, test func(c *qt.C)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		c := qt.New(t)
		c.Assert(clock.Sleep(t.Context(), clock.Real{}, now.Sub(clock.Real{}.Now())), qt.IsNil)
		test(c)
	})
}

// noon is 11:00 in Europe/Prague, the system zone of every test.
var noon = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

// TestSnoozeTranscript runs snooze and end-snooze through the protocol
// against the fake core at a fixed time and compares what a user sees with
// testdata/snooze.golden. Run it with -update after a deliberate change of
// the output.
func TestSnoozeTranscript(t *testing.T) {
	t.Parallel()
	atTime(t, noon, func(c *qt.C) {
		h := newHarness(c)
		f := newFakeCore(c)
		h.serve(f)
		ids := seed(c, f, 2)
		a, b := ids[0], ids[1]

		script := [][]string{
			{"task", "snooze", a},
			{"task", "snooze", "--for", "2h", a},
			{"task", "end-snooze", a},
			{"task", "end-snooze", a},
			{"task", "snooze", "--until", "2026-12-04T09:00:00+01:00", "--json", b},
			{"task", "snooze", "--until", "2026-11-26T09:00:00Z", b},
			{"task", "snooze", "--until", "tomorrow", b},
			{"task", "snooze", "--until", "", b},
			{"task", "snooze", "--for", "90s", b},
			{"task", "snooze", "--for", "1h", "--until", "2026-12-04T09:00:00Z", b},
			{"task", "snooze", "--for", "1h", "7a1c0000-0000-4000-8000-0000000000ff"},
			{"task", "complete", "--revision", "1", a},
			{"task", "snooze", "--for", "1h", a},
			{"task", "end-snooze"},
		}
		matchGolden(c, "snooze.golden", h.transcript(script))
	})
}

// TestSnoozeSendsTheResolvedEnd checks the end each form of the command
// sends, at fixed times: --until as given, --for from now, and the default
// at 09:00 on the next day of the system zone, with the line on standard
// error that names it.
func TestSnoozeSendsTheResolvedEnd(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		now  time.Time
		args []string
		want string
		note string
	}{
		{"default in the morning", time.Date(2026, 11, 26, 6, 30, 0, 0, time.UTC), nil, "2026-11-27T08:00:00Z", "2026-11-27T09:00:00+01:00"},
		// 00:30 in Prague, still the evening before in UTC: the local day
		// decides.
		{
			"default after local midnight", time.Date(2026, 11, 26, 23, 30, 0, 0, time.UTC), nil,
			"2026-11-28T08:00:00Z", "2026-11-28T09:00:00+01:00",
		},
		{
			"default before the clock falls back", time.Date(2026, 10, 24, 20, 0, 0, 0, time.UTC), nil,
			"2026-10-25T08:00:00Z", "2026-10-25T09:00:00+01:00",
		},
		{"minutes", noon, []string{"--for", "45m"}, "2026-11-26T10:45:00Z", ""},
		{"days of 24 hours", time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC), []string{"--for", "3d"}, "2026-10-27T10:00:00Z", ""},
		{"until as given", noon, []string{"--until", "2026-12-04T09:00:00+01:00"}, "2026-12-04T08:00:00Z", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			atTime(t, tc.now, func(c *qt.C) {
				h := newHarness(c)
				f := newFakeCore(c)
				h.serve(f)
				id := seed(c, f, 1)[0]
				out, errOut, code := h.run(append(append([]string{"task", "snooze"}, tc.args...), id)...)
				c.Assert(code, qt.Equals, 0, qt.Commentf("%s", errOut))
				c.Assert(out, qt.Equals, id+" open, snoozed until "+tc.want+", revision 1 (applied)\n")
				c.Assert(f.snoozes, qt.HasLen, 1)
				c.Assert(f.snoozes[0].Until.UTC().Format(time.RFC3339), qt.Equals, tc.want)
				c.Assert(f.snoozes[0].ID.String(), qt.Equals, id)
				c.Assert(f.snoozes[0].Key.String(), qt.Equals, key(c, 1))
				c.Assert(f.snoozes[0].Workspace.String(), qt.Equals, wsID)
				c.Assert(f.snoozes[0].Alert.IsZero(), qt.IsTrue, qt.Commentf("the command line names no notification"))
				want := ""
				if tc.note != "" {
					want = "taskline: the snooze ends at 09:00 tomorrow in Europe/Prague, the system time zone, " + tc.note +
						"; pass --until or --for to choose another end\n"
				}
				c.Assert(errOut, qt.Equals, want)
			})
		})
	}
}

// TestSnoozeRepeatsNeedTheEndOfTheirAttempt: --for names a later end at
// each run, so a repeat under the same key must pass the --until the first
// attempt sent, which the advice of a conflict asks for.
func TestSnoozeRepeatsNeedTheEndOfTheirAttempt(t *testing.T) {
	t.Parallel()
	atTime(t, noon, func(c *qt.C) {
		h := newHarness(c)
		f := newFakeCore(c)
		h.serve(f)
		id := seed(c, f, 1)[0]
		const k = "7a1c0000-7777-4222-8333-444455556666"
		const conflict = "tasks.snooze: the idempotency key was already used for a different request (idempotency_conflict)\n"

		c.Assert(h.ok("task", "snooze", "--for", "30m", "--idempotency-key", k, id), qt.Equals,
			id+" open, snoozed until 2026-11-26T10:30:00Z, revision 1 (applied)\n")
		c.Assert(h.fails("task", "snooze", "--for", "31m", "--idempotency-key", k, id), qt.Equals,
			"taskline: to repeat an earlier attempt with this key, pass the --until it sent: "+conflict)
		c.Assert(h.fails("task", "snooze", "--until", "2026-12-01T00:00:00Z", "--idempotency-key", k, id), qt.Equals,
			"taskline: "+conflict, qt.Commentf("a given end needs no advice"))
		c.Assert(h.ok("task", "snooze", "--until", "2026-11-26T11:30:00+01:00", "--idempotency-key", k, id), qt.Equals,
			id+" open, snoozed until 2026-11-26T10:30:00Z, revision 1 (applied, replayed)\n")
		c.Assert(h.fails("task", "end-snooze", "--idempotency-key", k, id), qt.Equals,
			"taskline: tasks.end_snooze: the idempotency key was already used for a different request (idempotency_conflict)\n",
			qt.Commentf("the key names one command"))
	})
}

// TestSnoozeUnknownOutcome loses the connection after the snooze was sent.
// The repeat names the end this run sent, which a second --for or default
// would not.
func TestSnoozeUnknownOutcome(t *testing.T) {
	t.Parallel()
	atTime(t, noon, func(c *qt.C) {
		h := newHarness(c)
		ln, _ := h.listen()
		done := make(chan struct{})
		go func() {
			defer close(done)
			hangUpAfterHello(c, ln)
		}()
		c.Cleanup(func() {
			c.Check(ln.Close(), qt.IsNil)
			<-done
		})
		const id = "7a1c0000-0000-4000-8000-0000000000aa"
		c.Assert(h.fails("task", "snooze", "--for", "30m", id), qt.Matches,
			"taskline: the outcome is unknown; repeat the command with --idempotency-key "+key(c, 1)+" --until 2026-11-26T10:30:00Z: .*\n")
		c.Assert(h.fails("task", "snooze", id), qt.Matches,
			"taskline: the snooze ends at 09:00 tomorrow .*\n"+
				"taskline: the outcome is unknown; repeat the command with --idempotency-key "+key(c, 2)+" --until 2026-11-27T08:00:00Z: .*\n")
		c.Assert(h.fails("task", "end-snooze", id), qt.Matches,
			"taskline: the outcome is unknown; repeat the command with --idempotency-key "+key(c, 3)+": .*\n")
	})
}

// TestSnoozeWithoutASystemZone: the default end needs the system zone; a
// --for or an --until does not.
func TestSnoozeWithoutASystemZone(t *testing.T) {
	t.Parallel()
	atTime(t, noon, func(c *qt.C) {
		h := newHarness(c)
		h.env.Zone = func() (string, error) { return "", errors.New("no /etc/localtime") }
		f := newFakeCore(c)
		h.serve(f)
		id := seed(c, f, 1)[0]
		c.Assert(h.fails("task", "snooze", id), qt.Equals, "taskline: the system time zone is unknown, so the snooze has no "+
			"default end of 09:00 tomorrow (no /etc/localtime); pass --until or --for\n")
		c.Assert(f.snoozes, qt.HasLen, 0)
		c.Assert(h.ok("task", "snooze", "--for", "1h", id), qt.Equals, id+" open, snoozed until 2026-11-26T11:00:00Z, revision 1 (applied)\n")
		res := decode[ipc.MutationResult](c, h.ok("task", "end-snooze", "--json", id))
		c.Assert(res.Outcome, qt.Equals, ipc.Outcome("applied"))
		c.Assert(res.Task.SnoozedUntil.IsZero(), qt.IsTrue)
		c.Assert(f.unsnoozes, qt.HasLen, 1)
		c.Assert(f.unsnoozes[0].ID.String(), qt.Equals, id)
	})
}
