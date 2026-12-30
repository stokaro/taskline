package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ContextChangeService reads and acknowledges exact scoped context changes.
type ContextChangeService interface {
	Attention(ctx context.Context, actor application.Actor, q application.AttentionQuery) (*application.AttentionRule, error)
	SetAttention(ctx context.Context, actor application.Actor, cmd application.SetAttention) (application.MutationResult, error)
	RecordContextFeedback(ctx context.Context, actor application.Actor, cmd application.ContextFeedback) (application.MutationResult, error)
	ListContextChanges(ctx context.Context, actor application.Actor, q application.ContextChangeQuery) (application.ContextChangePage, error)
	MarkContextSeen(ctx context.Context, actor application.Actor, cmd application.MarkContextSeen) (application.MutationResult, error)
}

func (s *Server) contextChanges(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ContextChangesParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	target, errs := parseTarget(errs, p.TaskID, p.GroupID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	page, err := s.cfg.Service.ListContextChanges(ctx, actor, application.ContextChangeQuery{
		Workspace: ws, Target: target, After: p.After, Limit: p.Limit, Held: p.Held,
	})
	if err != nil {
		return nil, err
	}
	out := ipc.ContextChangesResult{
		Gaps: page.Gaps, Changes: make([]ipc.ContextChange, 0, len(page.Changes)),
		More: page.More, CoverageIncomplete: page.CoverageIncomplete,
	}
	for i := range page.Changes {
		change := &page.Changes[i]
		row := ipc.ContextChange{
			ID: change.Change.Sequence, ChangedAt: change.Change.ChangedAt, Statement: ipc.ContextItemViewOf(change.View),
			SourceURL: change.SourceURL, Feedback: change.Change.Feedback,
			FeedbackReason: change.Change.FeedbackReason, DeferredUntil: change.Change.DeferredUntil,
		}
		if ref := change.Change.Source; !ref.Evidence.IsZero() {
			row.Source = &ipc.ContextEvidenceRef{EvidenceID: ref.Evidence.String(), Revision: int64(ref.Revision)}
		}
		out.Changes = append(out.Changes, row)
	}
	return out, nil
}

func (s *Server) markContextSeen(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.MarkContextSeenParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	key, errs := parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	target, errs := parseTarget(errs, p.TaskID, p.GroupID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.MarkContextSeen(ctx, actor, application.MarkContextSeen{
		Workspace: ws, Key: key, Target: target, ChangeIDs: p.ChangeIDs,
	}))
}

func (s *Server) contextFeedback(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ContextFeedbackParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	key, errs := parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	target, errs := parseTarget(errs, p.TaskID, p.GroupID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.RecordContextFeedback(ctx, actor, application.ContextFeedback{
		Workspace: ws, Key: key, Target: target, ChangeIDs: p.ChangeIDs,
		Decision: application.FeedbackDecision{Action: p.Action, DeferSeconds: p.DeferSeconds, Reason: p.Reason},
	}))
}

func (s *Server) getAttention(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.GetAttentionParams
	ws, err := workspaceParams(params, &p, func() string { return p.WorkspaceID })
	if err != nil {
		return nil, err
	}
	out, err := s.cfg.Service.Attention(ctx, actor, application.AttentionQuery{
		Workspace: ws, AttentionScope: p.AttentionScope, Revision: p.Revision,
	})
	return ipc.GetAttentionResult{Configured: out != nil, Attention: out}, err
}

func (s *Server) setAttention(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetAttentionParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	key, errs := parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.SetAttention(ctx, actor, application.SetAttention{Workspace: ws, Key: key, AttentionEdit: p.AttentionEdit}))
}
