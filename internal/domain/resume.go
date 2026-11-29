package domain

import (
	"errors"
	"time"
)

// MaxResumeNoteLength is the most code points in a resume note
// (docs/data-model.md §4).
const MaxResumeNoteLength = 1_000

// The wire names of the fields of a resume note.
const (
	FieldResumeNote      = "resume_note"
	FieldResumeUpdatedAt = "resume_updated_at"
)

// CheckResumeNote checks the text of a resume note with the rules of the
// excerpt and the details, at most [MaxResumeNoteLength] code points;
// "" means no note.
func CheckResumeNote(s string) error { return checkBody(FieldResumeNote, s, MaxResumeNoteLength) }

// ResumeNote is where work on a task or a group stopped and the next
// step (docs/ux.md §4): plain text and the time it was last set. The zero
// value is no note. A note has its time and no note has none, so clearing
// the note clears the time too.
type ResumeNote struct {
	Text      string
	UpdatedAt time.Time
}

// IsZero reports whether n is no note.
func (n ResumeNote) IsZero() bool { return n.Text == "" }

// parked returns the note that parking with text at the given time leaves:
// n itself for the same text, so a repeated park changes nothing, no note
// for "", and otherwise text set at that time. The text is checked first.
func (n ResumeNote) parked(text string, at time.Time) (ResumeNote, error) {
	if err := CheckResumeNote(text); err != nil {
		return ResumeNote{}, err
	}
	if text == n.Text {
		return n, nil
	}
	if text == "" {
		return ResumeNote{}, nil
	}
	return ResumeNote{Text: text, UpdatedAt: Instant(at)}, nil
}

// check checks a stored note: its text, and a time exactly when it has
// text.
func (n ResumeNote) check() error {
	if err := CheckResumeNote(n.Text); err != nil {
		return err
	}
	if n.IsZero() != n.UpdatedAt.IsZero() {
		return errors.New("the resume note and its update time must be set together")
	}
	return nil
}

// restored returns n with its time normalized as a restore does.
func (n ResumeNote) restored() ResumeNote {
	n.UpdatedAt = optionalInstant(n.UpdatedAt)
	return n
}

// Park returns the task with its resume note set to text at the given time
// by the given principal, and the wire names of the fields that changed
// (docs/ux.md §4). "" clears the note. Parking changes nothing else: not
// the status, the deadline, the place or the pin. The note is checked
// first, then the actor, and a deleted task refuses with [ErrDeleted]. The
// same text again returns the task as it is with no fields, so a repeated
// park does not produce a fake edit.
func (t Task) Park(text string, at time.Time, by PrincipalID) (Task, []string, error) {
	note, err := t.r.Resume.parked(text, at)
	if err != nil {
		return Task{}, nil, err
	}
	if by.IsZero() {
		return Task{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if t.Deleted() {
		return Task{}, nil, refuseDeleted()
	}
	next := t
	next.r.Resume = note
	changed := t.ChangedFields(next)
	if len(changed) == 0 {
		return t, nil, nil
	}
	next.r.Revision++
	next.r.UpdatedAt, next.r.UpdatedBy = Instant(at), by
	return next, changed, nil
}

// Resume returns the task's resume note.
func (t Task) Resume() ResumeNote { return t.r.Resume }

// Park returns the group with its resume note set to text, as
// [Task.Park] does for a task; a deleted group refuses with
// [ErrDeletedGroup].
func (g Group) Park(text string, at time.Time, by PrincipalID) (Group, []string, error) {
	note, err := g.r.Resume.parked(text, at)
	if err != nil {
		return Group{}, nil, err
	}
	next := g
	next.r.Resume = note
	return g.change(next, at, by)
}

// Resume returns the group's resume note.
func (g Group) Resume() ResumeNote { return g.r.Resume }
