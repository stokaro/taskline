package local

import (
	"context"
	"encoding/json/jsontext"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// ReviewService exposes review timing and decisions for the caller's tasks.
type ReviewService interface {
	ListReviews(ctx context.Context, actor application.Actor, q application.ListReviews) (application.ReviewPage, error)
	SetReview(ctx context.Context, actor application.Actor, cmd application.SetReview) (application.MutationResult, error)
	ResolveReview(ctx context.Context, actor application.Actor, cmd application.ResolveReview) (application.MutationResult, error)
}

func (s *Server) listReviews(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ListReviewsParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	q := application.ListReviews{Limit: p.Limit}
	var errs []error
	q.Workspace, errs = parse(errs, "workspace_id", p.WorkspaceID, domain.ParseWorkspaceID)
	q.Task, errs = parseOptional(errs, "task_id", p.TaskID, domain.ParseTaskID)
	q.After, errs = parseOptional(errs, "after_id", p.AfterID, domain.ParseReviewConditionID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	page, err := s.cfg.Service.ListReviews(ctx, actor, q)
	if err != nil {
		return nil, err
	}
	reviews := make([]ipc.ListedReview, 0, len(page.Reviews))
	for i := range page.Reviews {
		v := &page.Reviews[i]
		reviews = append(reviews, ipc.ListedReview{
			Condition: ipc.ReviewConditionOf(v.Review), CurrentState: ipc.ReviewState(v.State), AlertEnabled: v.Alert,
			SourceCheck: ipc.ReviewSourceCheckOf(v.SourceCheck),
		})
	}
	return ipc.ListReviewsResult{Reviews: reviews, More: page.More}, nil
}

func (s *Server) setReview(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.SetReviewParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	change, errs := parseRevisionChange(ipc.ChangeTaskParams{
		WorkspaceID: p.WorkspaceID, ID: p.TaskID, IdempotencyKey: p.IdempotencyKey, ExpectedRevision: p.ExpectedRevision,
	}, domain.ParseTaskID)
	predicate, errs := parseReviewPredicate(errs, p.Predicate)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.SetReview(ctx, actor, application.SetReview{
		Workspace: change.workspace, Key: change.key, Task: change.id, Expected: change.revision,
		At: p.ReviewAt, Zone: p.TimeZone, Predicate: predicate, Alert: p.Alert,
	}))
}

func parseReviewPredicate(errs []error, p *ipc.ReviewPredicate) (domain.ReviewPredicate, []error) {
	if p == nil {
		return domain.ReviewPredicate{}, errs
	}
	id, errs := parse(errs, "predicate.connection_id", p.ConnectionID, domain.ParseSourceConnectionID)
	return domain.ReviewPredicate{
		Kind: domain.ReviewPredicateKind(p.Kind), Connection: id, Resource: p.Resource, Thread: p.Thread,
		ExternalID: p.ExternalID, ExpectedActor: p.ExpectedActor,
	}, errs
}

func (s *Server) resolveReview(ctx context.Context, actor application.Actor, params jsontext.Value) (any, error) {
	var p ipc.ResolveReviewParams
	if err := decodeParams(params, &p); err != nil {
		return nil, invalidParams(err)
	}
	change, errs := parseRevisionChange(ipc.ChangeTaskParams{
		WorkspaceID: p.WorkspaceID, ID: p.TaskID, IdempotencyKey: p.IdempotencyKey, ExpectedRevision: p.ExpectedRevision,
	}, domain.ParseTaskID)
	if err := domain.JoinInvalid(errs...); err != nil {
		return nil, err
	}
	return s.mutated(s.cfg.Service.ResolveReview(ctx, actor, application.ResolveReview{
		Workspace: change.workspace, Key: change.key, Task: change.id, Expected: change.revision, State: domain.ReviewState(p.State),
	}))
}
