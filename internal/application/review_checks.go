package application

import (
	"context"
	"errors"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ReviewCheckLead is how early the source scheduler can check a declared
// wait before the review comes due. A missed window permits one catch-up.
func ReviewCheckLead() time.Duration { return 10 * time.Minute }

// ReviewSourceStatus describes the coverage of the relevant source check.
type ReviewSourceStatus string

// Only complete coverage of the selected scope counts as checked.
const (
	ReviewSourceDeferred    ReviewSourceStatus = "deferred"
	ReviewSourceQueued      ReviewSourceStatus = "queued"
	ReviewSourceChecking    ReviewSourceStatus = "checking"
	ReviewSourcePartial     ReviewSourceStatus = "partial"
	ReviewSourceChecked     ReviewSourceStatus = "checked"
	ReviewSourceUnavailable ReviewSourceStatus = "unavailable"
)

// ReviewSourceCheck is derived from the source run, without asserting
// that a reply is absent. Its timestamps refer to the read, not the review.
type ReviewSourceCheck struct {
	Status    ReviewSourceStatus
	StartedAt time.Time
	EndedAt   time.Time
}

func prepareReviewChecks(ctx context.Context, tx Tx, ws domain.WorkspaceID, owner domain.PrincipalID, now time.Time) error {
	reviews, err := tx.ReviewsToCheck(ctx, ws, owner, now.Add(ReviewCheckLead()), MaxReviewPage)
	if err != nil {
		return err
	}
	for i := range reviews {
		r := &reviews[i]
		if err := scheduleReviewCheck(ctx, tx, r, now); err != nil {
			return err
		}
		if err := tx.RecordReviewSourceCheck(ctx, r, now); err != nil {
			return err
		}
	}
	return nil
}

func scheduleReviewCheck(ctx context.Context, tx Tx, r *domain.ReviewCondition, now time.Time) error {
	held, available, err := reviewSchedule(ctx, tx, r)
	if err != nil || !available {
		return err
	}
	since := reviewCheckSince(r)
	if held.Dirty || !held.LastCompleteAt.Before(since) ||
		(!held.Run.IsZero() && !held.LastAttemptAt.Before(since)) ||
		(!held.NextAt.IsZero() && !held.NextAt.After(r.ReviewAt)) {
		return nil
	}
	next, err := refreshed(held, now)
	if err != nil {
		return err
	}
	return tx.SaveSourceSchedule(ctx, next)
}

func reviewSchedule(ctx context.Context, tx ReadTx, r *domain.ReviewCondition) (SourceSchedule, bool, error) {
	p := r.Predicate
	conn, err := tx.SourceConnection(ctx, r.Workspace, p.Connection)
	if errors.Is(err, ErrNotFound) || (err == nil && !conn.Selects(p.Resource)) {
		return SourceSchedule{}, false, nil
	}
	if err != nil {
		return SourceSchedule{}, false, err
	}
	sc, found, err := tx.SourceSchedule(ctx, r.Workspace, p.Connection, p.Resource)
	return sc, found && sc.Enabled, err
}

func reviewCheckSince(r *domain.ReviewCondition) time.Time {
	start := r.ReviewAt.Add(-ReviewCheckLead())
	if r.StartedAt.After(start) {
		return r.StartedAt
	}
	return start
}

func reviewSourceCheck(ctx context.Context, tx ReadTx, r *domain.ReviewCondition) (ReviewSourceCheck, error) {
	if r.Predicate.Kind == "" || r.State != domain.ReviewWaiting {
		return ReviewSourceCheck{}, nil
	}
	sc, available, err := reviewSchedule(ctx, tx, r)
	if err != nil {
		return ReviewSourceCheck{}, err
	}
	if !available {
		return ReviewSourceCheck{Status: ReviewSourceUnavailable}, nil
	}
	runs, err := tx.SourceRuns(ctx, r.Workspace, r.Predicate.Connection, r.Predicate.Resource, 1)
	if err != nil {
		return ReviewSourceCheck{}, err
	}
	if len(runs) == 1 && !runs[0].StartedAt.Before(reviewCheckSince(r)) {
		run := runs[0]
		return ReviewSourceCheck{Status: reviewRunStatus(run), StartedAt: run.StartedAt, EndedAt: run.FinishedAt}, nil
	}
	if sc.Dirty {
		return ReviewSourceCheck{Status: ReviewSourceQueued}, nil
	}
	return ReviewSourceCheck{Status: ReviewSourceDeferred}, nil
}

func reviewRunStatus(run SourceRun) ReviewSourceStatus {
	if run.State == RunStateRunning {
		return ReviewSourceChecking
	}
	if run.Coverage == CoverageBlocked {
		return ReviewSourceUnavailable
	}
	if run.State == RunStateSucceeded && run.Coverage == CoverageComplete && !run.InFlight {
		return ReviewSourceChecked
	}
	if run.Coverage == CoveragePartial || run.InFlight {
		return ReviewSourcePartial
	}
	return ReviewSourceDeferred
}
