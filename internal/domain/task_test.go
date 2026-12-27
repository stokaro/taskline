package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

var created = time.Date(2026, 11, 26, 9, 30, 0, 123456789, time.FixedZone("CET", 3600))

// fixture holds fixed synthetic identifiers.
type fixture struct {
	task      domain.TaskID
	workspace domain.WorkspaceID
	owner     domain.PrincipalID
	other     domain.PrincipalID
}

func fixed(c *qt.C) fixture {
	c.Helper()
	task, err := domain.ParseTaskID("0c7d3b4e-1f2a-4b5c-8d6e-7f8091a2b3c4")
	c.Assert(err, qt.IsNil)
	ws, err := domain.ParseWorkspaceID("1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d")
	c.Assert(err, qt.IsNil)
	owner, err := domain.ParsePrincipalID("2b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e")
	c.Assert(err, qt.IsNil)
	other, err := domain.ParsePrincipalID("3c4d5e6f-7a8b-4c9d-8e1f-2a3b4c5d6e7f")
	c.Assert(err, qt.IsNil)
	return fixture{task: task, workspace: ws, owner: owner, other: other}
}

func newTask(c *qt.C) domain.NewTask {
	c.Helper()
	f := fixed(c)
	return domain.NewTask{
		ID:          f.task,
		WorkspaceID: f.workspace,
		Title:       "  Send the synthetic report  ",
		Excerpt:     "One sentence about the report.",
		At:          created,
		By:          f.owner,
	}
}

func TestRevisionCheckExpected(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	for _, r := range []domain.Revision{1, 2, 1 << 40} {
		c.Assert(r.CheckExpected(), qt.IsNil, qt.Commentf("%d", r))
	}
	for _, r := range []domain.Revision{0, -1} {
		assertFieldError(c, r.CheckExpected(), "expected_revision", domain.ReasonInvalidValue)
	}
}

func TestCreateTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	f := fixed(c)
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	at := time.Date(2026, 11, 26, 8, 30, 0, 123456000, time.UTC)
	c.Assert(task.Record(), qt.Equals, domain.TaskRecord{
		ID:          f.task,
		WorkspaceID: f.workspace,
		Revision:    1,
		Title:       "Send the synthetic report",
		Excerpt:     "One sentence about the report.",
		Status:      domain.StatusOpen,
		Urgency:     domain.UrgencyNormal,
		CreatedAt:   at,
		CreatedBy:   f.owner,
		UpdatedAt:   at,
		UpdatedBy:   f.owner,
		// Creation is the first activation.
		ActivationSeq: 1,
		// A new task goes to Inbox with the inherited organization, the
		// first of an empty list unless the caller places it.
		SortKey:      "V",
		Organization: domain.Inherited(),
	})
	c.Assert(task.ID(), qt.Equals, f.task)
	c.Assert(task.WorkspaceID(), qt.Equals, f.workspace)
	c.Assert(task.Revision(), qt.Equals, domain.Revision(1))
	c.Assert(task.Status(), qt.Equals, domain.StatusOpen)
	c.Assert(task.Record().CreatedAt.Location(), qt.Equals, time.UTC)
}

func TestCreateTaskKeepsAnExplicitUrgency(t *testing.T) {
	t.Parallel()
	for _, u := range domain.Urgencies() {
		t.Run(string(u), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			in := newTask(c)
			in.Urgency = u
			task, err := domain.CreateTask(in)
			c.Assert(err, qt.IsNil)
			c.Assert(task.Record().Urgency, qt.Equals, u)
		})
	}
}

func TestCreateTaskRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*domain.NewTask)
		field  string
		reason string
	}{
		{"no ID", func(in *domain.NewTask) { in.ID = domain.TaskID{} }, "id", domain.ReasonRequired},
		{"no workspace", func(in *domain.NewTask) { in.WorkspaceID = domain.WorkspaceID{} }, "workspace_id", domain.ReasonRequired},
		{"no actor", func(in *domain.NewTask) { in.By = domain.PrincipalID{} }, "actor", domain.ReasonRequired},
		{"empty title", func(in *domain.NewTask) { in.Title = " " }, "title", domain.ReasonRequired},
		{"long excerpt", func(in *domain.NewTask) { in.Excerpt = strings.Repeat("a", 501) }, "excerpt", domain.ReasonTooLong},
		{"bad details", func(in *domain.NewTask) { in.Details = "\x00" }, "details", domain.ReasonInvalidText},
		{"unknown urgency", func(in *domain.NewTask) { in.Urgency = "critical" }, "urgency", domain.ReasonInvalidValue},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			in := newTask(c)
			tc.change(&in)
			task, err := domain.CreateTask(in)
			assertFieldError(c, err, tc.field, tc.reason)
			c.Assert(task, qt.Equals, domain.Task{})
		})
	}
}

// TestCreateTaskReportsEveryInvalidField: the invalid fields of one
// create are reported together, as an edit reports its members.
func TestCreateTaskReportsEveryInvalidField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newTask(c)
	in.Title, in.Excerpt, in.Details, in.Urgency = " ", strings.Repeat("a", 501), "\x00", "critical"
	task, err := domain.CreateTask(in)
	c.Assert(task, qt.Equals, domain.Task{})
	var got [][2]string
	for _, fe := range fieldErrors(err) {
		got = append(got, [2]string{fe.Field, fe.Reason})
	}
	c.Assert(got, qt.DeepEquals, [][2]string{
		{"title", domain.ReasonRequired},
		{"excerpt", domain.ReasonTooLong},
		{"details", domain.ReasonInvalidText},
		{"urgency", domain.ReasonInvalidValue},
	})
}

// restored returns a valid task in the given status.
func restored(c *qt.C, status domain.Status) domain.Task {
	c.Helper()
	task, err := domain.CreateTask(newTask(c))
	c.Assert(err, qt.IsNil)
	r := task.Record()
	r.Status = status
	r.Revision = 4
	switch status {
	case domain.StatusCompleted:
		r.CompletedAt = created.Add(time.Hour)
	case domain.StatusCanceled:
		r.CanceledAt = created.Add(time.Hour)
	case domain.StatusOpen, domain.StatusInProgress, domain.StatusWaiting:
	}
	task, err = domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	return task
}

func TestCompleteAnActiveTask(t *testing.T) {
	t.Parallel()
	for _, status := range []domain.Status{domain.StatusOpen, domain.StatusInProgress, domain.StatusWaiting} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			before := restored(c, status)
			at := created.Add(2 * time.Hour)
			other := fixed(c).other
			after, changed, err := before.Complete(at, other)
			c.Assert(err, qt.IsNil)
			c.Assert(changed, qt.IsTrue)

			want := before.Record()
			want.Status = domain.StatusCompleted
			want.Revision = 5
			want.CompletedAt = domain.Instant(at)
			want.UpdatedAt = domain.Instant(at)
			want.UpdatedBy = other
			c.Assert(after.Record(), qt.Equals, want)
			c.Assert(before.Status(), qt.Equals, status, qt.Commentf("Complete must not change the receiver"))
		})
	}
}

func TestCompleteIsANoOpWhenCompleted(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	before := restored(c, domain.StatusCompleted)
	after, changed, err := before.Complete(created.Add(3*time.Hour), fixed(c).other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsFalse)
	c.Assert(after, qt.Equals, before, qt.Commentf("a no-op keeps the revision and every field"))
}

func TestCompleteRefusesACanceledTask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	before := restored(c, domain.StatusCanceled)
	after, changed, err := before.Complete(created, fixed(c).owner)
	c.Assert(err, qt.ErrorIs, domain.ErrInvalidTransition)
	assertFieldError(c, err, "status", domain.ReasonInvalidTransition)
	c.Assert(changed, qt.IsFalse)
	c.Assert(after, qt.Equals, domain.Task{})
}

func TestCompleteNeedsAnActor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	_, changed, err := restored(c, domain.StatusOpen).Complete(created, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	c.Assert(changed, qt.IsFalse)
}

func TestRestoreTaskRejectsCorruptRecords(t *testing.T) {
	t.Parallel()
	acme := orgID(qt.New(t), 1)
	tests := []struct {
		name   string
		change func(*domain.TaskRecord)
		msg    string
	}{
		{"zero ID", func(r *domain.TaskRecord) { r.ID = domain.TaskID{} }, "id: the task ID is missing"},
		{"zero creator", func(r *domain.TaskRecord) { r.CreatedBy = domain.PrincipalID{} }, "actor: the acting principal is missing"},
		{"control character in the title", func(r *domain.TaskRecord) { r.Title = "a\x1bb" }, "title: the title contains a control character"},
		{"invalid title", func(r *domain.TaskRecord) { r.Title = "" }, "title: the title is empty"},
		{"invalid excerpt", func(r *domain.TaskRecord) { r.Excerpt = "\x00" }, "excerpt: .*"},
		{"invalid details", func(r *domain.TaskRecord) { r.Details = "\xff" }, "details: .*"},
		{"revision zero", func(r *domain.TaskRecord) { r.Revision = 0 }, "the revision 0 is below 1"},
		{"activation zero", func(r *domain.TaskRecord) { r.ActivationSeq = 0 }, "the activation sequence 0 is below 1"},
		{"activation negative", func(r *domain.TaskRecord) { r.ActivationSeq = -3 }, "the activation sequence -3 is below 1"},
		{
			"activation above the revision", func(r *domain.TaskRecord) { r.ActivationSeq = int64(r.Revision) + 1 },
			"the activation sequence 5 is above the revision 4",
		},
		{"unknown status", func(r *domain.TaskRecord) { r.Status = "done" }, `unknown status "done"`},
		{"unknown urgency", func(r *domain.TaskRecord) { r.Urgency = "" }, `unknown urgency ""`},
		{"zero updater", func(r *domain.TaskRecord) { r.UpdatedBy = domain.PrincipalID{} }, "the updating principal is missing"},
		{"no creation time", func(r *domain.TaskRecord) { r.CreatedAt = time.Time{} }, "a creation or update time is missing"},
		{"no update time", func(r *domain.TaskRecord) { r.UpdatedAt = time.Time{} }, "a creation or update time is missing"},
		{"open with completion time", func(r *domain.TaskRecord) { r.CompletedAt = created }, "the completion time .*"},
		{"completed without completion time", func(r *domain.TaskRecord) { r.Status = domain.StatusCompleted }, "the completion time .*"},
		{"open with cancel time", func(r *domain.TaskRecord) { r.CanceledAt = created }, "the cancel time .*"},
		{"canceled without cancel time", func(r *domain.TaskRecord) { r.Status = domain.StatusCanceled }, "the cancel time .*"},
		{
			"invalid sort key", func(r *domain.TaskRecord) { r.SortKey = "a-b" },
			`the sort key "a-b" has a character other than 0-9, A-Z and a-z`,
		},
		{
			"inherited organization with an ID", func(r *domain.TaskRecord) {
				r.Organization = domain.TaskOrganization{Assignment: domain.AssignmentInherited, ID: acme}
			},
			"organization_id: an inherited assignment names no organization",
		},
		{
			"no organization assignment", func(r *domain.TaskRecord) { r.Organization = domain.TaskOrganization{} },
			`organization_assignment: the organization assignment must be inherited or explicit, not ""`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			r := restored(c, domain.StatusOpen).Record()
			tc.change(&r)
			task, err := domain.RestoreTask(r)
			c.Assert(err, qt.ErrorIs, domain.ErrCorruptRecord)
			c.Assert(err, qt.ErrorMatches, "restore task [-0-9a-f]*: "+tc.msg)
			c.Assert(task, qt.Equals, domain.Task{})
			// A corrupt record is not the caller's mistake: nothing in the
			// chain may look like a validation failure.
			c.Assert(err, qt.Not(qt.ErrorIs), domain.ErrValidation)
			_, isField := errors.AsType[*domain.FieldError](err)
			c.Assert(isField, qt.IsFalse)
		})
	}
}

// TestRestoreTaskWithoutASortKey restores a record without a sort key, as
// a receipt result stored before tasks had a manual order holds one.
func TestRestoreTaskWithoutASortKey(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r := restored(c, domain.StatusOpen).Record()
	c.Assert(r.SortKey, qt.Not(qt.Equals), domain.SortKey(""))
	r.SortKey = ""
	task, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	c.Assert(task.SortKey(), qt.Equals, domain.SortKey(""))
}

// TestRestoreTaskKeepsStoredTitles reads titles that this build would
// trim or refuse on input, as a build with other Unicode tables may have
// stored them: a stored title is not normalized again.
func TestRestoreTaskKeepsStoredTitles(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, title := range []string{" x ", "\u200b", "\u0378", "a\u2028b", strings.Repeat("é", domain.MaxTitleLength)} {
		r := restored(c, domain.StatusOpen).Record()
		r.Title = title
		task, err := domain.RestoreTask(r)
		c.Assert(err, qt.IsNil, qt.Commentf("%q", title))
		c.Assert(task.Record().Title, qt.Equals, title)
	}
	r := restored(c, domain.StatusOpen).Record()
	r.Title = strings.Repeat("é", domain.MaxTitleLength+1)
	_, err := domain.RestoreTask(r)
	c.Assert(err, qt.ErrorMatches, "restore task [-0-9a-f]*: title: the title has 201 characters; the limit is 200")
	r.Title = "\xff"
	_, err = domain.RestoreTask(r)
	c.Assert(err, qt.ErrorMatches, "restore task [-0-9a-f]*: title: the title is not valid UTF-8")
}

func TestRestoreTaskNormalizesInstants(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	r := restored(c, domain.StatusCompleted).Record()
	local := time.Date(2026, 11, 26, 12, 0, 0, 999, time.FixedZone("X", 7200))
	r.CreatedAt, r.UpdatedAt, r.CompletedAt, r.ArchivedAt, r.DeletedAt = local, local, local, local, local
	task, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	want := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	got := task.Record()
	c.Assert(got.CreatedAt, qt.Equals, want)
	c.Assert(got.UpdatedAt, qt.Equals, want)
	c.Assert(got.CompletedAt, qt.Equals, want)
	c.Assert(got.ArchivedAt, qt.Equals, want)
	c.Assert(got.DeletedAt, qt.Equals, want)
	c.Assert(got.CanceledAt.IsZero(), qt.IsTrue)
}

func TestStatusAndUrgencySets(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var active []domain.Status
	for _, s := range domain.Statuses() {
		c.Assert(s.Valid(), qt.IsTrue, qt.Commentf("%s", s))
		if s.Active() {
			active = append(active, s)
		}
	}
	c.Assert(domain.Statuses(), qt.DeepEquals, []domain.Status{"open", "in_progress", "waiting", "completed", domain.StatusCanceled})
	c.Assert(active, qt.DeepEquals, []domain.Status{domain.StatusOpen, domain.StatusInProgress, domain.StatusWaiting})
	for _, s := range []domain.Status{"", "done", "OPEN"} {
		c.Assert(s.Valid(), qt.IsFalse, qt.Commentf("%q", s))
		c.Assert(s.Active(), qt.IsFalse, qt.Commentf("%q", s))
	}
	c.Assert(domain.Urgencies(), qt.DeepEquals, []domain.Urgency{"low", "normal", "high", "urgent"})
	for _, u := range []domain.Urgency{"", "Normal", "critical"} {
		c.Assert(u.Valid(), qt.IsFalse, qt.Commentf("%q", u))
	}
	c.Assert(domain.Revision(42).String(), qt.Equals, "42")
}

// genRecord draws a valid task record in any status.
func genRecord(t *rapid.T) domain.TaskRecord {
	draw := func(label string) uuid.UUID {
		var u uuid.UUID
		copy(u[:], rapid.SliceOfN(rapid.Byte(), 16, 16).Draw(t, label))
		u[6] = u[6]&0x0f | 0x40
		u[8] = u[8]&0x3f | 0x80
		return u
	}
	id, err := domain.TaskIDFrom(draw("id"))
	if err != nil {
		t.Skip(err)
	}
	ws, err := domain.WorkspaceIDFrom(draw("workspace"))
	if err != nil {
		t.Skip(err)
	}
	by, err := domain.PrincipalIDFrom(draw("by"))
	if err != nil {
		t.Skip(err)
	}
	at := time.Unix(rapid.Int64Range(1, 4_000_000_000).Draw(t, "at"), 0).UTC()
	revision := rapid.Int64Range(1, 1_000_000).Draw(t, "revision")
	r := domain.TaskRecord{
		ID:          id,
		WorkspaceID: ws,
		Revision:    domain.Revision(revision),
		Title:       rapid.StringMatching(`[a-zA-Zа-яё0-9]( ?[a-zA-Zа-яё0-9]){0,40}`).Draw(t, "title"),
		Excerpt:     rapid.StringMatching(`[a-z .\n]{0,40}`).Draw(t, "excerpt"),
		Status:      rapid.SampledFrom(domain.Statuses()).Draw(t, "status"),
		Urgency:     rapid.SampledFrom(domain.Urgencies()).Draw(t, "urgency"),
		CreatedAt:   at,
		CreatedBy:   by,
		UpdatedAt:   at,
		UpdatedBy:   by,

		ActivationSeq: rapid.Int64Range(1, min(revision, 1_000)).Draw(t, "activation"),
		SortKey:       domain.SortKey(rapid.StringMatching(`[0-9A-Za-z]{0,6}[1-9A-Za-z]`).Draw(t, "sort key")),
		Organization:  domain.Inherited(),
	}
	switch r.Status {
	case domain.StatusCompleted:
		r.CompletedAt = at
	case domain.StatusCanceled:
		r.CanceledAt = at
	case domain.StatusOpen, domain.StatusInProgress, domain.StatusWaiting:
	}
	return r
}

func TestTaskInvariants(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		r := genRecord(t)
		task, err := domain.RestoreTask(r)
		if err != nil {
			t.Fatalf("RestoreTask of a valid record: %v", err)
		}
		if task.Record() != r {
			t.Fatalf("RestoreTask changed a normalized record")
		}

		steps := rapid.IntRange(1, 5).Draw(t, "steps")
		for i := range steps {
			at := r.UpdatedAt.Add(time.Duration(rapid.Int64Range(0, 1e15).Draw(t, "delay")))
			next, changed, err := task.Complete(at, r.CreatedBy)
			if task.Status() == domain.StatusCanceled {
				if err == nil {
					t.Fatalf("step %d completed a task in status %s", i, task.Status())
				}
				return
			}
			checkCompletion(t, i, task, next, changed, err)
			task = next
		}
	})
}

// checkCompletion checks one Complete step on a task that may be completed.
func checkCompletion(t *rapid.T, i int, prev, next domain.Task, changed bool, err error) {
	switch {
	case err != nil:
		t.Fatalf("step %d: %v", i, err)
	case changed != prev.Status().Active():
		t.Fatalf("step %d: changed=%v for status %s", i, changed, prev.Status())
	case changed && next.Revision() != prev.Revision()+1:
		t.Fatalf("step %d: a change moved the revision from %d to %d", i, prev.Revision(), next.Revision())
	case !changed && next != prev:
		t.Fatalf("step %d: a no-op changed the task", i)
	}
	// Every reachable task survives a round trip through its record.
	back, err := domain.RestoreTask(next.Record())
	if err != nil || back != next {
		t.Fatalf("step %d: round trip failed: %v", i, err)
	}
	if next.Status() != domain.StatusCompleted || next.Record().CompletedAt.IsZero() {
		t.Fatalf("step %d: Complete left status %s", i, next.Status())
	}
}

func TestATaskStaysInTheWorkspaceOfItsGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newTask(c)
	in.Group = newGroup(c, 1, domain.Group{}, "Elsewhere", "a1")
	in.WorkspaceID = parsed(c, domain.ParseWorkspaceID)
	_, err := domain.CreateTask(in)
	c.Assert(err, qt.ErrorMatches, "the group "+in.Group.ID().String()+" is in another workspace")
}
