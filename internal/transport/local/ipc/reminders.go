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
	ExpectedPlan   string `json:"expected_plan,omitzero" jsonschema:"maxLength=640"`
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
	ExpectedPlan   string `json:"expected_plan,omitzero" jsonschema:"maxLength=640"`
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

// CreateReminderParams adds a reminder of a task for the caller at an
// instant, without changing the task (docs/data-model.md §7). The task
// must be active and not archived.
type CreateReminderParams struct {
	ExpectedPlan   string `json:"expected_plan,omitzero" jsonschema:"maxLength=640"`
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	// ReminderID is the ID of the new reminder when the client chooses
	// it; the core chooses one otherwise.
	ReminderID string `json:"reminder_id,omitzero" jsonschema:"format=uuid"`
	// RemindAt is an RFC 3339 instant with an offset, after the current
	// time. A client resolves a date, a preset or a local time into it.
	RemindAt string `json:"remind_at" jsonschema:"format=date-time"`
}

// UpdateReminderParams moves one of the caller's reminders of a task to
// another instant. It takes no expected revision: it names the
// reminder's whole new plan, which replaces a snooze of it.
type UpdateReminderParams struct {
	ExpectedPlan   string `json:"expected_plan,omitzero" jsonschema:"maxLength=640"`
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	ReminderID     string `json:"reminder_id" jsonschema:"format=uuid"`
	RemindAt       string `json:"remind_at" jsonschema:"format=date-time"`
}

// DeleteReminderParams removes one of the caller's reminders of a task.
type DeleteReminderParams struct {
	ExpectedPlan   string `json:"expected_plan,omitzero" jsonschema:"maxLength=640"`
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	ID             string `json:"id" jsonschema:"format=uuid"`
	ReminderID     string `json:"reminder_id" jsonschema:"format=uuid"`
}

// ListAlertsParams asks for the caller's open alerts in a workspace: the
// pending and snoozed occurrences of the caller's reminders, which a
// device schedules as notifications (docs/notifications.md).
type ListAlertsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	// Limit is the most alerts of each side, due and upcoming; zero
	// means 64.
	Limit int `json:"limit,omitzero" jsonschema:"minimum=1,maximum=200"`
}

// ListAlertsResult is the caller's open alerts, split at the core's
// current time At.
type ListAlertsResult struct {
	// At is the instant of the core's clock that the listing was read
	// at; an alert is due when it alerts at or before it.
	At time.Time `json:"at"`
	// Due are the alerts whose time has come and that the caller has
	// not answered, the latest first.
	Due []Alert `json:"due" jsonschema:"maxItems=200"`
	// DueMore reports that more are due than Due holds.
	DueMore bool `json:"due_more"`
	// Upcoming are the alerts ahead, the earliest first.
	Upcoming []Alert `json:"upcoming" jsonschema:"maxItems=200"`
	// UpcomingMore reports that more are ahead than Upcoming holds; a
	// device lists again as earlier ones fire or are canceled.
	UpcomingMore bool `json:"upcoming_more"`
}

// Alert is one open occurrence of one of the caller's reminders, with
// what a device needs to show its notification and to send its actions:
// tasks.complete, tasks.snooze and reminders.acknowledge take TaskID,
// OccurrenceID and Generation.
type Alert struct {
	TaskID string `json:"task_id" jsonschema:"format=uuid"`
	// Title is the title of the task now.
	Title        string `json:"title"`
	ReminderID   string `json:"reminder_id" jsonschema:"format=uuid"`
	OccurrenceID string `json:"occurrence_id" jsonschema:"format=uuid"`
	Generation   int64  `json:"generation" jsonschema:"minimum=1"`
	// ActivationSeq is the task's activation sequence when the occurrence
	// was created.
	ActivationSeq int64 `json:"activation_seq" jsonschema:"minimum=1"`
	// AlertAt is when the occurrence alerts: the end of its snooze while
	// it is snoozed, its due time otherwise.
	AlertAt time.Time `json:"alert_at"`
	DueAt   time.Time `json:"due_at"`
	// SnoozedUntil is present while the occurrence is snoozed.
	SnoozedUntil time.Time       `json:"snoozed_until,omitzero"`
	State        OccurrenceState `json:"state"`
	// BySnooze marks the occurrence of a one-off reminder that a snooze
	// created.
	BySnooze bool `json:"by_snooze"`
}

// AlertsOf renders an alert listing.
func AlertsOf(l application.AlertList) ListAlertsResult {
	return ListAlertsResult{
		At: l.At, Due: alertsOf(l.Due), DueMore: l.DueMore, Upcoming: alertsOf(l.Upcoming), UpcomingMore: l.UpcomingMore,
	}
}

// alertsOf renders alerts as a list that is never null on the wire.
func alertsOf(in []application.PendingAlert) []Alert {
	out := make([]Alert, 0, len(in))
	for i := range in {
		a := &in[i]
		out = append(out, Alert{
			TaskID: a.Task.String(), Title: a.Title, ReminderID: a.Reminder.String(), OccurrenceID: a.ID.String(),
			Generation: a.Generation, ActivationSeq: a.ActivationSeq, AlertAt: a.Effective(), DueAt: a.DueAt,
			SnoozedUntil: snoozeEnd(a.OccurrenceRecord), State: OccurrenceState(a.State), BySnooze: a.BySnooze,
		})
	}
	return out
}

// snoozeEnd is the end of the snooze of an open occurrence, zero unless
// it is snoozed.
func snoozeEnd(o domain.OccurrenceRecord) time.Time {
	if o.State != domain.OccurrenceSnoozed {
		return time.Time{}
	}
	return o.SnoozedUntil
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
