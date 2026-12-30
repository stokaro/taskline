package local

import (
	"context"
	"encoding/json/jsontext"
	"errors"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ContextService runs the commands and the query of resume notes and the
// current context.
type ContextService interface {
	ParkContext(ctx context.Context, actor application.Actor, cmd application.ParkContext) (application.MutationResult, error)
	ResumeContext(ctx context.Context, actor application.Actor, cmd application.ResumeContext) (application.MutationResult, error)
	GetContext(ctx context.Context, actor application.Actor, q application.GetContext) (application.ContextCard, bool, error)
	RecentContexts(ctx context.Context, actor application.Actor, ws domain.WorkspaceID) ([]application.RecentContext, error)
}

// contextHandler returns the handler of a context method, or nil for
// another method.
func (s *Server) contextHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodContextPark:
		return s.parkContext
	case ipc.MethodContextResume:
		return s.resumeContext
	case ipc.MethodContextGet:
		return s.getContext
	case ipc.MethodContextRecent:
		return s.recentContexts
	default:
		return s.reviewHandler(method)
	}
}

func (s *Server) reviewHandler(method string) handlerFunc {
	switch method {
	case ipc.MethodContextChanges:
		return s.contextChanges
	case ipc.MethodAttentionGet:
		return s.getAttention
	case ipc.MethodAttentionSet:
		return s.setAttention
	case ipc.MethodContextFeedback:
		return s.contextFeedback
	case ipc.MethodContextMarkSeen:
		return s.markContextSeen
	case ipc.MethodContextItemsGet:
		return s.getContextItem
	case ipc.MethodContextItemsList:
		return s.listContextItems
	case ipc.MethodContextItemsRecord:
		return s.recordContextItem
	case ipc.MethodReviewsList:
		return s.listReviews
	case ipc.MethodReviewsSet:
		return s.setReview
	case ipc.MethodReviewsResolve:
		return s.resolveReview
	default:
		return nil
	}
}

// parseTarget parses the task_id and the group_id of a context method,
// of which at most one may be given. Neither leaves the zero target, which
// the commands refuse and context.get reads as the current context.
func parseTarget(errs []error, taskID, groupID string) (domain.ContextTarget, []error) {
	if taskID != "" && groupID != "" {
		return domain.ContextTarget{}, append(errs, domain.Invalid("group_id", domain.ReasonInvalidValue,
			"a context is a task or a group; give the task_id or the group_id, not both"))
	}
	task, errs := parseOptional(errs, "task_id", taskID, domain.ParseTaskID)
	if !task.IsZero() {
		return domain.TaskContext(task), errs
	}
	group, errs := parseOptional(errs, "group_id", groupID, domain.ParseGroupID)
	if !group.IsZero() {
		return domain.GroupContext(group), errs
	}
	return domain.ContextTarget{}, errs
}

func (s *Server) parkContext(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ParkContextParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	cmd := application.ParkContext{ExpectedRevision: domain.Revision(p.ExpectedRevision)}
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.Target, errs = parseTarget(errs, p.TaskID, p.GroupID)
	// An absent note is refused rather than read as the empty one, which
	// clears the note.
	if p.ResumeNote == nil {
		errs = append(errs, domain.Invalid("resume_note", domain.ReasonRequired,
			"the resume_note is required: the note to save, or an empty string to clear it"))
	} else {
		cmd.Note = *p.ResumeNote
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.ParkContext(ctx, actor, cmd))
}

func (s *Server) resumeContext(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ResumeContextParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	var cmd application.ResumeContext
	var errs []error
	cmd.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	cmd.Key, errs = parse(errs, "idempotency_key", p.IdempotencyKey, domain.ParseIdempotencyKey)
	cmd.Target, errs = parseTarget(errs, p.TaskID, p.GroupID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.ResumeContext(ctx, actor, cmd))
}

func (s *Server) getContext(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.GetContextParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	var q application.GetContext
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Target, errs = parseTarget(errs, p.TaskID, p.GroupID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	card, found, err := s.cfg.Service.GetContext(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	if !found {
		return ipc.GetContextResult{}, nil
	}
	out := ipc.ContextCardOf(card)
	return ipc.GetContextResult{Card: &out}, nil
}

func (s *Server) recentContexts(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.RecentContextsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	ws, errs := parse(nil, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	recent, err := s.cfg.Service.RecentContexts(ctx, actor, ws)
	if err != nil {
		return nil, err
	}
	out := ipc.RecentContextsResult{Contexts: make([]ipc.RecentContext, 0, len(recent))}
	for i := range recent {
		out.Contexts = append(out.Contexts, ipc.RecentContextOf(recent[i]))
	}
	return out, nil
}
