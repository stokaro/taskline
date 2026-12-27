package domain

import (
	"errors"
	"slices"
	"time"

	"github.com/go-extras/errx"
)

// MaxReminders is the most reminders one task has for one recipient
// (docs/data-model.md §7).
const MaxReminders = 10

// ReminderState is the state of a reminder (docs/data-model.md §7).
type ReminderState string

// Reminder states. Done and canceled are final.
const (
	ReminderActive   ReminderState = "active"
	ReminderDisabled ReminderState = "disabled"
	ReminderDone     ReminderState = "done"
	ReminderCanceled ReminderState = "canceled"
)

// ReminderStates lists every reminder state.
func ReminderStates() []ReminderState {
	return []ReminderState{ReminderActive, ReminderDisabled, ReminderDone, ReminderCanceled}
}

// OccurrenceState is the state of a reminder occurrence.
type OccurrenceState string

// Occurrence states. Only a pending or snoozed occurrence is open: snooze
// and acknowledge apply to it, and the native app schedules it.
const (
	OccurrencePending      OccurrenceState = "pending"
	OccurrenceSnoozed      OccurrenceState = "snoozed"
	OccurrenceAcknowledged OccurrenceState = "acknowledged"
	OccurrenceSuperseded   OccurrenceState = "superseded"
	OccurrenceCanceled     OccurrenceState = "canceled"
)

// OccurrenceStates lists every occurrence state.
func OccurrenceStates() []OccurrenceState {
	return []OccurrenceState{
		OccurrencePending, OccurrenceSnoozed, OccurrenceAcknowledged, OccurrenceSuperseded, OccurrenceCanceled,
	}
}

// Open reports whether the state is pending or snoozed.
func (s OccurrenceState) Open() bool { return s == OccurrencePending || s == OccurrenceSnoozed }

// OccurrenceRecord is one due instance of one generation of a reminder.
type OccurrenceRecord struct {
	ID         OccurrenceID
	Generation int64
	// ActivationSeq is the task's activation sequence when the occurrence
	// was created; a notification action from before a later reactivation
	// of the task is stale.
	ActivationSeq int64
	DueAt         time.Time
	// SnoozedUntil is set while the occurrence is snoozed, and kept when
	// a snoozed occurrence is canceled, so the snooze survives the task's
	// return to the alertable state.
	SnoozedUntil   time.Time
	AcknowledgedAt time.Time
	State          OccurrenceState
}

// Effective is the time the occurrence alerts: SnoozedUntil while it is
// snoozed, its due time otherwise.
func (o OccurrenceRecord) Effective() time.Time {
	if o.State == OccurrenceSnoozed {
		return o.SnoozedUntil
	}
	return o.DueAt
}

// ReminderRecord is the plain data of a reminder. P1 has absolute
// reminders only: each has its own instant At.
type ReminderRecord struct {
	ID          ReminderID
	WorkspaceID WorkspaceID
	TaskID      TaskID
	Recipient   PrincipalID
	At          time.Time
	State       ReminderState
	// Generation grows by one each time the task becomes alertable again.
	Generation int64
	// BySnooze marks a one-off reminder that a snooze created because the
	// task had no occurrence to move; End Snooze cancels it.
	BySnooze  bool
	Revision  Revision
	CreatedAt time.Time
	CreatedBy PrincipalID
	UpdatedAt time.Time
	// Current is the reminder's latest occurrence, or the zero record when
	// it never had one. Older occurrences are kept by the store, closed.
	Current OccurrenceRecord
}

// Reminder is a reminder whose fields satisfy every rule of this package.
// It is a value: methods that change it return a new Reminder.
type Reminder struct{ r ReminderRecord }

// ErrInvalidReminder classifies a reminder record that breaks a rule of this
// package, which only stored data can.
var ErrInvalidReminder = errx.NewSentinel("invalid reminder", ErrCorruptRecord)

// NewReminder checks a stored reminder.
func NewReminder(r ReminderRecord) (Reminder, error) {
	errs := broken(
		recordRule{
			!r.ID.IsZero() && !r.WorkspaceID.IsZero() && !r.TaskID.IsZero() && !r.Recipient.IsZero() && !r.CreatedBy.IsZero(),
			"an identifier is missing",
		},
		recordRule{!r.At.IsZero() && !r.CreatedAt.IsZero() && !r.UpdatedAt.IsZero(), "a time is missing"},
		recordRule{validReminderState(r.State), "the state " + string(r.State) + " is unknown"},
		recordRule{r.Generation >= 1 && r.Revision >= 1, "the generation and the revision start at 1"},
	)
	if !r.Current.ID.IsZero() {
		errs = append(errs, occurrenceErrors(r)...)
	}
	if err := errors.Join(errs...); err != nil {
		return Reminder{}, errx.Wrap("reminder "+r.ID.String(), err, ErrInvalidReminder)
	}
	return Reminder{r: r}, nil
}

// occurrenceErrors checks the current occurrence of r against r.
func occurrenceErrors(r ReminderRecord) []error {
	o := r.Current
	return broken(
		recordRule{validOccurrenceState(o.State), "the occurrence state " + string(o.State) + " is unknown"},
		recordRule{o.Generation >= 1 && o.Generation <= r.Generation, "the occurrence is of a generation the reminder never had"},
		recordRule{o.ActivationSeq >= 1 && !o.DueAt.IsZero(), "the occurrence has no activation or due time"},
		recordRule{o.State != OccurrenceSnoozed || !o.SnoozedUntil.IsZero(), "a snoozed occurrence has no end"},
		recordRule{(o.State == OccurrenceAcknowledged) == !o.AcknowledgedAt.IsZero(), "the acknowledgement time does not fit the state"},
		recordRule{
			!o.State.Open() || (r.State == ReminderActive && o.Generation == r.Generation),
			"an open occurrence belongs to the current generation of an active reminder",
		},
	)
}

// recordRule is a condition a stored record must meet and what to say when it
// does not.
type recordRule struct {
	ok  bool
	msg string
}

// broken returns an error for each rule that does not hold.
func broken(rules ...recordRule) []error {
	var errs []error
	for _, r := range rules {
		if !r.ok {
			errs = append(errs, errors.New(r.msg))
		}
	}
	return errs
}

func validReminderState(s ReminderState) bool { return slices.Contains(ReminderStates(), s) }

func validOccurrenceState(s OccurrenceState) bool { return slices.Contains(OccurrenceStates(), s) }

// Record returns the reminder's data.
func (m Reminder) Record() ReminderRecord { return m.r }

// ID returns the reminder's ID.
func (m Reminder) ID() ReminderID { return m.r.ID }

// Revision returns the reminder's revision.
func (m Reminder) Revision() Revision { return m.r.Revision }

// Open reports whether the reminder's current occurrence is open.
func (m Reminder) Open() bool { return !m.r.Current.ID.IsZero() && m.r.Current.State.Open() }

// SnoozeReminder creates the one-off reminder that a snooze of the task
// until the time until makes when the recipient has no occurrence to move:
// its instant is until and its one occurrence is snoozed until then. The
// task must be alertable and until after now.
func SnoozeReminder(id ReminderID, occurrence OccurrenceID, task Task, recipient PrincipalID, until, now time.Time) (Reminder, error) {
	if err := CheckSnooze(task, until, now); err != nil {
		return Reminder{}, err
	}
	return NewReminder(ReminderRecord{
		ID: id, WorkspaceID: task.WorkspaceID(), TaskID: task.ID(), Recipient: recipient, At: until, State: ReminderActive,
		Generation: 1, BySnooze: true, Revision: 1, CreatedAt: now, CreatedBy: recipient, UpdatedAt: now,
		Current: OccurrenceRecord{
			ID: occurrence, Generation: 1, ActivationSeq: task.ActivationSeq(), DueAt: until, SnoozedUntil: until,
			State: OccurrenceSnoozed,
		},
	})
}

// CheckSnooze refuses a snooze of a task that is not alertable, and a
// snooze target that is not after now.
func CheckSnooze(task Task, until, now time.Time) error {
	if err := checkAlertable(task, "has reminders to snooze"); err != nil {
		return err
	}
	if !until.After(now) {
		return Invalid("until", ReasonInvalidValue, "the snooze must end after the current time")
	}
	return nil
}

// checkAlertable refuses a deleted task, and a task that is not alertable
// with what it cannot do, such as "takes a new reminder".
func checkAlertable(task Task, cannot string) error {
	if task.Deleted() {
		return refuseDeleted()
	}
	if !task.Alertable() {
		return errx.Classify(&FieldError{
			Field: "id", Reason: ReasonInvalidTransition,
			Message: "only an active task that is not archived " + cannot + "; this one is " + describe(task),
		}, ErrInvalidTransition)
	}
	return nil
}

// checkRemindAt refuses an instant of a reminder that is not after now:
// an alert whose time has passed is never created.
func checkRemindAt(at, now time.Time) error {
	if !at.After(now) {
		return Invalid("remind_at", ReasonInvalidValue, "the reminder must be after the current time")
	}
	return nil
}

// PlannedReminder creates the reminder a person sets for a task at the
// instant at, with its pending occurrence. The task must be alertable and
// at after now.
func PlannedReminder(id ReminderID, occurrence OccurrenceID, task Task, recipient PrincipalID, at, now time.Time) (Reminder, error) {
	if err := checkAlertable(task, "takes a new reminder"); err != nil {
		return Reminder{}, err
	}
	if err := checkRemindAt(at, now); err != nil {
		return Reminder{}, err
	}
	return NewReminder(ReminderRecord{
		ID: id, WorkspaceID: task.WorkspaceID(), TaskID: task.ID(), Recipient: recipient, At: at, State: ReminderActive,
		Generation: 1, Revision: 1, CreatedAt: now, CreatedBy: recipient, UpdatedAt: now,
		Current: OccurrenceRecord{
			ID: occurrence, Generation: 1, ActivationSeq: task.ActivationSeq(), DueAt: at, State: OccurrencePending,
		},
	})
}

// describe names why a task is not alertable.
func describe(t Task) string {
	if t.Archived() {
		return "archived"
	}
	return string(t.r.Status)
}

// Snooze snoozes the current occurrence until the time until when it is
// open and alerts before then. An occurrence that alerts at or after
// until is left alone, so a snooze never moves an alert earlier.
func (m Reminder) Snooze(until, now time.Time) (Reminder, bool) {
	o := m.r.Current
	if !m.Open() || !o.Effective().Before(until) {
		return m, false
	}
	o.State, o.SnoozedUntil = OccurrenceSnoozed, until
	return m.with(o, m.r.State, now), true
}

// EndSnooze ends the snooze of the current occurrence. A reminder that a
// snooze created is canceled, with its occurrence. Any other occurrence
// is pending again at its due time, or acknowledged when that time has
// passed, since the person is acting on the task now.
//
// A snooze that the task's exit from the alertable state canceled, and
// that [Reminder.Resume] would bring back, ends too: a reminder that a
// snooze created is canceled, and any other forgets the snooze's end, so
// the task's return brings back only the reminder's own instant; when
// that has passed, the reminder is done, as [Reminder.Expire] would make
// it.
func (m Reminder) EndSnooze(now time.Time) (Reminder, bool) {
	o := m.r.Current
	if m.heldSnooze() {
		o.SnoozedUntil = time.Time{}
		state := m.r.State
		if !m.r.At.After(now) {
			state = ReminderDone
		}
		if m.r.BySnooze {
			state = ReminderCanceled
		}
		return m.with(o, state, now), true
	}
	if !m.Open() || o.State != OccurrenceSnoozed {
		return m, false
	}
	if m.r.BySnooze {
		o.State = OccurrenceCanceled
		return m.with(o, ReminderCanceled, now), true
	}
	o.SnoozedUntil = time.Time{}
	if o.DueAt.After(now) {
		o.State = OccurrencePending
		return m.with(o, m.r.State, now), true
	}
	return m.acknowledge(o, now), true
}

// Acknowledge records that the recipient has seen the alert of the current
// occurrence. An absolute reminder is then done, so it never fires twice.
// An occurrence that alerts after now has no alert to see yet
// ([Reminder.Alerted]), so it is left alone.
func (m Reminder) Acknowledge(now time.Time) (Reminder, bool) {
	if !m.Alerted(now) {
		return m, false
	}
	return m.acknowledge(m.r.Current, now), true
}

// Alerted reports whether the current occurrence is open and its time has
// come: its due time, or the end of its snooze. An occurrence snoozed
// until later has no alert on screen that could be seen; a banner from
// before the snooze is out of date.
func (m Reminder) Alerted(now time.Time) bool {
	return m.Open() && !m.r.Current.Effective().After(now)
}

func (m Reminder) acknowledge(o OccurrenceRecord, now time.Time) Reminder {
	o.State, o.AcknowledgedAt, o.SnoozedUntil = OccurrenceAcknowledged, now, time.Time{}
	return m.with(o, ReminderDone, now)
}

// Reschedule gives the reminder the instant at, which must be after now:
// an explicit time change. It starts a new generation, so the store
// supersedes the open occurrence and a notification of the old time is
// stale, and it drops a snooze, since the person named a new time. On an
// alertable task the new generation gets a pending occurrence with the ID
// occurrence; on any other the reminder waits for the task's return
// ([Reminder.Resume]). A done reminder is active again, and one that a
// snooze created becomes an ordinary reminder. A removed reminder is
// refused. A reminder that already alerts at the instant, pending, is
// unchanged.
func (m Reminder) Reschedule(at time.Time, occurrence OccurrenceID, task Task, now time.Time) (Reminder, bool, error) {
	if task.Deleted() {
		return m, false, refuseDeleted()
	}
	if m.r.State == ReminderCanceled {
		return m, false, errx.Classify(&FieldError{
			Field: "reminder_id", Reason: ReasonInvalidTransition, Message: "the reminder was removed; add a new one",
		}, ErrInvalidTransition)
	}
	return m.reschedule(at, occurrence, task, now)
}

// RearmReview gives a linked review its next generation on the same plan.
// The command layer checks the link and recipient before calling it.
func (m Reminder) RearmReview(at time.Time, occurrence OccurrenceID, task Task, now time.Time) (Reminder, bool, error) {
	if err := checkAlertable(task, "takes a review reminder"); err != nil {
		return m, false, err
	}
	return m.reschedule(at, occurrence, task, now)
}

func (m Reminder) reschedule(at time.Time, occurrence OccurrenceID, task Task, now time.Time) (Reminder, bool, error) {
	if err := checkRemindAt(at, now); err != nil {
		return m, false, err
	}
	o := m.r.Current
	if m.r.State == ReminderActive && m.r.At.Equal(at) && !m.r.BySnooze &&
		(!task.Alertable() || (m.Open() && o.State == OccurrencePending)) {
		return m, false, nil
	}
	next := m
	next.r.At, next.r.BySnooze = at, false
	next.r.Generation++
	if task.Alertable() {
		o = OccurrenceRecord{
			ID: occurrence, Generation: next.r.Generation, ActivationSeq: task.ActivationSeq(), DueAt: at,
			State: OccurrencePending,
		}
	}
	return next.with(o, ReminderActive, now), true, nil
}

// Remove cancels the reminder and its open occurrence. A reminder that is
// done or already removed is unchanged.
func (m Reminder) Remove(now time.Time) (Reminder, bool) {
	if m.r.State == ReminderDone || m.r.State == ReminderCanceled {
		return m, false
	}
	o := m.r.Current
	if m.Open() {
		o.State = OccurrenceCanceled
	}
	return m.with(o, ReminderCanceled, now), true
}

// Suspend cancels the open occurrence when the task leaves the alertable
// state. The reminder stays active, and a snoozed occurrence keeps its
// end, so [Reminder.Resume] can bring the snooze back.
func (m Reminder) Suspend(now time.Time) (Reminder, bool) {
	if !m.Open() {
		return m, false
	}
	o := m.r.Current
	o.State = OccurrenceCanceled
	return m.with(o, m.r.State, now), true
}

// Resume starts a new generation of an active reminder when the task
// becomes alertable again, with the task's activation sequence. A snooze
// that the last exit canceled comes back with its end if that is still
// ahead; otherwise the reminder's instant makes a pending occurrence if it
// is ahead. A reminder left with no instant ahead is done: an alert whose
// time has passed is never created again.
func (m Reminder) Resume(activationSeq int64, occurrence OccurrenceID, now time.Time) (Reminder, bool) {
	if m.r.State != ReminderActive || m.Open() {
		return m, false
	}
	next := m
	next.r.Generation++
	prev := m.r.Current
	o := OccurrenceRecord{ID: occurrence, Generation: next.r.Generation, ActivationSeq: activationSeq, DueAt: m.r.At}
	if prev.State == OccurrenceCanceled && prev.Generation == m.r.Generation && prev.SnoozedUntil.After(now) {
		o.DueAt, o.SnoozedUntil, o.State = prev.DueAt, prev.SnoozedUntil, OccurrenceSnoozed
		return next.with(o, ReminderActive, now), true
	}
	if m.r.At.After(now) {
		o.State = OccurrencePending
		return next.with(o, ReminderActive, now), true
	}
	return next.with(prev, ReminderDone, now), true
}

// Expire makes done an active reminder with no open occurrence once
// nothing is left for [Reminder.Resume] to bring back: its instant passed,
// and so did the end of a snooze that the task's exit from the alertable
// state canceled.
func (m Reminder) Expire(now time.Time) (Reminder, bool) {
	if m.r.State != ReminderActive || m.Open() || m.lastAlert().After(now) {
		return m, false
	}
	return m.with(m.r.Current, ReminderDone, now), true
}

// heldSnooze reports whether the task's last exit from the alertable
// state canceled a snoozed occurrence of the active reminder, whose end
// [Reminder.Resume] would bring back.
func (m Reminder) heldSnooze() bool {
	o := m.r.Current
	return m.r.State == ReminderActive && o.State == OccurrenceCanceled && o.Generation == m.r.Generation && !o.SnoozedUntil.IsZero()
}

// lastAlert is the latest time the reminder can still alert at: its
// instant, or the end of a snooze that the last exit canceled when that is
// later.
func (m Reminder) lastAlert() time.Time {
	prev := m.r.Current
	if prev.State == OccurrenceCanceled && prev.Generation == m.r.Generation && prev.SnoozedUntil.After(m.r.At) {
		return prev.SnoozedUntil
	}
	return m.r.At
}

// SnoozedUntil returns the end of the snooze of the open occurrence, or
// the zero time when it is not snoozed.
func (m Reminder) SnoozedUntil() time.Time {
	if !m.Open() || m.r.Current.State != OccurrenceSnoozed {
		return time.Time{}
	}
	return m.r.Current.SnoozedUntil
}

// with returns the reminder with the occurrence and the state, at the
// next revision.
func (m Reminder) with(o OccurrenceRecord, state ReminderState, now time.Time) Reminder {
	m.r.Current, m.r.State = o, state
	m.r.Revision++
	m.r.UpdatedAt = now
	return m
}
