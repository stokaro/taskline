package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func (s *Server) manageAgents(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	if s.cfg.Agents == nil {
		return nil, application.ErrForbidden
	}
	var p ipc.AgentParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, err := domain.ParseWorkspaceID(p.WorkspaceID)
	if err != nil {
		return nil, invalidParams(err)
	}
	if authErr := s.cfg.Service.AuthorizeAgentAdmin(ctx, actor, ws); authErr != nil {
		return nil, authErr
	}
	who := actor.Principal.String()
	if !actor.Client.IsZero() {
		who += "/" + actor.Client.String()
	}
	result, err := s.cfg.Agents.Manage(ctx, who, p.Command)
	if errors.Is(err, agents.ErrRevision) {
		return nil, application.ErrRevisionConflict
	}
	return ipc.AgentResult(result), err
}
