package local_test

import (
	"context"
	"encoding/json/jsontext"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestDeadlineMembers sends the deadline member of tasks.update absent,
// null and set, and of tasks.create absent and set: each member reaches
// the command layer as the client wrote it, for the domain to resolve.
func TestDeadlineMembers(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	var updates []domain.Patch[domain.DeadlineInput]
	fake.update = func(_ context.Context, cmd application.UpdateTask) (application.MutationResult, error) {
		updates = append(updates, cmd.Patch.Deadline)
		return application.MutationResult{Outcome: application.OutcomeUnchanged, CommandType: ipc.MethodTasksUpdate}, nil
	}
	var creates []*domain.DeadlineInput
	fake.create = func(_ context.Context, cmd application.CreateTask) (application.MutationResult, error) {
		creates = append(creates, cmd.Deadline)
		return application.MutationResult{Outcome: application.OutcomeApplied, CommandType: ipc.MethodTasksCreate}, nil
	}
	p := connect(c, newServer(c, fake))
	p.hello()

	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":1`
	for i, member := range []string{
		``,
		`,"deadline":null`,
		`,"deadline":{"kind":"none"}`,
		`,"deadline":{"kind":"datetime","local":"2026-10-25T02:30","time_zone":"Europe/Prague"}`,
		`,"deadline":{"kind":"date","date":"2026-12-04","at":"x","time_zone":"Local"}`,
		`,"deadline":{}`,
	} {
		result[ipc.MutationResult](c, p.call(i+1, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+member+`}`)))
	}
	want := []domain.Patch[domain.DeadlineInput]{
		{},
		domain.Clear[domain.DeadlineInput](),
		domain.Set(domain.DeadlineInput{Kind: domain.DeadlineNone}),
		domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDatetime, Local: "2026-10-25T02:30", TimeZone: "Europe/Prague"}),
		domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", At: "x", TimeZone: "Local"}),
		domain.Set(domain.DeadlineInput{}),
	}
	c.Assert(updates, qt.HasLen, len(want))
	for i, w := range want {
		c.Assert(updates[i], qt.Equals, w, qt.Commentf("update %d", i))
	}

	create := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","title":"T"`
	for i, member := range []string{``, `,"deadline":null`, `,"deadline":{"kind":"date","date":"2026-12-04","time_zone":"UTC"}`} {
		result[ipc.MutationResult](c, p.call(10+i, ipc.MethodTasksCreate, jsontext.Value(`{`+create+member+`}`)))
	}
	c.Assert(creates, qt.DeepEquals, []*domain.DeadlineInput{
		nil, nil, {Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "UTC"},
	})

	// A member the deadline does not have, or one of the wrong type, does
	// not decode.
	for i, member := range []string{
		`,"deadline":{"kind":"date","date":"2026-12-04","time_zone":"UTC","zone":"UTC"}`,
		`,"deadline":{"kind":"date","date":20261204,"time_zone":"UTC"}`,
		`,"deadline":"2026-12-04"`,
		`,"overdue_at":"2026-12-04T00:00:00Z"`,
	} {
		bad := p.call(20+i, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+member+`}`))
		c.Assert(code(c, bad), qt.Equals, ipc.CodeValidationFailed, qt.Commentf("%s", member))
		c.Assert(bad.Error.Message, qt.Matches, "the params do not match the method: .*", qt.Commentf("%s", member))
	}
	c.Assert(updates, qt.HasLen, 6, qt.Commentf("nothing undecodable reaches the command layer"))
}

// TestDeadlineErrorsCarryTheirCandidates: the instants a person may pick
// for a local time that a clock change repeats or skips reach the wire
// with the offset of the zone, or in UTC when that offset has seconds,
// which RFC 3339 cannot write and the JSON encoding would drop.
func TestDeadlineErrorsCarryTheirCandidates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	fake := newFake(c)
	fake.update = func(_ context.Context, cmd application.UpdateTask) (application.MutationResult, error) {
		_, _, err := task(c, 1, "").Update(cmd.Patch, at, owner(c).Principal, tz.Database{})
		return application.MutationResult{}, err
	}
	p := connect(c, newServer(c, fake))
	p.hello()
	change := `"workspace_id":"` + wsID + `","idempotency_key":"` + keyA + `","id":"` + taskA + `","expected_revision":1`
	for i, tc := range []struct {
		zone, local, reason string
		candidates          []string
	}{
		{"Europe/Prague", "2026-10-25T02:30", domain.ReasonAmbiguousTime, []string{"2026-10-25T02:30:00+02:00", "2026-10-25T02:30:00+01:00"}},
		{"Europe/Prague", "2026-03-29T02:30", domain.ReasonNonexistentTime, []string{"2026-03-29T03:00:00+02:00"}},
		{"Europe/Dublin", "1916-10-01T02:30", domain.ReasonAmbiguousTime, []string{"1916-10-01T01:55:21Z", "1916-10-01T02:30:00Z"}},
		{"Europe/Dublin", "1916-05-21T02:30", domain.ReasonNonexistentTime, []string{"1916-05-21T02:25:21Z"}},
	} {
		r := p.call(i+1, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+
			`,"deadline":{"kind":"datetime","local":"`+tc.local+`","time_zone":"`+tc.zone+`"}}`))
		c.Assert(code(c, r), qt.Equals, ipc.CodeValidationFailed)
		c.Assert(r.Error.Data.Fields, qt.HasLen, 1)
		fe := r.Error.Data.Fields[0]
		c.Assert([]string{fe.Field, fe.Reason}, qt.DeepEquals, []string{"deadline.local", tc.reason})
		var got []string
		for _, cand := range fe.Candidates {
			got = append(got, cand.Format(time.RFC3339))
		}
		c.Assert(got, qt.DeepEquals, tc.candidates)
	}
	// The other field errors have no candidates member.
	r := p.call(9, ipc.MethodTasksUpdate, jsontext.Value(`{`+change+`,"deadline":{"kind":"date","date":"2026-02-29","time_zone":"UTC"}}`))
	c.Assert(r.Error.Data.Fields, qt.DeepEquals, []ipc.FieldError{{
		Field: "deadline.date", Reason: domain.ReasonInvalidValue,
		Message: "the date 2026-02-29 does not exist or is not from 1900-01-01 to 9999-12-31",
	}})
}
