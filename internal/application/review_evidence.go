package application

import (
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/connectors/contract"
	"github.com/stokaro/taskline/internal/domain"
)

// ReviewObservation is a verified source event with the exact selector and
// source occurrence time used to locate reviews it could satisfy.
type ReviewObservation struct {
	Workspace domain.WorkspaceID
	Predicate domain.ReviewPredicate
	At        time.Time
}

func (c *pageCommit) resolveReviews(ctx context.Context, held, next *Evidence, change contract.Change) error {
	event := reviewObservation(held, next, change)
	if next.Resource != c.cmd.Resource || event.At.IsZero() || event.At.After(c.now) {
		return nil
	}
	var after domain.ReviewConditionID
	for read := MaxReviewPage; read == MaxReviewPage; {
		reviews, err := c.tx.MatchingReviews(ctx, event, after, MaxReviewPage)
		if err != nil {
			return err
		}
		for i := range reviews {
			after = reviews[i].ID
			if err := c.satisfyReview(ctx, &reviews[i], next); err != nil {
				return err
			}
		}
		read = len(reviews)
	}
	return nil
}

func reviewObservation(held, next *Evidence, change contract.Change) ReviewObservation {
	if next.State != EvidencePresent {
		return ReviewObservation{}
	}
	p := domain.ReviewPredicate{Connection: next.Connection, Resource: next.Resource}
	var at time.Time
	if change == contract.ChangeNew && isReply(next) {
		p.Kind, p.Thread, p.ExpectedActor = domain.ReviewReply, next.Thread, next.Author.Handle
		at = next.CreatedAt
	} else if change == contract.ChangeChanged && held.State == EvidencePresent &&
		held.Status == contract.StatusOpen && next.Status == contract.StatusDone {
		p.Kind, p.ExternalID = domain.ReviewSourceDone, next.ExternalID
		at = next.UpdatedAt
	}
	return ReviewObservation{Workspace: next.Workspace, Predicate: p, At: at}
}

func isReply(e *Evidence) bool {
	if e.Thread == "" || e.Thread == e.ExternalID {
		return false
	}
	switch e.Kind {
	case "message", "email_message", "comment", "discussion_comment":
		return true
	default:
		return false
	}
}

func (c *pageCommit) satisfyReview(ctx context.Context, r *domain.ReviewCondition, e *Evidence) error {
	task, err := c.tx.Task(ctx, r.Workspace, r.Task)
	if err != nil {
		return err
	}
	r.Revision++
	r.State, r.UpdatedAt = domain.ReviewSatisfied, c.now
	r.Evidence = domain.EvidenceRef{Evidence: e.ID, Revision: e.Revision}
	result, err := saveReviewWithoutAlert(ctx, c.tx, task, *r, c.now)
	if err != nil {
		return err
	}
	c.touched = append(c.touched, result.touched...)
	for _, derived := range result.derived {
		if !slices.Contains(c.derived, derived) {
			c.derived = append(c.derived, derived)
		}
	}
	return nil
}
