package domain_test

import (
	"strings"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/domain"
)

func TestCheckResumeNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	for _, ok := range []string{"", "Stopped at step 3.\n\tNext:\r\nship it", strings.Repeat("ё", domain.MaxResumeNoteLength)} {
		c.Assert(domain.CheckResumeNote(ok), qt.IsNil, qt.Commentf("%q", ok))
	}
	assertFieldError(c, domain.CheckResumeNote(strings.Repeat("ё", domain.MaxResumeNoteLength+1)),
		domain.FieldResumeNote, domain.ReasonTooLong)
	assertFieldError(c, domain.CheckResumeNote("bell \a"), domain.FieldResumeNote, domain.ReasonInvalidText)
	assertFieldError(c, domain.CheckResumeNote("bad \xff"), domain.FieldResumeNote, domain.ReasonInvalidText)
}

// parkedRecord is r with the bookkeeping of a park undone, so that a test
// can check that parking changed nothing else.
func parkedRecord(r, before domain.TaskRecord) domain.TaskRecord {
	r.Revision, r.UpdatedAt, r.UpdatedBy, r.Resume = before.Revision, before.UpdatedAt, before.UpdatedBy, before.Resume
	return r
}

func TestParkATask(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	at := created.Add(2 * time.Hour)

	for _, status := range domain.Statuses() {
		task := restored(c, status)
		next, changed, err := task.Park("Stopped at the totals; check the March column next", at, f.other)
		c.Assert(err, qt.IsNil)
		c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
		r := next.Record()
		c.Assert(r.Revision, qt.Equals, task.Revision()+1)
		c.Assert(r.UpdatedAt, qt.Equals, domain.Instant(at))
		c.Assert(r.UpdatedBy, qt.Equals, f.other)
		c.Assert(next.Resume(), qt.Equals, domain.ResumeNote{
			Text: "Stopped at the totals; check the March column next", UpdatedAt: domain.Instant(at),
		})
		c.Assert(parkedRecord(r, task.Record()), qt.Equals, task.Record(), qt.Commentf("parking a %s task changes only the note", status))
	}

	task := restored(c, domain.StatusInProgress)
	first, _, err := task.Park("first", at, f.owner)
	c.Assert(err, qt.IsNil)

	same, changed, err := first.Park("first", at.Add(time.Hour), f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, first, qt.Commentf("the same note again changes nothing, not even its time"))

	// Another note at the same instant keeps the time; at a later one it
	// moves.
	edited, changed, err := first.Park("second", at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote})
	c.Assert(edited.Revision(), qt.Equals, first.Revision()+1)
	later, changed, err := first.Park("second", at.Add(time.Minute), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(later.Resume().UpdatedAt, qt.Equals, domain.Instant(at.Add(time.Minute)))

	cleared, changed, err := first.Park("", at.Add(time.Hour), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(cleared.Resume(), qt.Equals, domain.ResumeNote{})
	c.Assert(cleared.Resume().IsZero(), qt.IsTrue)

	again, changed, err := cleared.Park("", at.Add(2*time.Hour), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(again, qt.Equals, cleared)
}

func TestParkATaskRefuses(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	task := restored(c, domain.StatusOpen)
	r := task.Record()
	r.Revision, r.DeletedAt = 5, created.Add(time.Hour)
	deleted, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	long := strings.Repeat("x", domain.MaxResumeNoteLength+1)

	_, _, err = task.Park(long, created, f.owner)
	assertFieldError(c, err, domain.FieldResumeNote, domain.ReasonTooLong)
	_, _, err = deleted.Park(long, created, f.owner)
	assertFieldError(c, err, domain.FieldResumeNote, domain.ReasonTooLong)
	_, _, err = task.Park("note", created, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	_, _, err = deleted.Park("note", created, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted)
	_, _, err = deleted.Park("", created, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeleted, qt.Commentf("a deleted task refuses even a park that would change nothing"))
}

func TestParkAGroup(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	f := fixed(c)
	g := newGroup(c, 1, domain.Group{}, "Taxes", "V")
	at := created.Add(time.Hour)

	next, changed, err := g.Park("Waiting for the form; then file", at, f.other)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(next.Revision(), qt.Equals, g.Revision()+1)
	c.Assert(next.Resume(), qt.Equals, domain.ResumeNote{Text: "Waiting for the form; then file", UpdatedAt: domain.Instant(at)})
	r := next.Record()
	c.Assert(r.UpdatedAt, qt.Equals, domain.Instant(at))
	c.Assert(r.UpdatedBy, qt.Equals, f.other)
	r.Revision, r.UpdatedAt, r.UpdatedBy, r.Resume = g.Revision(), g.Record().UpdatedAt, g.Record().UpdatedBy, domain.ResumeNote{}
	c.Assert(r, qt.Equals, g.Record())

	same, changed, err := next.Park("Waiting for the form; then file", at.Add(time.Hour), f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.IsNil)
	c.Assert(same, qt.Equals, next)

	cleared, changed, err := next.Park("", at, f.owner)
	c.Assert(err, qt.IsNil)
	c.Assert(changed, qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(cleared.Resume(), qt.Equals, domain.ResumeNote{})

	_, _, err = g.Park("bell \a", at, f.owner)
	assertFieldError(c, err, domain.FieldResumeNote, domain.ReasonInvalidText)
	_, _, err = g.Park("note", at, domain.PrincipalID{})
	assertFieldError(c, err, "actor", domain.ReasonRequired)
	deleted := storedGroup(c, g, func(r *domain.GroupRecord) { r.DeletedAt = at })
	_, _, err = deleted.Park("note", at, f.owner)
	c.Assert(err, qt.ErrorIs, domain.ErrDeletedGroup)
}

// TestRestoreResumeNote restores tasks and groups with each stored form of
// a note: a note has its time and no note has none.
func TestRestoreResumeNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := time.Date(2026, 11, 28, 10, 0, 0, 123456789, time.FixedZone("CET", 3600))
	tests := []struct {
		name string
		note domain.ResumeNote
		want string
	}{
		{"none", domain.ResumeNote{}, ""},
		{"note", domain.ResumeNote{Text: "next: call", UpdatedAt: at}, ""},
		{"note without time", domain.ResumeNote{Text: "next: call"}, "must be set together"},
		{"time without note", domain.ResumeNote{UpdatedAt: at}, "must be set together"},
		{"too long", domain.ResumeNote{Text: strings.Repeat("x", domain.MaxResumeNoteLength+1), UpdatedAt: at}, "the limit is 1000"},
	}
	g := newGroup(c, 2, domain.Group{}, "Home", "V")
	for _, tc := range tests {
		r := restored(c, domain.StatusOpen).Record()
		r.Resume = tc.note
		task, taskErr := domain.RestoreTask(r)
		gr := g.Record()
		gr.Resume = tc.note
		group, groupErr := domain.RestoreGroup(gr)
		comment := qt.Commentf("%s", tc.name)
		if tc.want != "" {
			c.Assert(taskErr, qt.ErrorIs, domain.ErrCorruptRecord, comment)
			c.Assert(taskErr, qt.ErrorMatches, ".*"+tc.want+".*", comment)
			c.Assert(groupErr, qt.ErrorIs, domain.ErrCorruptRecord, comment)
			c.Assert(groupErr, qt.ErrorMatches, ".*"+tc.want+".*", comment)
			continue
		}
		c.Assert(taskErr, qt.IsNil, comment)
		c.Assert(groupErr, qt.IsNil, comment)
		want := tc.note
		if !want.UpdatedAt.IsZero() {
			want.UpdatedAt = domain.Instant(want.UpdatedAt)
		}
		c.Assert(task.Resume(), qt.Equals, want, comment)
		c.Assert(group.Resume(), qt.Equals, want, comment)
	}
}

func TestChangedFieldsOfAResumeNote(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	at := created.Add(time.Hour)
	task := restored(c, domain.StatusOpen)
	r := task.Record()
	r.Resume = domain.ResumeNote{Text: "note", UpdatedAt: at}
	noted, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	r.Resume.UpdatedAt = at.Add(time.Second)
	moved, err := domain.RestoreTask(r)
	c.Assert(err, qt.IsNil)
	c.Assert(task.ChangedFields(noted), qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(noted.ChangedFields(moved), qt.DeepEquals, []string{domain.FieldResumeUpdatedAt})

	g := newGroup(c, 3, domain.Group{}, "Work", "V")
	gr := g.Record()
	gr.Resume = domain.ResumeNote{Text: "note", UpdatedAt: at}
	gNoted, err := domain.RestoreGroup(gr)
	c.Assert(err, qt.IsNil)
	gr.Resume.UpdatedAt = at.Add(time.Second)
	gMoved, err := domain.RestoreGroup(gr)
	c.Assert(err, qt.IsNil)
	c.Assert(g.ChangedFields(gNoted), qt.DeepEquals, []string{domain.FieldResumeNote, domain.FieldResumeUpdatedAt})
	c.Assert(gNoted.ChangedFields(gMoved), qt.DeepEquals, []string{domain.FieldResumeUpdatedAt})
}
