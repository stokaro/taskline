package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// ReminderState is the state of a reminder.
type ReminderState string

// Enum lists the reminder states of the domain.
func (ReminderState) Enum() []string { return names(domain.ReminderStates()) }

// OccurrenceState is the state of an occurrence of a reminder.
type OccurrenceState string

// Enum lists the occurrence states of the domain.
func (OccurrenceState) Enum() []string { return names(domain.OccurrenceStates()) }

// Reminder is one of the caller's reminders of a task (docs/data-model.md
// §7): when it alerts, its state and generation, and its latest
// occurrence.
type Reminder struct {
	ID       string `json:"id" jsonschema:"format=uuid"`
	Revision int64  `json:"revision" jsonschema:"minimum=1"`
	// RemindAt is the reminder's own instant.
	RemindAt time.Time     `json:"remind_at"`
	State    ReminderState `json:"state"`
	// Generation grows by one each time the task becomes alertable
	// again; a notification carries it with its occurrence.
	Generation int64 `json:"generation" jsonschema:"minimum=1"`
	// BySnooze marks a one-off reminder that a snooze created because the
	// task had no occurrence to move; tasks.end_snooze cancels it.
	BySnooze  bool      `json:"by_snooze"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Occurrence is the latest occurrence, the only one that can be
	// pending or snoozed; absent when the reminder never had one.
	Occurrence *Occurrence `json:"occurrence,omitzero"`
}

// Occurrence is one due instance of one generation of a reminder.
type Occurrence struct {
	ID         string `json:"id" jsonschema:"format=uuid"`
	Generation int64  `json:"generation" jsonschema:"minimum=1"`
	// ActivationSeq is the task's activation sequence when the occurrence
	// was created.
	ActivationSeq int64     `json:"activation_seq" jsonschema:"minimum=1"`
	DueAt         time.Time `json:"due_at"`
	// SnoozedUntil is present while the occurrence is snoozed, and stays
	// when a snoozed occurrence is canceled, so the snooze returns with
	// the task.
	SnoozedUntil   time.Time       `json:"snoozed_until,omitzero"`
	AcknowledgedAt time.Time       `json:"acknowledged_at,omitzero"`
	State          OccurrenceState `json:"state"`
}

// SnoozeTaskParams snoozes the caller's reminders of a task until an
// instant, without changing the task (docs/data-model.md §7). Every open
// occurrence that alerts before Until moves to it; when none moves, a
// one-off reminder snoozed until then is created. With OccurrenceID and
// Generation, from a notification's Snooze action, only that occurrence
// is snoozed, and one that is no longer open answers stale_action.
type SnoozeTaskParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	// Until is an RFC 3339 instant with an offset, after the current
	// time. The core takes no default: a client resolves its presets
	// (docs/notifications.md) and sends the instant.
	Until string `json:"until" jsonschema:"format=date-time"`
	// OccurrenceID and Generation name the occurrence of the
	// notification; each needs the other.
	OccurrenceID string `json:"occurrence_id,omitzero" jsonschema:"format=uuid"`
	Generation   int64  `json:"generation,omitzero" jsonschema:"minimum=1"`
}

// EndSnoozeParams ends the caller's snoozes of a task: a reminder that a
// snooze created is canceled, and any other snoozed occurrence alerts at
// its due time again, or is acknowledged when that time has passed.
type EndSnoozeParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
}

// AcknowledgeReminderParams records that the caller saw the occurrence of
// a notification of the task. An occurrence that is no longer open
// answers stale_action.
type AcknowledgeReminderParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	OccurrenceID   string `json:"occurrence_id" jsonschema:"format=uuid"`
	Generation     int64  `json:"generation" jsonschema:"minimum=1"`
}

// RemindersOf renders the reminders of a task that alert or may alert
// again: the active and disabled ones. It returns nil when there are none.
func RemindersOf(rs []domain.Reminder) []Reminder {
	var out []Reminder
	for i := range rs {
		if st := rs[i].Record().State; st == domain.ReminderActive || st == domain.ReminderDisabled {
			out = append(out, ReminderOf(rs[i]))
		}
	}
	return out
}

// ReminderOf renders a reminder with its latest occurrence.
func ReminderOf(m domain.Reminder) Reminder {
	r := m.Record()
	out := Reminder{
		ID:         r.ID.String(),
		Revision:   int64(r.Revision),
		RemindAt:   r.At,
		State:      ReminderState(r.State),
		Generation: r.Generation,
		BySnooze:   r.BySnooze,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,
	}
	if !r.Current.ID.IsZero() {
		o := OccurrenceOf(r.Current)
		out.Occurrence = &o
	}
	return out
}

// OccurrenceOf renders an occurrence.
func OccurrenceOf(o domain.OccurrenceRecord) Occurrence {
	return Occurrence{
		ID:             o.ID.String(),
		Generation:     o.Generation,
		ActivationSeq:  o.ActivationSeq,
		DueAt:          o.DueAt,
		SnoozedUntil:   o.SnoozedUntil,
		AcknowledgedAt: o.AcknowledgedAt,
		State:          OccurrenceState(o.State),
	}
}

// staleStateOf renders the stale state of a result; it is empty unless
// the outcome is stale_action.
func staleStateOf(res application.MutationResult) StaleState {
	if res.Outcome != application.OutcomeStaleAction {
		return ""
	}
	return StaleState(res.Stale)
}
