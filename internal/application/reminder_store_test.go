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

func (tx *memTx) keepOccurrence(m domain.Reminder) {
	if o := m.Record().Current; !o.ID.IsZero() {
		tx.s.occurrences[o.ID] = application.StoredOccurrence{Reminder: m.ID(), Task: m.Record().TaskID, OccurrenceRecord: o}
	}
}
