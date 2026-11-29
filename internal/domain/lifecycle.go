package domain

import (
	"strconv"
	"time"

	"github.com/go-extras/errx"
)

// Action names a lifecycle command of a task (docs/data-model.md §4).
type Action string

// Lifecycle actions. Complete, cancel, reopen and set_status change the
// status; archive and unarchive hide a task from the working views and
// bring it back; delete sets the tombstone and restore clears it.
const (
	ActionComplete  Action = "complete"
	ActionCancel    Action = "cancel"
	ActionReopen    Action = "reopen"
	ActionSetStatus Action = "set_status"
	ActionArchive   Action = "archive"
	ActionUnarchive Action = "unarchive"
	ActionDelete    Action = "delete"
	ActionRestore   Action = "restore"
)

// Actions returns every lifecycle action.
func Actions() []Action {
	return []Action{
		ActionComplete, ActionCancel, ActionReopen, ActionSetStatus,
		ActionArchive, ActionUnarchive, ActionDelete, ActionRestore,
	}
}

// ActiveStatuses returns the statuses a task can be reopened to or moved
// between with set_status, in lifecycle order.
func ActiveStatuses() []Status { return []Status{StatusOpen, StatusInProgress, StatusWaiting} }

// Visibility says which list shows a task: the working views (Next, Inbox
// and All), Archived or Recently Deleted. A deleted task is only in
// Recently Deleted, archived or not.
type Visibility string

// Visibilities of a task.
const (
	VisibilityWorking  Visibility = "working"
	VisibilityArchived Visibility = "archived"
	VisibilityDeleted  Visibility = "deleted"
)

// Visibilities returns every visibility.
func Visibilities() []Visibility {
	return []Visibility{VisibilityWorking, VisibilityArchived, VisibilityDeleted}
}

// Valid reports whether v is one of the defined visibilities.
func (v Visibility) Valid() bool {
	switch v {
	case VisibilityWorking, VisibilityArchived, VisibilityDeleted:
		return true
	}
	return false
}

// ErrDeleted classifies a change to a deleted task other than delete and
// restore. It is a validation failure whose field error has the reason
// [ReasonDeleted].
var ErrDeleted = errx.NewSentinel("deleted task", ErrValidation)

// Transition is one lifecycle command.
type Transition struct {
	Action Action
	// Status is the target of reopen, where empty means open, and of
	// set_status, which needs one. Both take only an active status. The
	// other actions take none.
	Status Status
}

// Validate checks the transition on its own, before any task is read: a
// known action, and a status exactly where the action takes one.
func (tr Transition) Validate() error {
	if _, ok := ruleOf(tr.Action); !ok {
		return Invalid("action", ReasonInvalidValue, "unknown lifecycle action "+strconv.Quote(string(tr.Action)))
	}
	if tr.Status == "" {
		if tr.Action == ActionSetStatus {
			return Invalid("status", ReasonRequired, "set_status needs the status to set")
		}
		return nil
	}
	if tr.Action != ActionReopen && tr.Action != ActionSetStatus {
		return Invalid("status", ReasonInvalidValue, string(tr.Action)+" takes no status")
	}
	if !tr.Status.Active() {
		return Invalid("status", ReasonInvalidValue, "the status must be open, in_progress or waiting")
	}
	return nil
}

// part is the part of a task an action changes.
type part int

const (
	partStatus part = iota + 1
	partArchived
	partDeleted
)

// rule describes one action. The table in ruleOf is the whole lifecycle:
// an action changes one part of the task, leaves it unchanged when the task
// already is as the action asks, and otherwise applies only from the
// states the rule names.
type rule struct {
	part part
	// status is the status complete and cancel set; reopen and set_status
	// take theirs from the transition.
	status Status
	// fromActive says which statuses a status action leaves: the active
	// ones, or, for reopen, the terminal ones.
	fromActive bool
	// set is what archive and delete do to their timestamp: set it, or,
	// for unarchive and restore, clear it.
	set bool
	// whenDeleted means the action applies to a deleted task; every
	// other change of a deleted task is refused.
	whenDeleted bool
	// refused completes the message of a status action that does not
	// apply from the task's status.
	refused string
}

func ruleOf(a Action) (rule, bool) {
	switch a {
	case ActionComplete:
		return rule{part: partStatus, status: StatusCompleted, fromActive: true, refused: "cannot be completed; reopen it first"}, true
	case ActionCancel:
		return rule{part: partStatus, status: StatusCanceled, fromActive: true, refused: "cannot be canceled; reopen it first"}, true
	case ActionReopen:
		return rule{part: partStatus, refused: "not completed or canceled; set its status instead"}, true
	case ActionSetStatus:
		return rule{part: partStatus, fromActive: true, refused: "has no active status to change; reopen it instead"}, true
	case ActionArchive:
		return rule{part: partArchived, set: true}, true
	case ActionUnarchive:
		return rule{part: partArchived}, true
	case ActionDelete:
		return rule{part: partDeleted, set: true, whenDeleted: true}, true
	case ActionRestore:
		return rule{part: partDeleted, whenDeleted: true}, true
	}
	return rule{}, false
}

// target is the status a status action asks for.
func (tr Transition) target(r rule) Status {
	if r.status != "" {
		return r.status
	}
	if tr.Status == "" {
		return StatusOpen
	}
	return tr.Status
}

// Apply returns the task after the transition at the given time by the
// given principal. A change takes the next revision. A task that already is
// as the transition asks is returned unchanged with changed false, so a
// repeated command does not produce a fake edit. A deleted task refuses
// every action but delete and restore with [ErrDeleted]; a terminal task
// cannot move to the other terminal status, and the other refusals of the
// lifecycle table fail with [ErrInvalidTransition].
//
// The activation sequence grows by one exactly when the task becomes
// alertable again: it was not alertable before and is after.
func (t Task) Apply(tr Transition, at time.Time, by PrincipalID) (next Task, changed bool, err error) {
	if by.IsZero() {
		return Task{}, false, Invalid("actor", ReasonRequired, "the acting principal is missing")
	}
	if err := tr.Validate(); err != nil {
		return Task{}, false, err
	}
	r, _ := ruleOf(tr.Action)
	if t.Deleted() && !r.whenDeleted {
		return Task{}, false, refuseDeleted()
	}
	rec := t.r
	at = Instant(at)
	if done := r.apply(&rec, tr, at); done {
		return t, false, nil
	}
	if r.part == partStatus && t.r.Status.Active() != r.fromActive {
		return Task{}, false, refuse(t.r.Status, r)
	}
	rec.Revision++
	rec.UpdatedAt = at
	rec.UpdatedBy = by
	next = Task{r: rec}
	if !t.Alertable() && next.Alertable() {
		next.r.ActivationSeq++
	}
	return next, true, nil
}

// apply changes the part of r the rule names. It reports done when that
// part already is as the transition asks, and leaves r alone then.
func (r rule) apply(rec *TaskRecord, tr Transition, at time.Time) (done bool) {
	switch r.part {
	case partStatus:
		target := tr.target(r)
		if rec.Status == target {
			return true
		}
		rec.Status = target
		rec.CompletedAt, rec.CanceledAt = time.Time{}, time.Time{}
		if target == StatusCompleted {
			rec.CompletedAt = at
		}
		if target == StatusCanceled {
			rec.CanceledAt = at
		}
	case partArchived:
		return r.stamp(&rec.ArchivedAt, at)
	case partDeleted:
		return r.stamp(&rec.DeletedAt, at)
	}
	return false
}

// stamp sets or clears a timestamp as the rule asks and reports done when
// it already was so.
func (r rule) stamp(ts *time.Time, at time.Time) (done bool) {
	if ts.IsZero() != r.set {
		return true
	}
	*ts = time.Time{}
	if r.set {
		*ts = at
	}
	return false
}

func refuse(from Status, r rule) error {
	// Only reopen leaves a terminal status, so only its refusal names an
	// active one, which "a" does not fit.
	msg := "a " + string(from) + " task " + r.refused
	if !r.fromActive {
		msg = "the task is " + string(from) + ", " + r.refused
	}
	return errx.Classify(&FieldError{Field: fieldStatus, Reason: ReasonInvalidTransition, Message: msg}, ErrInvalidTransition)
}

// refuseDeleted refuses a change of a deleted task.
func refuseDeleted() error {
	return errx.Classify(&FieldError{
		Field: "id", Reason: ReasonDeleted, Message: "the task is deleted; only the owner can restore it",
	}, ErrDeleted)
}

// Alertable reports whether the task can have pending reminder
// occurrences: its status is active and it is neither archived nor
// deleted.
func (t Task) Alertable() bool { return t.r.Status.Active() && !t.Archived() && !t.Deleted() }

// Archived reports whether the task is archived.
func (t Task) Archived() bool { return !t.r.ArchivedAt.IsZero() }

// Deleted reports whether the task has a tombstone.
func (t Task) Deleted() bool { return !t.r.DeletedAt.IsZero() }

// Visibility returns the list that shows the task.
func (t Task) Visibility() Visibility {
	if t.Deleted() {
		return VisibilityDeleted
	}
	if t.Archived() {
		return VisibilityArchived
	}
	return VisibilityWorking
}

// ActivationSeq returns the number of times the task became alertable,
// counting its creation (docs/data-model.md §4). Notification actions
// compare it instead of the revision.
func (t Task) ActivationSeq() int64 { return t.r.ActivationSeq }
