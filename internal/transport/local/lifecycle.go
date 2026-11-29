package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// lifecycleHandler returns the handler of a lifecycle method other than
// tasks.complete, or nil for a method this version does not have.
func (s *Server) lifecycleHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodTasksCancel:
		return s.changeTask(domain.ActionCancel)
	case ipc.MethodTasksReopen:
		return s.reopenTask
	case ipc.MethodTasksSetStatus:
		return s.setTaskStatus
	case ipc.MethodTasksArchive:
		return s.changeTask(domain.ActionArchive)
	case ipc.MethodTasksUnarchive:
		return s.changeTask(domain.ActionUnarchive)
	case ipc.MethodTasksDelete:
		return s.changeTask(domain.ActionDelete)
	case ipc.MethodTasksRestore:
		return s.changeTask(domain.ActionRestore)
	default:
		return nil
	}
}

// changeTask returns the handler of a lifecycle method that takes no
// status.
func (s *Server) changeTask(a domain.Action) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		var p ipc.ChangeTaskParams
		if err := decodeParams(params, &p); err != nil {
			return nil, invalidParams(err)
		}
		return s.transition(ctx, actor, p, domain.Transition{Action: a})
	}
}

func (s *Server) reopenTask(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ReopenTaskParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	return s.transition(ctx, actor, p.ChangeTaskParams, domain.Transition{Action: domain.ActionReopen, Status: domain.Status(p.Status)})
}

func (s *Server) setTaskStatus(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetTaskStatusParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	return s.transition(ctx, actor, p.ChangeTaskParams, domain.Transition{Action: domain.ActionSetStatus, Status: domain.Status(p.Status)})
}

// transition parses the identifiers of a lifecycle request, reporting
// every bad one, and runs the change.
func (s *Server) transition(ctx context.Context, actor application.Actor, p ipc.ChangeTaskParams, tr domain.Transition) (any, error) {
	ch, errs := changeOf(p, nil)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	res, err := s.cfg.Service.TransitionTask(ctx, actor, application.TransitionTask{
		Workspace: ch.ws, Key: ch.key, ID: ch.id, ExpectedRevision: ch.revision, Transition: tr,
	})
	if err != nil {
		return nil, err
	}
	return ipc.MutationOf(res, s.cfg.Clock.Now()), nil
}

// change holds the members every change of an existing task names.
type change struct {
	ws       domain.WorkspaceID
	key      domain.IdempotencyKey
	id       domain.TaskID
	revision domain.Revision
}

// changeOf parses the identifiers of a change and adds a field error to
// errs for each bad one, so a request reports all of them.
func changeOf(p ipc.ChangeTaskParams, errs []error) (change, []error) {
	ch := change{revision: domain.Revision(p.ExpectedRevision)}
	ch.ws, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	ch.key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	ch.id, errs = parse(errs, "id", p.ID, domain.ParseTaskID)
	return ch, errs
}

// statusesOf converts the statuses of a list request; the command layer
// checks them.
func statusesOf(in []ipc.Status) []domain.Status {
	if len(in) == 0 {
		return nil
	}
	out := make([]domain.Status, len(in))
	for i, s := range in {
		out[i] = domain.Status(s)
	}
	return out
}
