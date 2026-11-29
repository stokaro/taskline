package application

import (
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// reminderDoc is the stored form of a reminder in a receipt result.
type reminderDoc struct {
	ID          string         `json:"id"`
	WorkspaceID string         `json:"workspace_id"`
	TaskID      string         `json:"task_id"`
	Recipient   string         `json:"recipient_id"`
	At          time.Time      `json:"at"`
	State       string         `json:"state"`
	Generation  int64          `json:"generation"`
	BySnooze    bool           `json:"by_snooze,omitzero"`
	Revision    int64          `json:"revision"`
	CreatedAt   time.Time      `json:"created_at"`
	CreatedBy   string         `json:"created_by"`
	UpdatedAt   time.Time      `json:"updated_at"`
	Current     *occurrenceDoc `json:"current,omitzero"`
}

// occurrenceDoc is the stored form of an occurrence.
type occurrenceDoc struct {
	ID             string    `json:"id"`
	Generation     int64     `json:"generation"`
	ActivationSeq  int64     `json:"activation_seq"`
	DueAt          time.Time `json:"due_at"`
	SnoozedUntil   time.Time `json:"snoozed_until,omitzero"`
	AcknowledgedAt time.Time `json:"acknowledged_at,omitzero"`
	State          string    `json:"state"`
}

func reminderDocOf(m domain.Reminder) reminderDoc {
	r := m.Record()
	d := reminderDoc{
		ID: r.ID.String(), WorkspaceID: r.WorkspaceID.String(), TaskID: r.TaskID.String(), Recipient: r.Recipient.String(),
		At: r.At, State: string(r.State), Generation: r.Generation, BySnooze: r.BySnooze, Revision: int64(r.Revision),
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy.String(), UpdatedAt: r.UpdatedAt,
	}
	if o := r.Current; !o.ID.IsZero() {
		d.Current = &occurrenceDoc{
			ID: o.ID.String(), Generation: o.Generation, ActivationSeq: o.ActivationSeq, DueAt: o.DueAt,
			SnoozedUntil: o.SnoozedUntil, AcknowledgedAt: o.AcknowledgedAt, State: string(o.State),
		}
	}
	return d
}

func (d reminderDoc) restore() (domain.Reminder, error) {
	r := domain.ReminderRecord{
		At: d.At, State: domain.ReminderState(d.State), Generation: d.Generation, BySnooze: d.BySnooze,
		Revision: domain.Revision(d.Revision), CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
	var err error
	if r.ID, err = domain.ParseReminderID(d.ID); err != nil {
		return domain.Reminder{}, errx.Wrap("id", err)
	}
	if r.WorkspaceID, err = domain.ParseWorkspaceID(d.WorkspaceID); err != nil {
		return domain.Reminder{}, errx.Wrap("workspace_id", err)
	}
	if r.TaskID, err = domain.ParseTaskID(d.TaskID); err != nil {
		return domain.Reminder{}, errx.Wrap("task_id", err)
	}
	if r.Recipient, err = domain.ParsePrincipalID(d.Recipient); err != nil {
		return domain.Reminder{}, errx.Wrap("recipient_id", err)
	}
	if r.CreatedBy, err = domain.ParsePrincipalID(d.CreatedBy); err != nil {
		return domain.Reminder{}, errx.Wrap("created_by", err)
	}
	if o := d.Current; o != nil {
		r.Current = domain.OccurrenceRecord{
			Generation: o.Generation, ActivationSeq: o.ActivationSeq, DueAt: o.DueAt, SnoozedUntil: o.SnoozedUntil,
			AcknowledgedAt: o.AcknowledgedAt, State: domain.OccurrenceState(o.State),
		}
		if r.Current.ID, err = domain.ParseOccurrenceID(o.ID); err != nil {
			return domain.Reminder{}, errx.Wrap("current.id", err)
		}
	}
	return domain.NewReminder(r)
}
