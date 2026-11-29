package ipc_test

import (
	"encoding/json/v2"
	"errors"
	"regexp"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestReminderConversions: a task shows its active and disabled reminders
// with their latest occurrences and its earliest snooze, and leaves out
// the reminders that alert no more; a result has a stale state only with
// the outcome stale_action.
func TestReminderConversions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	task, err := domain.CreateTask(domain.NewTask{
		ID: id(c, domain.TaskIDFrom), WorkspaceID: id(c, domain.WorkspaceIDFrom), Title: "Synthetic",
		At: at, By: id(c, domain.PrincipalIDFrom),
	})
	c.Assert(err, qt.IsNil)
	snooze := func(until time.Time) domain.Reminder {
		m, serr := domain.SnoozeReminder(id(c, domain.ReminderIDFrom), id(c, domain.OccurrenceIDFrom), task, task.Record().CreatedBy, until, at)
		c.Assert(serr, qt.IsNil)
		return m
	}
	later, sooner, ended := snooze(at.Add(2*time.Hour)), snooze(at.Add(time.Hour)), snooze(at.Add(3*time.Hour))
	ended, changed := ended.EndSnooze(at)
	c.Assert(changed, qt.IsTrue)

	got := ipc.TaskOf(application.TaskEntity{Task: task, Reminders: []domain.Reminder{later, ended, sooner}}, at)
	c.Assert(got.SnoozedUntil, qt.Equals, at.Add(time.Hour), qt.Commentf("the earliest snooze"))
	all := application.TaskEntity{Task: task, Reminders: []domain.Reminder{later, ended, sooner}}
	c.Assert(ipc.TaskOf(all, at.Add(time.Hour)).SnoozedUntil, qt.Equals, at.Add(2*time.Hour),
		qt.Commentf("a snooze that ended is not reported"))
	r := later.Record()
	c.Assert(got.Reminders, qt.DeepEquals, []ipc.Reminder{
		{
			ID: r.ID.String(), Revision: 1, RemindAt: at.Add(2 * time.Hour), State: "active", Generation: 1, BySnooze: true,
			CreatedAt: at, UpdatedAt: at,
			Occurrence: &ipc.Occurrence{
				ID: r.Current.ID.String(), Generation: 1, ActivationSeq: 1, DueAt: at.Add(2 * time.Hour),
				SnoozedUntil: at.Add(2 * time.Hour), State: "snoozed",
			},
		},
		ipc.ReminderOf(sooner),
	}, qt.Commentf("the canceled reminder is left out"))
	b, err := json.Marshal(got.Reminders[0])
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"id":"`+r.ID.String()+`","revision":1,"remind_at":"2026-11-26T12:00:00Z","state":"active",`+
		`"generation":1,"by_snooze":true,"created_at":"2026-11-26T10:00:00Z","updated_at":"2026-11-26T10:00:00Z",`+
		`"occurrence":{"id":"`+r.Current.ID.String()+`","generation":1,"activation_seq":1,"due_at":"2026-11-26T12:00:00Z",`+
		`"snoozed_until":"2026-11-26T12:00:00Z","state":"snoozed"}}`)

	bare := ipc.TaskOf(application.TaskEntity{Task: task, Reminders: []domain.Reminder{ended}}, at)
	b, err = json.Marshal(bare)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Not(qt.Contains), `"reminders"`)
	c.Assert(string(b), qt.Not(qt.Contains), `"snoozed_until"`)

	stale := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeStaleAction, CommandType: "reminders.acknowledge", Stale: "superseded",
		Entity: application.TaskEntity{Task: task},
	}, at)
	c.Assert([]any{stale.Outcome, stale.StaleState}, qt.DeepEquals, []any{ipc.Outcome("stale_action"), ipc.StaleState("superseded")})
	fresh := ipc.MutationOf(application.MutationResult{
		Outcome: application.OutcomeApplied, CommandType: "tasks.snooze", Stale: "superseded", Entity: application.TaskEntity{Task: task},
	}, at)
	c.Assert(fresh.StaleState, qt.Equals, ipc.StaleState(""), qt.Commentf("only stale_action has a stale state"))
}

// prague loads Europe/Prague, whose clock changes on 2026-03-29 and
// 2026-10-25.
func prague(c *qt.C) *time.Location {
	c.Helper()
	loc, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	return loc
}

func TestSnoozePreset(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	loc := prague(c)
	tests := []struct {
		name string
		now  time.Time
		want string
	}{
		{"morning", time.Date(2026, 11, 26, 7, 30, 0, 0, loc), "2026-11-27T09:00:00+01:00"},
		{"after nine", time.Date(2026, 11, 26, 9, 0, 1, 0, loc), "2026-11-27T09:00:00+01:00"},
		{"before midnight", time.Date(2026, 11, 26, 23, 59, 0, 0, loc), "2026-11-27T09:00:00+01:00"},
		{"end of the year", time.Date(2026, 12, 31, 12, 0, 0, 0, loc), "2027-01-01T09:00:00+01:00"},
		{"spring forward", time.Date(2026, 3, 28, 22, 0, 0, 0, loc), "2026-03-29T09:00:00+02:00"},
		{"fall back", time.Date(2026, 10, 24, 22, 0, 0, 0, loc), "2026-10-25T09:00:00+01:00"},
		// The local day decides, not the UTC one: 00:30 in Prague is the
		// evening before in UTC.
		{"just after midnight", time.Date(2026, 11, 26, 23, 30, 0, 0, time.UTC), "2026-11-28T09:00:00+01:00"},
	}
	for _, tc := range tests {
		c.Run(tc.name, func(c *qt.C) {
			c.Assert(ipc.SnoozePreset(tc.now, loc).Format(time.RFC3339), qt.Equals, tc.want)
		})
	}
}

func TestSnoozeUntil(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 10, 15, 30, 500, time.UTC)
	known := func() (*time.Location, error) { return tz.Database{}.Load("Europe/Prague") }
	unknown := func() (*time.Location, error) { return nil, errors.New("no zone") }
	given := func(s string) *string { return &s }
	tests := []struct {
		name          string
		until, forDur *string
		zone          func() (*time.Location, error)
		want          string
		field         string
	}{
		{"until as it is", given("2026-12-04T09:00:00+01:00"), nil, unknown, "2026-12-04T09:00:00+01:00", ""},
		{"until the core judges", given("tomorrow"), nil, unknown, "tomorrow", ""},
		{"minutes", nil, given("30m"), unknown, "2026-11-26T10:45:30Z", ""},
		{"hours", nil, given("2h"), unknown, "2026-11-26T12:15:30Z", ""},
		{"days of 24 hours", nil, given("3d"), unknown, "2026-11-29T10:15:30Z", ""},
		{"preset", nil, nil, known, "2026-11-27T08:00:00Z", ""},
		{"both", given("2026-12-04T09:00:00Z"), given("1h"), known, "", "for"},
		{"bad duration", nil, given("1h30m"), known, "", "for"},
		{"empty duration", nil, given(""), known, "", "for"},
		{"empty until", given(""), nil, known, "", "until"},
		{"preset without a zone", nil, nil, unknown, "", "until"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			got, err := ipc.SnoozeUntil(tc.until, tc.forDur, now, tc.zone)
			if tc.field == "" {
				c.Assert(err, qt.IsNil)
				c.Assert(got, qt.Equals, tc.want)
				return
			}
			fe, ok := errors.AsType[*domain.FieldError](err)
			c.Assert(ok, qt.IsTrue, qt.Commentf("%v", err))
			c.Assert(fe.Field, qt.Equals, tc.field)
			c.Assert(err, qt.ErrorIs, domain.ErrValidation)
		})
	}
}

func TestParseSnoozeFor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for in, want := range map[string]time.Duration{
		"1m": time.Minute, "90m": 90 * time.Minute, "2h": 2 * time.Hour, "1d": 24 * time.Hour, "9999d": 9999 * 24 * time.Hour,
		"1000m": 1000 * time.Minute,
	} {
		got, err := ipc.ParseSnoozeFor(in)
		c.Assert(err, qt.IsNil, qt.Commentf("%s", in))
		c.Assert(got, qt.Equals, want, qt.Commentf("%s", in))
	}
	for _, in := range []string{"", "m", "0m", "01h", "10000m", "1s", "1w", "1H", "-1h", "+1h", "1.5h", "1h30m", " 1h", "1h ", "1 h", "１h"} {
		_, err := ipc.ParseSnoozeFor(in)
		c.Assert(err, qt.ErrorMatches, "for: the duration must be a whole number from 1 to 9999 and m, h or d, such as 30m, 2h or 3d",
			qt.Commentf("%q", in))
	}
}

// FuzzParseSnoozeFor: the parser takes exactly what SnoozeForPattern
// matches, so the MCP input schema, which carries the pattern, refuses
// what the bridge refuses.
func FuzzParseSnoozeFor(f *testing.F) {
	for _, s := range []string{"1m", "9999d", "0h", "10000m", "1h30m", "+1h", "１h", ""} {
		f.Add(s)
	}
	pattern := regexp.MustCompile(ipc.SnoozeForPattern)
	f.Fuzz(func(t *testing.T, s string) {
		d, err := ipc.ParseSnoozeFor(s)
		if matched := pattern.MatchString(s); matched != (err == nil) {
			t.Fatalf("%q: the pattern matches %v, the parser says %v", s, matched, err)
		}
		if err == nil && (d < time.Minute || d > 9999*24*time.Hour) {
			t.Fatalf("%q: %v is out of range", s, d)
		}
	})
}
