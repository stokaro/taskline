package domain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"pgregory.net/rapid"

	"github.com/stokaro/taskline/internal/domain"
)

func TestPatch(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	var keep domain.Patch[string]
	v, ok := keep.Value()
	c.Assert(keep.IsZero() && !keep.Cleared() && !ok && v == "", qt.IsTrue)

	set := domain.Set("x")
	v, ok = set.Value()
	c.Assert(!set.IsZero() && !set.Cleared() && ok && v == "x", qt.IsTrue)

	cleared := domain.Clear[string]()
	v, ok = cleared.Value()
	c.Assert(!cleared.IsZero() && cleared.Cleared() && !ok && v == "", qt.IsTrue)

	empty := domain.Set("")
	_, ok = empty.Value()
	c.Assert(ok && !empty.Cleared(), qt.IsTrue, qt.Commentf("setting the zero value is not clearing"))
}

// edited returns a task at revision 4 with every editable field set.
func edited(c *qt.C) domain.Task {
	c.Helper()
	r := restored(c, domain.StatusOpen).Record()
	r.Details, r.Urgency, r.Pinned = "Some details.", domain.UrgencyHigh, true
	task, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	return task
}

func TestUpdate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		patch  domain.TaskPatch
		change func(*domain.TaskRecord)
		fields []string
	}{
		{
			"title",
			domain.TaskPatch{Title: domain.Set("  A new title ")},
			func(r *domain.TaskRecord) { r.Title = "A new title" },
			[]string{"title"},
		},
		{
			"clear excerpt",
			domain.TaskPatch{Excerpt: domain.Clear[string]()},
			func(r *domain.TaskRecord) { r.Excerpt = "" },
			[]string{"excerpt"},
		},
		{
			"excerpt",
			domain.TaskPatch{Excerpt: domain.Set(" Kept as given. ")},
			func(r *domain.TaskRecord) { r.Excerpt = " Kept as given. " },
			[]string{"excerpt"},
		},
		{
			"clear details",
			domain.TaskPatch{Details: domain.Clear[string]()},
			func(r *domain.TaskRecord) { r.Details = "" },
			[]string{"details"},
		},
		{
			"empty details",
			domain.TaskPatch{Details: domain.Set("")},
			func(r *domain.TaskRecord) { r.Details = "" },
			[]string{"details"},
		},
		{
			"urgency",
			domain.TaskPatch{Urgency: domain.Set(domain.UrgencyLow)},
			func(r *domain.TaskRecord) { r.Urgency = domain.UrgencyLow },
			[]string{"urgency"},
		},
		{
			"unpin",
			domain.TaskPatch{Pinned: domain.Set(false)},
			func(r *domain.TaskRecord) { r.Pinned = false },
			[]string{"pinned"},
		},
		{
			"several",
			domain.TaskPatch{
				Title: domain.Set("Other"), Details: domain.Set("New details."), Urgency: domain.Set(domain.UrgencyUrgent),
				Pinned: domain.Set(true),
			},
			func(r *domain.TaskRecord) {
				r.Title, r.Details, r.Urgency = "Other", "New details.", domain.UrgencyUrgent
			},
			[]string{"title", "details", "urgency"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			before := edited(c)
			at := created.Add(5 * time.Hour)
			by := fixed(c).other
			after, fields, err := before.Update(tc.patch, at, by, zones)
			c.Assert(err, qt.IsNil)
			c.Assert(fields, qt.DeepEquals, tc.fields)
			want := before.Record()
			tc.change(&want)
			want.Revision = 5
			want.UpdatedAt, want.UpdatedBy = domain.Instant(at), by
			c.Assert(after.Record(), qt.Equals, want)
			c.Assert(before.Revision(), qt.Equals, domain.Revision(4), qt.Commentf("Update must not change the receiver"))
			back, err := domain.RestoreTask(after.Record())
			c.Assert(err, qt.IsNil)
			c.Assert(back, qt.Equals, after)
		})
	}
}

// TestUpdateKeepsEqualValues sends patches whose values equal the task's:
// nothing changes, not even the revision, so a repeated edit is not an
// edit.
func TestUpdateKeepsEqualValues(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	before := edited(c)
	r := before.Record()
	for _, p := range []domain.TaskPatch{
		{},
		{Title: domain.Set(" " + r.Title + " ")},
		{
			Title: domain.Set(r.Title), Excerpt: domain.Set(r.Excerpt), Details: domain.Set(r.Details),
			Urgency: domain.Set(r.Urgency), Pinned: domain.Set(true),
		},
	} {
		after, fields, err := before.Update(p, created.Add(time.Hour), fixed(c).other, zones)
		c.Assert(err, qt.IsNil)
		c.Assert(fields, qt.IsNil)
		c.Assert(after, qt.Equals, before)
	}
	cleared, err := domain.RestoreTask(func() domain.TaskRecord { r := r; r.Excerpt, r.Details = "", ""; return r }())
	c.Assert(err, qt.IsNil)
	after, fields, err := cleared.Update(domain.TaskPatch{Excerpt: domain.Clear[string](), Details: domain.Clear[string]()},
		created.Add(time.Hour), fixed(c).other, zones)
	c.Assert(err, qt.IsNil)
	c.Assert(fields, qt.IsNil, qt.Commentf("clearing an empty field is no change"))
	c.Assert(after, qt.Equals, cleared)
}

func TestUpdateRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		patch  domain.TaskPatch
		field  string
		reason string
	}{
		{"clear title", domain.TaskPatch{Title: domain.Clear[string]()}, "title", domain.ReasonRequired},
		{"empty title", domain.TaskPatch{Title: domain.Set("  ")}, "title", domain.ReasonRequired},
		{"long excerpt", domain.TaskPatch{Excerpt: domain.Set(strings.Repeat("a", 501))}, "excerpt", domain.ReasonTooLong},
		{"bad details", domain.TaskPatch{Details: domain.Set("\x00")}, "details", domain.ReasonInvalidText},
		{"clear urgency", domain.TaskPatch{Urgency: domain.Clear[domain.Urgency]()}, "urgency", domain.ReasonRequired},
		{"empty urgency", domain.TaskPatch{Urgency: domain.Set(domain.Urgency(""))}, "urgency", domain.ReasonInvalidValue},
		{"unknown urgency", domain.TaskPatch{Urgency: domain.Set(domain.Urgency("critical"))}, "urgency", domain.ReasonInvalidValue},
		{"clear pin", domain.TaskPatch{Pinned: domain.Clear[bool]()}, "pinned", domain.ReasonRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			after, fields, err := edited(c).Update(tc.patch, created.Add(time.Hour), fixed(c).other, zones)
			assertFieldError(c, err, tc.field, tc.reason)
			c.Assert(after, qt.Equals, domain.Task{})
			c.Assert(fields, qt.IsNil)
		})
	}
}

// TestUpdateReportsEveryInvalidField checks that the field errors of one
// patch are joined, so a client fixes them in one round, and that the
// valid fields of a failing patch change nothing.
func TestUpdateReportsEveryInvalidField(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	before := edited(c)
	after, fields, err := before.Update(domain.TaskPatch{
		Title: domain.Clear[string](), Excerpt: domain.Set(strings.Repeat("b", 501)), Details: domain.Set("Fine."),
		Urgency: domain.Set(domain.Urgency("soon")), Pinned: domain.Clear[bool](),
	}, created.Add(time.Hour), fixed(c).other, zones)
	c.Assert(err, qt.ErrorIs, domain.ErrValidation)
	c.Assert(after, qt.Equals, domain.Task{})
	c.Assert(fields, qt.IsNil)
	c.Assert(fieldsOf(err), qt.DeepEquals, []string{"title", "excerpt", "urgency", "pinned"})
	c.Assert(before, qt.Equals, edited(c))
}

// TestTaskPatchCheck checks a patch without a task: it reports what Update
// reports for the same patch, every invalid member at once, and a failure
// that is not invalid input alone.
func TestTaskPatchCheck(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	prague := domain.DeadlineInput{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"}
	for _, p := range []domain.TaskPatch{
		{},
		{
			Title: domain.Set("Other"), Excerpt: domain.Clear[string](), Details: domain.Set(""),
			Urgency: domain.Set(domain.UrgencyLow), Pinned: domain.Set(false), Deadline: domain.Set(prague),
		},
		{Deadline: domain.Clear[domain.DeadlineInput]()},
	} {
		c.Assert(p.Check(zones), qt.IsNil, qt.Commentf("%+v", p))
	}

	bad := domain.TaskPatch{
		Title: domain.Clear[string](), Details: domain.Set("\x00"), Urgency: domain.Set(domain.Urgency("soon")),
		Pinned: domain.Clear[bool](), Deadline: domain.Set(domain.DeadlineInput{Kind: domain.DeadlineDate, TimeZone: "Mars/Base"}),
	}
	err := bad.Check(zones)
	got := map[string]string{}
	for _, fe := range fieldErrors(err) {
		got[fe.Field] = fe.Reason
	}
	c.Assert(got, qt.DeepEquals, map[string]string{
		"title": domain.ReasonRequired, "details": domain.ReasonInvalidText, "urgency": domain.ReasonInvalidValue,
		"pinned": domain.ReasonRequired, "deadline.date": domain.ReasonRequired, "deadline.time_zone": domain.ReasonInvalidValue,
	})
	_, _, updateErr := edited(c).Update(bad, created.Add(time.Hour), fixed(c).other, zones)
	c.Assert(updateErr, qt.IsNotNil)
	c.Assert(updateErr.Error(), qt.Equals, err.Error(), qt.Commentf("Check and Update report the same errors"))

	// Without a zone database a deadline cannot be checked, and that
	// failure is not reported as one more invalid member.
	err = domain.TaskPatch{Title: domain.Clear[string](), Deadline: domain.Set(prague)}.Check(nil)
	c.Assert(err, qt.IsNotNil)
	c.Assert(errors.Is(err, domain.ErrValidation), qt.IsFalse, qt.Commentf("%v", err))
}

// fieldsOf returns the fields of the joined field errors in err.
func fieldsOf(err error) []string {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return nil
	}
	var out []string
	for _, e := range joined.Unwrap() {
		if fe, ok := errors.AsType[*domain.FieldError](e); ok {
			out = append(out, fe.Field)
		}
	}
	return out
}

func TestUpdateRefusesADeletedTaskAndNoActor(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	r := edited(c).Record()
	r.DeletedAt = created.Add(time.Hour)
	deleted, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	for _, p := range []domain.TaskPatch{{}, {Title: domain.Set("Other")}} {
		after, fields, refused := deleted.Update(p, created.Add(2*time.Hour), fixed(c).other, zones)
		c.Assert(refused, qt.ErrorIs, domain.ErrDeleted)
		assertFieldError(c, refused, "id", domain.ReasonDeleted)
		c.Assert(after == domain.Task{} && fields == nil, qt.IsTrue)
	}
	// The task is checked first, as for a lifecycle command
	// (docs/api-and-mcp.md): an invalid field does not hide the deletion.
	invalid := domain.TaskPatch{Title: domain.Clear[string](), Urgency: domain.Set(domain.Urgency("soon"))}
	_, _, err = deleted.Update(invalid, created.Add(2*time.Hour), fixed(c).other, zones)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	assertFieldError(c, err, "id", domain.ReasonDeleted)

	after, fields, err := edited(c).Update(domain.TaskPatch{Title: domain.Set("Other")}, created, domain.PrincipalID{}, zones)
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	c.Assert(after == domain.Task{} && fields == nil, qt.IsTrue)
}

// TestUpdateEditsArchivedAndTerminalTasks: only deletion stops edits.
func TestUpdateEditsArchivedAndTerminalTasks(t *testing.T) {
	t.Parallel()
	for _, s := range states() {
		if s.deleted {
			continue
		}
		c := qt.New(t)
		before := inState(c, s)
		after, fields, err := before.Update(domain.TaskPatch{Pinned: domain.Set(true)}, created.Add(6*time.Hour), fixed(c).other, zones)
		c.Assert(err, qt.IsNil)
		c.Assert(fields, qt.DeepEquals, []string{"pinned"})
		c.Assert(after.Status(), qt.Equals, s.status)
		c.Assert(after.Archived(), qt.Equals, s.archived)
		c.Assert(after.ActivationSeq(), qt.Equals, before.ActivationSeq(), qt.Commentf("an edit is not an activation"))
	}
}

func TestCreateTaskKeepsThePin(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	in := newTask(c)
	in.Pinned = true
	task, err := domain.CreateTask(in)
	c.Assert(err, qt.IsNil)
	c.Assert(task.Pinned(), qt.IsTrue)
	c.Assert(task.Record().Pinned, qt.IsTrue)
	in.Pinned = false
	task, err = domain.CreateTask(in)
	c.Assert(err, qt.IsNil)
	c.Assert(task.Pinned(), qt.IsFalse)
}

// editable is the model of the fields a patch writes.
type editable struct {
	title, excerpt, details string
	urgency                 domain.Urgency
	pinned                  bool
	deadline                domain.Deadline
}

func editableOf(t domain.Task) editable {
	r := t.Record()
	return editable{r.Title, r.Excerpt, r.Details, r.Urgency, r.Pinned, r.Deadline}
}

// deadlineOr is keepOr for a deadline: cleared is none, and a value is
// resolved, which may fail.
func deadlineOr(d domain.Deadline, p domain.Patch[domain.DeadlineInput]) (domain.Deadline, bool) {
	if p.Cleared() {
		return domain.Deadline{}, true
	}
	in, ok := p.Value()
	if !ok {
		return d, true
	}
	next, err := in.Resolve(zones)
	return next, err == nil
}

// drawPatch draws one field of a patch: kept, cleared, or set to one of
// the values.
func drawPatch[T any](t *rapid.T, name string, values []T) domain.Patch[T] {
	switch rapid.IntRange(0, 2).Draw(t, name+" op") {
	case 0:
		return domain.Patch[T]{}
	case 1:
		return domain.Clear[T]()
	}
	return domain.Set(rapid.SampledFrom(values).Draw(t, name))
}

// expectUpdate is the patch rule of docs/architecture.md written out on
// the model: omitted keeps, null clears where the field has an empty
// value, and a value sets. It reports the fields a valid patch changes,
// or ok false when the patch is invalid.
func expectUpdate(m editable, p domain.TaskPatch) (next editable, fields []string, ok bool) {
	next = editable{
		title:   strings.TrimSpace(keepOr(m.title, p.Title)),
		excerpt: clearOr(m.excerpt, p.Excerpt),
		details: clearOr(m.details, p.Details),
		urgency: keepOr(m.urgency, p.Urgency),
		pinned:  keepOr(m.pinned, p.Pinned),
	}
	deadline, deadlineOK := deadlineOr(m.deadline, p.Deadline)
	next.deadline = deadline
	// The model's own values are valid, so only a value the patch wrote
	// can be invalid.
	if next.title == "" || len(next.excerpt) > domain.MaxExcerptLength || !slices.Contains(domain.Urgencies(), next.urgency) ||
		p.Title.Cleared() || p.Urgency.Cleared() || p.Pinned.Cleared() || !deadlineOK {
		return m, nil, false
	}
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"title", next.title != m.title},
		{"excerpt", next.excerpt != m.excerpt},
		{"details", next.details != m.details},
		{"urgency", next.urgency != m.urgency},
		{"pinned", next.pinned != m.pinned},
		{"deadline", next.deadline != m.deadline},
	} {
		if f.changed {
			fields = append(fields, f.name)
		}
	}
	return next, fields, true
}

// keepOr returns the value p sets, or v.
func keepOr[T any](v T, p domain.Patch[T]) T {
	if set, ok := p.Value(); ok {
		return set
	}
	return v
}

// clearOr is keepOr for text that clears to empty.
func clearOr(v string, p domain.Patch[string]) string {
	if p.Cleared() {
		return ""
	}
	return keepOr(v, p)
}

// TestUpdateMachine runs random patches against the model: a valid patch
// changes exactly the fields it names with a value that differs, an
// invalid one changes nothing, and the urgency and the pin change only
// when a patch sets them.
func TestUpdateMachine(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(t *rapid.T) {
		task, err := domain.RestoreTask(genRecord(t))
		if err != nil {
			t.Fatalf("restore: %v", err)
		}
		for i := range rapid.IntRange(1, 8).Draw(t, "steps") {
			task = updateStep(t, i, task, drawTaskPatch(t))
		}
	})
}

func drawTaskPatch(t *rapid.T) domain.TaskPatch {
	return domain.TaskPatch{
		Title:   drawPatch(t, "title", []string{"Plan", " Plan ", "Review", " ", "Ship it"}),
		Excerpt: drawPatch(t, "excerpt", []string{"", "Short.", "Other.", strings.Repeat("e", domain.MaxExcerptLength+1)}),
		Details: drawPatch(t, "details", []string{"", "Long text.", "Other text."}),
		Urgency: drawPatch(t, "urgency", append(domain.Urgencies(), "", "later")),
		Pinned:  drawPatch(t, "pinned", []bool{false, true}),
		Deadline: drawPatch(t, "deadline", []domain.DeadlineInput{
			{Kind: domain.DeadlineNone},
			{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Europe/Prague"},
			{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Asia/Kolkata"},
			{Kind: domain.DeadlineDatetime, At: "2026-12-04T13:30:00+01:00", TimeZone: "Europe/Prague"},
			{Kind: domain.DeadlineDatetime, Local: "2026-12-04T14:30", TimeZone: "Europe/Prague"},
			{Kind: domain.DeadlineDatetime, Local: "2026-10-25T02:30", TimeZone: "Europe/Prague"},
			{Kind: domain.DeadlineDate, Date: "2026-02-29", TimeZone: "Europe/Prague"},
			{Kind: domain.DeadlineDate, Date: "2026-12-04", TimeZone: "Local"},
			{},
		}),
	}
}

// updateStep applies p to the task, checks the answer against the model
// and returns the task the step leaves.
func updateStep(t *rapid.T, i int, task domain.Task, p domain.TaskPatch) domain.Task {
	want, wantFields, ok := expectUpdate(editableOf(task), p)
	next, fields, err := task.Update(p, task.Record().UpdatedAt.Add(time.Minute), task.Record().CreatedBy, zones)
	if !ok {
		if err == nil || !errors.Is(err, domain.ErrValidation) || next != (domain.Task{}) || fields != nil {
			t.Fatalf("step %d: an invalid patch %+v gave %v, %v", i, p, fields, err)
		}
		return task
	}
	switch {
	case err != nil:
		t.Fatalf("step %d: a valid patch %+v failed: %v", i, p, err)
	case !slices.Equal(fields, wantFields) || editableOf(next) != want:
		t.Fatalf("step %d: patch %+v changed %v to %+v, want %v to %+v", i, p, fields, editableOf(next), wantFields, want)
	case len(fields) == 0 && next != task:
		t.Fatalf("step %d: an unchanged task differs", i)
	case len(fields) > 0 && next.Revision() != task.Revision()+1:
		t.Fatalf("step %d: a change moved the revision from %d to %d", i, task.Revision(), next.Revision())
	}
	if back, err := domain.RestoreTask(next.Record()); err != nil || back != next {
		t.Fatalf("step %d: round trip failed: %v", i, err)
	}
	return next
}
