package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// FlowService is the workspace's administrative rule registry.
type FlowService interface {
	DefineFlow(ctx context.Context, actor application.Actor, cmd application.FlowCommand, definition string, fixture flows.Event) (
		application.MutationResult, error)
	ShadowFlow(ctx context.Context, actor application.Actor, cmd application.FlowCommand, evidence domain.EvidenceID) (
		application.MutationResult, error)
	ActivateFlow(ctx context.Context, actor application.Actor, cmd application.FlowCommand) (application.MutationResult, error)
	GetFlow(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id string, version int64) (application.FlowEntity, error)
	ListFlowEvaluations(ctx context.Context, actor application.Actor, ws domain.WorkspaceID, id string, limit int) (
		[]application.FlowEvaluation, error)
}

func (s *Server) flowHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodFlowsDefine:
		return s.defineFlow
	case ipc.MethodFlowsShadow:
		return s.shadowFlow
	case ipc.MethodFlowsActivate:
		return s.activateFlow
	case ipc.MethodFlowsGet:
		return s.getFlow
	case ipc.MethodFlowsRuns:
		return s.flowRuns
	case ipc.MethodFlowsSuggest:
		return s.suggestFlow
	default:
		return nil
	}
}

func flowCommand(p ipc.FlowChangeParams) (application.FlowCommand, error) {
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	key, errs := parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	return application.FlowCommand{
		Workspace: ws, Key: key, ID: p.FlowID, Expected: domain.Revision(p.ExpectedRevision), Version: p.Version,
	}, domain.JoinInvalid(errs...)
}

func (s *Server) defineFlow(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.DefineFlowParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, err := flowCommand(p.Change)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.DefineFlow(ctx, actor, cmd, p.Definition, p.Fixture))
}

func (s *Server) shadowFlow(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.ShadowFlowParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, err := flowCommand(p.Change)
	evidence, errs := parse(nil, "evidence_id", p.EvidenceID, domain.ParseEvidenceID)
	if paramsErr := errors.Join(err, domain.JoinInvalid(errs...)); paramsErr != nil {
		return nil, paramsErr
	}
	return s.mutated(s.cfg.Service.ShadowFlow(ctx, actor, cmd, evidence))
}

func (s *Server) activateFlow(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.FlowChangeParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd, err := flowCommand(p)
	if err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.ActivateFlow(ctx, actor, cmd))
}

func (s *Server) getFlow(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.GetFlowParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	result, err := s.cfg.Service.GetFlow(ctx, actor, ws, p.FlowID, p.Version)
	return ipc.FlowSelectionOf(result), err
}

func (s *Server) flowRuns(ctx context.Context, actor application.Actor, raw jsontext.Value) (any, error) {
	var p ipc.FlowRunsParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	result, err := s.cfg.Service.ListFlowEvaluations(ctx, actor, ws, p.FlowID, p.Limit)
	return ipc.FlowRunsOf(result), err
}
