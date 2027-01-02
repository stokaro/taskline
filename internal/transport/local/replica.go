package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ErrReplicaUnavailable asks the caller to retain unsaved edits.
var ErrReplicaUnavailable = errors.New("device queue unavailable")

// Replica handles a device's private socket without running the canonical
// scheduler on a cache. Only an uncredentialed local owner can use it.
type Replica interface {
	Workspace() domain.WorkspaceID
	Supports(method string) bool
	Invoke(ctx context.Context, actor application.Actor, method string, params jsontext.Value) (any, error)
}

// Project runs the same method decoder and command handlers for an
// optimistic overlay. It cannot change an authenticated session or drain.
func (s *Server) Project(ctx context.Context, actor application.Actor, method string, params jsontext.Value) (any, error) {
	handle := s.handler(method)
	if handle == nil {
		return nil, application.ErrForbidden
	}
	return handle(ctx, actor, params)
}

func (s *Server) workspaces(ctx context.Context, actor application.Actor) ([]domain.WorkspaceID, error) {
	if s.cfg.Replica != nil {
		return []domain.WorkspaceID{s.cfg.Replica.Workspace()}, nil
	}
	return s.cfg.Service.Workspaces(ctx, actor)
}

func (s *Server) replicaMethod(method string) handlerFunc {
	return func(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
		if !actor.Client.IsZero() || !s.cfg.Replica.Supports(method) {
			return nil, application.ErrForbidden
		}
		return s.cfg.Replica.Invoke(ctx, actor, method, params)
	}
}

func (s *Server) unavailable(method string) bool {
	if s.cfg.Replica != nil {
		return !s.cfg.Replica.Supports(method)
	}
	return method == ipc.MethodAgentsManage && s.cfg.Agents == nil || method == ipc.MethodReplicaResolve || method == ipc.MethodReplicaStatus
}
