package application

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// Command types of the commands that plan the caller's reminders of a
// task (docs/data-model.md §7).
const (
	CommandCreateReminder = "reminders.create"
	CommandUpdateReminder = "reminders.update"
	CommandDeleteReminder = "reminders.delete"
)

// CreateReminder asks for a reminder of a task for the caller at an
// instant.
type CreateReminder struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
	// Reminder is the ID of the new reminder when the client chose it, so
	// it can name the reminder before the answer arrives; zero lets the
	// core choose.
	Reminder domain.ReminderID
	At       time.Time
}

// UpdateReminder asks to move one of the caller's reminders of a task to
// another instant.
type UpdateReminder struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
	Reminder  domain.ReminderID
	At        time.Time
}

// DeleteReminder asks to remove one of the caller's reminders of a task.
type DeleteReminder struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	ID        domain.TaskID
	Reminder  domain.ReminderID
}

// CreateReminder adds a reminder of the task for the caller at cmd.At,
// with a pending occurrence, without changing the task. The task must be
// alertable, the instant after the current time, and the task below its
// cap of live reminders ([domain.MaxReminders]).
func (s *Service) CreateReminder(ctx context.Context, actor Actor, cmd CreateReminder) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.ID); err != nil {
		return MutationResult{}, err
	}
	if cmd.At.IsZero() {
		return MutationResult{}, errRemindAtRequired()
	}
	at := domain.Instant(cmd.At)
	hash, err := requestHash(CommandCreateReminder, cmd.Workspace, struct {
		ID       string `json:"id"`
		Reminder string `json:"reminder_id,omitzero"`
		At       string `json:"remind_at"`
	}{cmd.ID.String(), reminderArg(cmd.Reminder), at.Format(time.RFC3339Nano)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.planReminders(ctx, actor, CommandCreateReminder, cmd.Workspace, cmd.Key, cmd.ID, hash,
		func(ctx context.Context, _ ReadTx, now time.Time) reminderChange {
			return func(task domain.Task, rs []domain.Reminder) ([]domain.Reminder, []domain.Reminder, error) {
				if err := belowReminderCap(rs); err != nil {
					return nil, nil, err
				}
				id, err := newID(s.ids, cmd.Reminder, domain.ReminderIDFrom, "a reminder")
				if err != nil {
					return nil, nil, err
				}
				occurrence, err := s.planOccurrence(ctx, cmd.Key)
				if err != nil {
					return nil, nil, err
				}
				created, err := domain.PlannedReminder(id, occurrence, task, actor.Principal, at, now)
				return nil, []domain.Reminder{created}, err
			}
		})
}

// UpdateReminder moves the caller's reminder to cmd.At, an explicit time
// change ([domain.Reminder.Reschedule]): a new generation replaces the
// open occurrence, so a notification of the old time is stale, and a
// snooze of it ends. It takes no expected revision: the command names the
// reminder's whole new plan, and a snooze or an acknowledgement in between
// is bookkeeping it replaces. A done reminder is active again, within the
// cap of live reminders. A reminder that already alerts at the instant is
// unchanged.
func (s *Service) UpdateReminder(ctx context.Context, actor Actor, cmd UpdateReminder) (MutationResult, error) {
	if err := requireReminderCommand(cmd.Workspace, cmd.Key, cmd.ID, cmd.Reminder); err != nil {
		return MutationResult{}, err
	}
	if cmd.At.IsZero() {
		return MutationResult{}, errRemindAtRequired()
	}
	at := domain.Instant(cmd.At)
	hash, err := requestHash(CommandUpdateReminder, cmd.Workspace, struct {
		ID       string `json:"id"`
		Reminder string `json:"reminder_id"`
		At       string `json:"remind_at"`
	}{cmd.ID.String(), cmd.Reminder.String(), at.Format(time.RFC3339Nano)})
	if err != nil {
		return MutationResult{}, err
	}
	return s.planReminders(ctx, actor, CommandUpdateReminder, cmd.Workspace, cmd.Key, cmd.ID, hash,
		func(ctx context.Context, tx ReadTx, now time.Time) reminderChange {
			return func(task domain.Task, rs []domain.Reminder) ([]domain.Reminder, []domain.Reminder, error) {
				m, err := editableReminder(ctx, tx, task, actor.Principal, cmd.Reminder)
				if err != nil {
					return nil, nil, err
				}
				occurrence, err := s.planOccurrence(ctx, cmd.Key)
				if err != nil {
					return nil, nil, err
				}
				next, changed, err := m.Reschedule(at, occurrence, task, now)
				if err != nil || !changed {
					return nil, nil, err
				}
				if m.Record().State == domain.ReminderDone {
					if err := belowReminderCap(rs); err != nil {
						return nil, nil, err
					}
				}
				return []domain.Reminder{next}, nil, nil
			}
		})
}

// DeleteReminder removes the caller's reminder: it is canceled with its
// open occurrence, and no task shows it any more. Like
// [Service.UpdateReminder] it takes no expected revision. It works on a
// task in any state, since removing a reminder never alerts anyone; a
// reminder that is done or already removed is unchanged.
func (s *Service) DeleteReminder(ctx context.Context, actor Actor, cmd DeleteReminder) (MutationResult, error) {
	if err := requireReminderCommand(cmd.Workspace, cmd.Key, cmd.ID, cmd.Reminder); err != nil {
		return MutationResult{}, err
	}
	hash, err := requestHash(CommandDeleteReminder, cmd.Workspace, struct {
		ID       string `json:"id"`
		Reminder string `json:"reminder_id"`
	}{cmd.ID.String(), cmd.Reminder.String()})
	if err != nil {
		return MutationResult{}, err
	}
	return s.planReminders(ctx, actor, CommandDeleteReminder, cmd.Workspace, cmd.Key, cmd.ID, hash,
		func(ctx context.Context, tx ReadTx, now time.Time) reminderChange {
			return func(task domain.Task, _ []domain.Reminder) ([]domain.Reminder, []domain.Reminder, error) {
				m, err := editableReminder(ctx, tx, task, actor.Principal, cmd.Reminder)
				if err != nil {
					return nil, nil, err
				}
				return reminderChanges([]domain.Reminder{m}, func(m domain.Reminder) (domain.Reminder, bool) { return m.Remove(now) }), nil, nil
			}
		})
}

// planReminders runs a command that plans the caller's reminders of a
// task: change, made in the command's transaction at its time, decides
// what the command does to them ([changeReminders]).
func (s *Service) planReminders(
	ctx context.Context, actor Actor, command string, ws domain.WorkspaceID, key domain.IdempotencyKey, id domain.TaskID, hash string,
	change func(ctx context.Context, tx ReadTx, now time.Time) reminderChange,
) (MutationResult, error) {
	return s.mutate(ctx, actor, mutation{
		command: command, workspace: ws, key: key, hash: hash, target: taskTarget(id),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return changeReminders(ctx, tx, actor, ws, id, Alert{}, nil, change(ctx, tx, now))
		},
	})
}

// requireReminderCommand checks the members every command on one reminder
// of a task needs.
func requireReminderCommand(ws domain.WorkspaceID, key domain.IdempotencyKey, id domain.TaskID, reminder domain.ReminderID) error {
	if err := requireTaskCommand(ws, key, id); err != nil {
		return err
	}
	if reminder.IsZero() {
		return domain.Invalid("reminder_id", domain.ReasonRequired, "the reminder ID is required")
	}
	return nil
}

func errRemindAtRequired() error {
	return domain.Invalid("remind_at", domain.ReasonRequired, "the reminder needs the time it alerts at")
}

// reminderArg is a reminder ID as a member of a request hash: "" for the
// zero ID, which the hash then leaves out.
func reminderArg(id domain.ReminderID) string {
	if id.IsZero() {
		return ""
	}
	return id.String()
}

// ownReminder returns the recipient's reminder of the task with the ID,
// in any state. A reminder of another task or of another recipient is not
// found.
func ownReminder(
	ctx context.Context, tx ReadTx, task domain.Task, recipient domain.PrincipalID, id domain.ReminderID,
) (domain.Reminder, error) {
	m, err := tx.Reminder(ctx, task.WorkspaceID(), id)
	if err == nil && (m.Record().TaskID != task.ID() || m.Record().Recipient != recipient) {
		err = errx.Classify(errors.New("the reminder "+id.String()+" is not one of the task's"), ErrNotFound)
	}
	return m, err
}

func editableReminder(ctx context.Context, tx ReadTx, task domain.Task, recipient domain.PrincipalID, id domain.ReminderID,
) (domain.Reminder, error) {
	m, err := ownReminder(ctx, tx, task, recipient, id)
	if err != nil {
		return m, err
	}
	_, linked, err := tx.ReviewForReminder(ctx, task.WorkspaceID(), id)
	if err != nil {
		return domain.Reminder{}, err
	}
	if linked {
		return domain.Reminder{}, domain.Invalid("reminder_id", domain.ReasonInvalidTransition, "change this alert from its review")
	}
	return m, nil
}

// belowReminderCap refuses one more live reminder for a task that has
// rs, its live reminders for one recipient.
func belowReminderCap(rs []domain.Reminder) error {
	if len(rs) >= domain.MaxReminders {
		return domain.Invalid("id", domain.ReasonInvalidValue,
			"a task has at most "+strconv.Itoa(domain.MaxReminders)+" reminders, and this one has them all")
	}
	return nil
}

// occurrenceID draws the ID of a new occurrence.
func (s *Service) occurrenceID() (domain.OccurrenceID, error) {
	return newID(s.ids, domain.OccurrenceID{}, domain.OccurrenceIDFrom, "an occurrence")
}
