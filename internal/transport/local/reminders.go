package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ReminderService is the part of the command layer that changes the
// caller's reminders of a task (docs/data-model.md §7).
type ReminderService interface {
	SnoozeTask(ctx context.Context, actor application.Actor, cmd application.SnoozeTask) (application.MutationResult, error)
	EndSnooze(ctx context.Context, actor application.Actor, cmd application.EndSnooze) (application.MutationResult, error)
	AcknowledgeReminder(ctx context.Context, actor application.Actor, cmd application.AcknowledgeReminder) (
		application.MutationResult, error)
	CreateReminder(ctx context.Context, actor application.Actor, cmd application.CreateReminder) (application.MutationResult, error)
	UpdateReminder(ctx context.Context, actor application.Actor, cmd application.UpdateReminder) (application.MutationResult, error)
	DeleteReminder(ctx context.Context, actor application.Actor, cmd application.DeleteReminder) (application.MutationResult, error)
	ListAlerts(ctx context.Context, actor application.Actor, q application.ListAlerts) (application.AlertList, error)
}

// reminderHandler returns the handler of a reminder method, or nil for
// another method.
func (s *Server) reminderHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodTasksSnooze:
		return s.snoozeTask
	case ipc.MethodTasksEndSnooze:
		return s.endSnooze
	case ipc.MethodRemindersAcknowledge:
		return s.acknowledgeReminder
	case ipc.MethodRemindersCreate:
		return s.createReminder
	case ipc.MethodRemindersUpdate:
		return s.updateReminder
	case ipc.MethodRemindersDelete:
		return s.deleteReminder
	case ipc.MethodAlertsList:
		return s.listAlerts
	default:
		return nil
	}
}

func (s *Server) snoozeTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SnoozeTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ref, errs := taskRefOf(p.WorkspaceID, p.IdempotencyKey, p.ID)
	cmd := application.SnoozeTask{Workspace: ref.ws, Key: ref.key, ID: ref.id}
	cmd.Until, errs = parseUntil(errs, p.Until)
	cmd.Alert, errs = optionalAlert(errs, p.OccurrenceID, p.Generation)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ctx = application.WithReminderPlan(ctx, p.ExpectedPlan)
	return s.mutated(s.cfg.Service.SnoozeTask(ctx, actor, cmd))
}

func (s *Server) endSnooze(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.EndSnoozeParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ref, errs := taskRefOf(p.WorkspaceID, p.IdempotencyKey, p.ID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ctx = application.WithReminderPlan(ctx, p.ExpectedPlan)
	return s.mutated(s.cfg.Service.EndSnooze(ctx, actor, application.EndSnooze{Workspace: ref.ws, Key: ref.key, ID: ref.id}))
}

func (s *Server) acknowledgeReminder(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.AcknowledgeReminderParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ref, errs := taskRefOf(p.WorkspaceID, p.IdempotencyKey, p.ID)
	cmd := application.AcknowledgeReminder{Workspace: ref.ws, Key: ref.key, ID: ref.id}
	cmd.Alert.Occurrence, errs = parse(errs, "occurrence_id", p.OccurrenceID, domain.ParseOccurrenceID)
	if cmd.Alert.Generation = p.Generation; p.Generation == 0 {
		errs = append(errs, domain.Invalid("generation", domain.ReasonRequired,
			"the generation is required: the one the notification carries with its occurrence, 1 or more"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.AcknowledgeReminder(ctx, actor, cmd))
}

func (s *Server) createReminder(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.CreateReminderParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	r, errs := plannedOf(p.WorkspaceID, p.IdempotencyKey, p.ID, p.ReminderID, p.RemindAt)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ctx = application.WithReminderPlan(ctx, p.ExpectedPlan)
	return s.mutated(s.cfg.Service.CreateReminder(ctx, actor, application.CreateReminder{
		Workspace: r.task.ws, Key: r.task.key, ID: r.task.id, Reminder: r.reminder, At: r.at,
	}))
}

func (s *Server) updateReminder(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.UpdateReminderParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	r, errs := plannedOf(p.WorkspaceID, p.IdempotencyKey, p.ID, p.ReminderID, p.RemindAt)
	if p.ReminderID == "" {
		errs = append(errs, domain.Invalid("reminder_id", domain.ReasonRequired, "the reminder_id is required"))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ctx = application.WithReminderPlan(ctx, p.ExpectedPlan)
	return s.mutated(s.cfg.Service.UpdateReminder(ctx, actor, application.UpdateReminder{
		Workspace: r.task.ws, Key: r.task.key, ID: r.task.id, Reminder: r.reminder, At: r.at,
	}))
}

// plannedReminder is what reminders.create and reminders.update name: the
// task, the reminder, which a create may leave out, and its instant.
type plannedReminder struct {
	task     taskRef
	reminder domain.ReminderID
	at       time.Time
}

// plannedOf parses the members of a planned reminder and returns a field
// error for each bad one. An absent reminder ID is the zero ID.
func plannedOf(ws, key, id, reminder, remindAt string) (plannedReminder, []error) {
	task, errs := taskRefOf(ws, key, id)
	p := plannedReminder{task: task}
	p.reminder, errs = parseOptional(errs, "reminder_id", reminder, domain.ParseReminderID)
	p.at, errs = parseRemindAt(errs, remindAt)
	return p, errs
}

func (s *Server) deleteReminder(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.DeleteReminderParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ref, errs := taskRefOf(p.WorkspaceID, p.IdempotencyKey, p.ID)
	cmd := application.DeleteReminder{Workspace: ref.ws, Key: ref.key, ID: ref.id}
	cmd.Reminder, errs = parse(errs, "reminder_id", p.ReminderID, domain.ParseReminderID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	ctx = application.WithReminderPlan(ctx, p.ExpectedPlan)
	return s.mutated(s.cfg.Service.DeleteReminder(ctx, actor, cmd))
}

func (s *Server) listAlerts(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListAlertsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	l, err := s.cfg.Service.ListAlerts(ctx, actor, application.ListAlerts{Workspace: ws, Limit: p.Limit})
	if err != nil {
		return nil, err
	}
	return ipc.AlertsOf(l), nil
}

// taskRef holds the identifiers every command on a task names.
type taskRef struct {
	ws  domain.WorkspaceID
	key domain.IdempotencyKey
	id  domain.TaskID
}

// taskRefOf parses the identifiers every command on a task names and
// returns a field error for each bad one.
func taskRefOf(ws, key, id string) (taskRef, []error) {
	var (
		r    taskRef
		errs []error
	)
	r.ws, errs = parse(errs, "workspace_id", ws, domain.ParseWorkspaceID)
	r.key, errs = parse(errs, "idempotency_key", key, domain.ParseIdempotencyKey)
	r.id, errs = parse(errs, "id", id, domain.ParseTaskID)
	return r, errs
}

// parseUntil parses the end of a snooze, an RFC 3339 instant, and adds a
// field error on until to errs when it is missing or not an instant.
func parseUntil(errs []error, s string) (time.Time, []error) {
	return parseInstant(errs, "until", "the snooze ends", s)
}

// parseRemindAt parses the instant of a reminder, an RFC 3339 instant,
// and adds a field error on remind_at to errs when it is missing or not
// an instant.
func parseRemindAt(errs []error, s string) (time.Time, []error) {
	return parseInstant(errs, "remind_at", "the reminder alerts", s)
}

// parseInstant parses the member field, the RFC 3339 instant at which
// what happens, and adds a field error on it to errs when it is missing
// or not an instant.
func parseInstant(errs []error, field, what, s string) (time.Time, []error) {
	if s == "" {
		return time.Time{}, append(errs, domain.Invalid(field, domain.ReasonRequired,
			"the "+field+" is required: the RFC 3339 instant "+what+", such as 2026-12-04T09:00:00+01:00"))
	}
	t, err := domain.ParseInstant(s)
	if err != nil {
		msg := "the " + field + " must be an RFC 3339 instant with an offset, such as 2026-12-04T09:00:00+01:00"
		if fe, ok := errors.AsType[*domain.FieldError](err); ok {
			msg = fe.Message
		}
		return time.Time{}, append(errs, domain.Invalid(field, domain.ReasonInvalidValue, msg))
	}
	return t, errs
}

// optionalAlert parses the occurrence a notification action may name. The
// command layer checks that the occurrence and the generation come
// together.
func optionalAlert(errs []error, occurrence string, generation int64) (application.Alert, []error) {
	a := application.Alert{Generation: generation}
	a.Occurrence, errs = parseOptional(errs, "occurrence_id", occurrence, domain.ParseOccurrenceID)
	return a, errs
}
