package ipc_test

import (
	"encoding/json/v2"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// TestDeadlineConversions renders each kind of deadline as reads return
// it: always a deadline object, and the derived overdue_at only when the
// task has a deadline.
func TestDeadlineConversions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   ipc.DeadlineSpec
		wire string
	}{
		{"none", ipc.DeadlineSpec{Kind: "none"}, `"deadline":{"kind":"none"},"created_at"`},
		{
			"date",
			ipc.DeadlineSpec{Kind: "date", Date: "2026-12-04", TimeZone: "Europe/Prague"},
			`"deadline":{"kind":"date","date":"2026-12-04","time_zone":"Europe/Prague"},"overdue_at":"2026-12-04T23:00:00Z","created_at"`,
		},
		{
			"datetime",
			ipc.DeadlineSpec{Kind: "datetime", At: "2026-12-04T14:30:00.5+05:30", TimeZone: "Asia/Kolkata"},
			`"deadline":{"kind":"datetime","at":"2026-12-04T09:00:00.5Z","time_zone":"Asia/Kolkata"},` +
				`"overdue_at":"2026-12-04T09:00:00.5Z","created_at"`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			in := ipc.InputOf(tc.in)
			c.Assert(in, qt.Equals, domain.DeadlineInput{
				Kind: domain.DeadlineKind(tc.in.Kind), Date: tc.in.Date, At: tc.in.At, Local: tc.in.Local, TimeZone: tc.in.TimeZone,
			})
			d, err := in.Resolve(tz.Database{})
			c.Assert(err, qt.IsNil)
			rec := domain.TaskRecord{
				ID: id(c, domain.TaskIDFrom), WorkspaceID: id(c, domain.WorkspaceIDFrom), Revision: 1, Title: "Due",
				Status: domain.StatusOpen, Urgency: domain.UrgencyNormal, Deadline: d, ActivationSeq: 1,
				SortKey: "V", Organization: domain.Inherited(),
				CreatedAt: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), CreatedBy: id(c, domain.PrincipalIDFrom),
				UpdatedAt: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), UpdatedBy: id(c, domain.PrincipalIDFrom),
			}
			task, err := domain.RestoreTask(rec)
			c.Assert(err, qt.IsNil)
			s := ipc.SummaryOf(application.TaskEntity{Task: task})
			c.Assert(s.Deadline, qt.Equals, ipc.DeadlineOf(d))
			c.Assert(s.OverdueAt, qt.Equals, d.OverdueAt())
			b, err := json.Marshal(s)
			c.Assert(err, qt.IsNil)
			c.Assert(string(b), qt.Contains, `"pinned":false,`+tc.wire)
		})
	}
}

// TestFieldErrorCandidates: candidates encode with the offset of their
// zone, and a field error without any leaves the member out.
func TestFieldErrorCandidates(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	prague, err := tz.Database{}.Load("Europe/Prague")
	c.Assert(err, qt.IsNil)
	fe := ipc.FieldError{
		Field: "deadline.local", Reason: domain.ReasonAmbiguousTime, Message: "m",
		Candidates: []time.Time{
			time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC).In(prague), time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC).In(prague),
		},
	}
	b, err := json.Marshal(fe)
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"field":"deadline.local","reason":"ambiguous_time","message":"m",`+
		`"candidates":["2026-10-25T02:30:00+02:00","2026-10-25T02:30:00+01:00"]}`)
	b, err = json.Marshal(ipc.FieldError{Field: "title", Reason: "required", Message: "m"})
	c.Assert(err, qt.IsNil)
	c.Assert(string(b), qt.Equals, `{"field":"title","reason":"required","message":"m"}`)
}
