package domain

import "time"

// Patch is one field of an edit (docs/architecture.md, "Command path"):
// the zero Patch leaves the field as it is, [Clear] empties it and [Set]
// replaces its value.
type Patch[T any] struct {
	op    patchOp
	value T
}

type patchOp uint8

const (
	patchKeep patchOp = iota
	patchSet
	patchClear
)

// Set returns a patch that sets its field to v.
func Set[T any](v T) Patch[T] { return Patch[T]{op: patchSet, value: v} }

// Clear returns a patch that empties its field.
func Clear[T any]() Patch[T] { return Patch[T]{op: patchClear} }

// IsZero reports whether p leaves its field as it is.
func (p Patch[T]) IsZero() bool { return p.op == patchKeep }

// Cleared reports whether p empties its field.
func (p Patch[T]) Cleared() bool { return p.op == patchClear }

// Value returns the value p sets, and false when it sets none.
func (p Patch[T]) Value() (T, bool) { return p.value, p.op == patchSet }

// TaskPatch is an edit of the fields a person writes: [Task.Update]. The
// lifecycle has commands of its own ([Task.Apply]).
type TaskPatch struct {
	Title   Patch[string]
	Excerpt Patch[string]
	Details Patch[string]
	Urgency Patch[Urgency]
	// Pinned is set only by an explicit request of the user or of an
	// authorized client (docs/data-model.md §4).
	Pinned Patch[bool]
	// Deadline is resolved against the zones given to [Task.Update];
	// clearing it, or setting kind none, removes the deadline.
	Deadline Patch[DeadlineInput]
}

// Update returns the task with the fields of the patch set or cleared at
// the given time by the given principal, and the wire names of the fields
// that changed ([Task.ChangedFields]). The title is trimmed as on
// creation. The excerpt and the details clear to empty and the deadline to
// none; the title, the urgency and the pin cannot be cleared. A deadline
// is resolved in its zone, loaded from zones. Every invalid field of the patch
// is reported, joined, and then nothing changes. A patch that changes no
// field returns the task as it is with no fields, so a repeated edit does
// not produce a fake one. A deleted task refuses every edit with
// [ErrDeleted] before its fields are checked, as [Task.Apply] does.
func (t Task) Update(p TaskPatch, at time.Time, by PrincipalID, zones Zones) (next Task, changed []string, err error) {
	if by.IsZero() {
		return Task{}, nil, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if t.Deleted() {
		return Task{}, nil, refuseDeleted()
	}
	rec := t.r
	if err := p.apply(&rec, zones); err != nil {
		return Task{}, nil, err
	}
	next = Task{r: rec}
	changed = t.ChangedFields(next)
	if len(changed) == 0 {
		return t, nil, nil
	}
	next.r.Revision++
	next.r.UpdatedAt = Instant(at)
	next.r.UpdatedBy = by
	return next, changed, nil
}

// Check reports every invalid member of the patch without a task: each
// member is checked as [Task.Update] checks it, and a deadline is resolved
// against zones. A request that names no task, because its task ID or its
// expected revision is invalid, joins the result with those errors
// ([JoinInvalid]), so a client learns every invalid member at once.
func (p TaskPatch) Check(zones Zones) error {
	var rec TaskRecord
	return p.apply(&rec, zones)
}

// apply sets or clears the fields of rec that the patch names and reports
// every invalid member ([JoinInvalid]).
func (p TaskPatch) apply(rec *TaskRecord, zones Zones) error {
	return JoinInvalid(
		patchTitle(&rec.Title, p.Title),
		patchText(&rec.Excerpt, p.Excerpt, CheckExcerpt),
		patchText(&rec.Details, p.Details, CheckDetails),
		patchUrgency(&rec.Urgency, p.Urgency),
		patchPinned(&rec.Pinned, p.Pinned),
		patchDeadline(&rec.Deadline, p.Deadline, zones),
	)
}

func patchTitle(title *string, p Patch[string]) error {
	if p.Cleared() {
		return Invalid("title", ReasonRequired, "the title cannot be cleared")
	}
	v, ok := p.Value()
	if !ok {
		return nil
	}
	v, err := NormalizeTitle(v)
	if err != nil {
		return err
	}
	*title = v
	return nil
}

// patchText patches optional text, which clears to empty.
func patchText(text *string, p Patch[string], check func(string) error) error {
	v, ok := p.Value()
	if !ok && !p.Cleared() {
		return nil
	}
	if err := check(v); err != nil {
		return err
	}
	*text = v
	return nil
}

func patchUrgency(u *Urgency, p Patch[Urgency]) error {
	if p.Cleared() {
		return Invalid("urgency", ReasonRequired, "the urgency cannot be cleared; set it to normal")
	}
	v, ok := p.Value()
	if !ok {
		return nil
	}
	if !v.Valid() {
		return invalidUrgency()
	}
	*u = v
	return nil
}

func invalidUrgency() error {
	return Invalid("urgency", ReasonInvalidValue, "the urgency must be low, normal, high or urgent")
}

func patchDeadline(d *Deadline, p Patch[DeadlineInput], zones Zones) error {
	if p.Cleared() {
		*d = Deadline{}
		return nil
	}
	in, ok := p.Value()
	if !ok {
		return nil
	}
	next, err := in.Resolve(zones)
	if err != nil {
		return err
	}
	*d = next
	return nil
}

func patchPinned(pinned *bool, p Patch[bool]) error {
	if p.Cleared() {
		return Invalid("pinned", ReasonRequired, "the pin cannot be cleared; set it to false")
	}
	if v, ok := p.Value(); ok {
		*pinned = v
	}
	return nil
}
