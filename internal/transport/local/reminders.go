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
	if s == "" {
		return time.Time{}, append(errs, domain.Invalid("until", domain.ReasonRequired,
			"the until is required: the RFC 3339 instant the snooze ends, such as 2026-12-04T09:00:00+01:00"))
	}
	t, err := domain.ParseInstant(s)
	if err != nil {
		msg := "the until must be an RFC 3339 instant with an offset, such as 2026-12-04T09:00:00+01:00"
		if fe, ok := errors.AsType[*domain.FieldError](err); ok {
			msg = fe.Message
		}
		return time.Time{}, append(errs, domain.Invalid("until", domain.ReasonInvalidValue, msg))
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
