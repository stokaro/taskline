package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Assistant is the core's bounded assistance runner.
type Assistant interface {
	Assist(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id domain.TaskID, p ipc.AssistParams) (ipc.AssistResult, error)
}

func (s *Server) getAssistance(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.AssistanceParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	group, errs := parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.cfg.Service.AssistanceSettings(ctx, actor, ws, group)
}

func (s *Server) setAssistance(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.SetAssistanceParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	var fields map[string]jsontext.Value
	if err := decodeParams(raw, &fields); err != nil {
		return nil, invalidParams(err)
	}
	if fields["excluded"].Kind() != '[' || fields["expected_revision"].Kind() != '0' {
		return nil, domain.Invalid("excluded", domain.ReasonRequired, "send an explicit exclusion list and expected revision")
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	group, errs := parseOptional(errs, "group_id", p.GroupID, domain.ParseGroupID)
	key, errs := parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.SetAssistance(ctx, actor, application.SetAssistance{
		Workspace: ws, Group: group, Key: key, Expected: p.Expected, Excluded: p.Excluded,
	}))
}

func (s *Server) collectItems(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.CollectItemsParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "task_id", p.TaskID, domain.ParseTaskID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	guide, err := s.cfg.Service.CollectionGuide(ctx, actor, ws, id)
	if err != nil {
		return nil, err
	}
	scopes, err := s.cfg.Service.AssistScopes(ctx, actor, ws, id, domain.ScopeRead)
	return ipc.AssistResult{Guide: guide, Scopes: scopes}, err
}

func (s *Server) assist(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.AssistParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	id, errs := parse(errs, "task_id", p.TaskID, domain.ParseTaskID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	if p.Mode != "remind" && p.Mode != "gather" {
		return nil, domain.Invalid("mode", domain.ReasonInvalidValue, "choose remind or gather")
	}
	if s.cfg.Assistant == nil {
		return nil, application.ErrForbidden
	}
	result, err := s.cfg.Assistant.Assist(ctx, actor, ws, id, p)
	if result.Requested != 0 {
		select {
		case s.cfg.SourceWake <- struct{}{}:
		default:
		}
	}
	return result, err
}
