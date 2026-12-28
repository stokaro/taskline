package application_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) Reminders(
	_ context.Context, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID,
) ([]domain.Reminder, error) {
	var out []domain.Reminder
	for id := range tx.s.reminders {
		m := tx.s.reminders[id]
		r := m.Record()
		live := r.State == domain.ReminderActive || r.State == domain.ReminderDisabled
		if r.WorkspaceID == ws && r.TaskID == task && (recipient.IsZero() || r.Recipient == recipient) && live {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, byCreation)
	return out, nil
}

func (tx *memTx) Reminder(_ context.Context, ws domain.WorkspaceID, id domain.ReminderID) (domain.Reminder, error) {
	m, ok := tx.s.reminders[id]
	if !ok || m.Record().WorkspaceID != ws {
		return domain.Reminder{}, application.ErrNotFound
	}
	return m, nil
}

func byCreation(a, b domain.Reminder) int {
	return cmp.Or(a.Record().CreatedAt.Compare(b.Record().CreatedAt), cmp.Compare(a.ID().String(), b.ID().String()))
}

func (tx *memTx) Occurrence(_ context.Context, ws domain.WorkspaceID, id domain.OccurrenceID) (application.StoredOccurrence, error) {
	o, ok := tx.s.occurrences[id]
	if !ok || tx.s.reminders[o.Reminder].Record().WorkspaceID != ws {
		return application.StoredOccurrence{}, application.ErrNotFound
	}
	return o, nil
}

func (tx *memTx) PassedReminders(
	_ context.Context, ws domain.WorkspaceID, by time.Time, after domain.ReminderID, limit int,
) ([]domain.Reminder, error) {
	var out []domain.Reminder
	for id := range tx.s.reminders {
		m := tx.s.reminders[id]
		r := m.Record()
		if r.WorkspaceID == ws && r.State == domain.ReminderActive && !m.Open() && !r.At.After(by) &&
			(after.IsZero() || r.ID.String() > after.String()) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b domain.Reminder) int { return cmp.Compare(a.ID().String(), b.ID().String()) })
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) InsertReminder(_ context.Context, m domain.Reminder) error {
	if _, ok := tx.s.reminders[m.ID()]; ok {
		return application.ErrDuplicate
	}
	if _, ok := tx.s.tasks[m.Record().TaskID]; !ok {
		return errors.New("memstore: a reminder of a task that does not exist")
	}
	tx.s.reminders[m.ID()] = m
	tx.keepOccurrence(m)
	return nil
}

func (tx *memTx) UpdateReminder(_ context.Context, m domain.Reminder, expected domain.Revision) error {
	cur, ok := tx.s.reminders[m.ID()]
	if !ok || cur.Revision() != expected {
		return application.ErrRevisionConflict
	}
	if m == cur {
		return errors.New("memstore: an unchanged reminder is written")
	}
	tx.s.reminders[m.ID()] = m
	tx.keepOccurrence(m)
	return nil
}

// keepOccurrence stores the reminder's current occurrence and, as the
// store does, supersedes an open one that it replaced.
func (tx *memTx) keepOccurrence(m domain.Reminder) {
	o := m.Record().Current
	if o.ID.IsZero() {
		return
	}
	for id := range tx.s.occurrences {
		if old := tx.s.occurrences[id]; old.Reminder == m.ID() && id != o.ID && old.State.Open() {
			old.State = domain.OccurrenceSuperseded
			tx.s.occurrences[id] = old
		}
	}
	tx.s.occurrences[o.ID] = application.StoredOccurrence{Reminder: m.ID(), Task: m.Record().TaskID, OccurrenceRecord: o}
}

func (tx *memTx) PendingAlerts(
	_ context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, at time.Time, side application.AlertSide, limit int,
) ([]application.PendingAlert, error) {
	due := side == application.AlertsDue
	var out []application.PendingAlert
	for id := range tx.s.occurrences {
		o := tx.s.occurrences[id]
		r := tx.s.reminders[o.Reminder].Record()
		if r.WorkspaceID != ws || r.Recipient != recipient || !o.State.Open() || o.Effective().After(at) == due {
			continue
		}
		out = append(out, application.PendingAlert{StoredOccurrence: o, Title: tx.s.tasks[o.Task].Record().Title, BySnooze: r.BySnooze})
	}
	slices.SortFunc(out, func(a, b application.PendingAlert) int {
		order := cmp.Or(a.Effective().Compare(b.Effective()), cmp.Compare(a.ID.String(), b.ID.String()))
		if due {
			return -order
		}
		return order
	})
	return out[:min(len(out), limit)], nil
}

func (tx *memTx) UnplannedAlerts(ctx context.Context, ch domain.Channel, now time.Time, limit int) ([]application.PendingAlert, error) {
	r := ch.Record()
	all, err := tx.PendingAlerts(ctx, r.WorkspaceID, r.Owner, now, application.AlertsDue, len(tx.s.occurrences))
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(all, func(a application.PendingAlert) bool {
		k := application.DeliveryKey{Workspace: r.WorkspaceID, Channel: r.ID, Occurrence: a.ID, AlertAt: a.Effective()}
		_, found := tx.s.deliveries[k]
		return found || now.Sub(a.Effective()) > application.MaxAlertAge()
	})
	return out[:min(len(out), limit)], nil
}
