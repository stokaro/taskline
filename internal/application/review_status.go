package application

import (
	"cmp"
	"context"
	"time"

	"github.com/stokaro/taskline/internal/domain"
)

// ResolveReview records the caller's decision on a pending follow-up.
type ResolveReview struct {
	Workspace domain.WorkspaceID
	Key       domain.IdempotencyKey
	Task      domain.TaskID
	Expected  domain.Revision
	State     domain.ReviewState
}

// ResolveReview closes a review and its alert without changing task status.
func (s *Service) ResolveReview(ctx context.Context, actor Actor, cmd ResolveReview) (MutationResult, error) {
	if err := requireTaskCommand(cmd.Workspace, cmd.Key, cmd.Task); err != nil {
		return MutationResult{}, err
	}
	if cmd.Expected < 1 || (cmd.State != domain.ReviewSatisfied && cmd.State != domain.ReviewCanceled) {
		return MutationResult{}, domain.Invalid("state", domain.ReasonInvalidValue, "select the reviewed revision and resolution")
	}
	hash, err := requestHash(CommandResolveReview, cmd.Workspace, struct {
		Task     string             `json:"task_id"`
		Expected domain.Revision    `json:"expected_revision"`
		State    domain.ReviewState `json:"state"`
	}{cmd.Task.String(), cmd.Expected, cmd.State})
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandResolveReview, workspace: cmd.Workspace, key: cmd.Key, hash: hash, target: taskTarget(cmd.Task),
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			return resolveReview(ctx, tx, actor, cmd, now)
		},
	})
}

func resolveReview(ctx context.Context, tx Tx, actor Actor, cmd ResolveReview, now time.Time) (applied, error) {
	task, err := tx.Task(ctx, cmd.Workspace, cmd.Task)
	if err != nil {
		return applied{}, err
	}
	r, err := expectedReview(ctx, tx, task, actor.Principal, cmd.Expected)
	if err != nil {
		return applied{}, err
	}
	if r.State != domain.ReviewWaiting {
		return applied{}, domain.Invalid("state", domain.ReasonInvalidTransition, "the review is already closed")
	}
	r.Revision++
	r.State, r.ResolvedBy, r.UpdatedAt = cmd.State, actor.Principal, now
	return saveReviewWithoutAlert(ctx, tx, task, r, now)
}

func closeTaskReviews(ctx context.Context, tx Tx, task domain.Task, now time.Time) ([]AuditEntry, error) {
	reviews, err := tx.OpenReviewsOnTask(ctx, task.WorkspaceID(), task.ID())
	if err != nil {
		return nil, err
	}
	var touched []AuditEntry
	for i := range reviews {
		r := &reviews[i]
		r.State, r.ResolvedBy, r.UpdatedAt = domain.ReviewCanceled, task.Record().UpdatedBy, now
		r.Revision++
		saved, err := saveReviewWithoutAlert(ctx, tx, task, *r, now)
		if err != nil {
			return nil, err
		}
		touched = append(touched, saved.touched...)
	}
	return touched, nil
}

func staleReviewAlert(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, o StoredOccurrence) (bool, error) {
	review, found, err := tx.ReviewForReminder(ctx, ws, o.Reminder)
	if err != nil || !found {
		return false, err
	}
	if review.State != domain.ReviewWaiting || o.State == domain.OccurrenceCanceled || o.State == domain.OccurrenceSuperseded {
		return true, nil
	}
	m, err := tx.Reminder(ctx, ws, o.Reminder)
	if err != nil {
		return false, err
	}
	plan := m.Record()
	return plan.Current.ID != o.ID || plan.State == domain.ReminderCanceled || !plan.At.Equal(review.ReviewAt), nil
}

// ListReviews selects reviews belonging to the caller, optionally for one task.
type ListReviews struct {
	Workspace domain.WorkspaceID
	Task      domain.TaskID
	After     domain.ReviewConditionID
	Limit     int
}

// ReviewView is the recorded review and its current attention and alert states.
type ReviewView struct {
	Review      domain.ReviewCondition
	State       domain.ReviewState
	Alert       bool
	SourceCheck ReviewSourceCheck
}

// ReviewPage reports a bounded page of the caller's reviews.
type ReviewPage struct {
	Reviews []ReviewView
	More    bool
}

// MaxReviewPage bounds a review result with its source predicates.
const MaxReviewPage = 20

// ListReviews computes due state using the service clock and exposes the
// current reminder plan independently of the review time.
func (s *Service) ListReviews(ctx context.Context, actor Actor, q ListReviews) (ReviewPage, error) {
	if q.Workspace.IsZero() {
		return ReviewPage{}, domain.Invalid("workspace_id", domain.ReasonRequired, "the workspace ID is missing")
	}
	limit := cmp.Or(q.Limit, MaxReviewPage)
	if limit < 1 || limit > MaxReviewPage {
		return ReviewPage{}, domain.Invalid("limit", domain.ReasonInvalidValue, "select a review page of up to 20 items")
	}
	var out ReviewPage
	err := s.store.View(ctx, func(ctx context.Context, tx ReadTx) error {
		if _, denied := authorize(ctx, tx, q.Workspace, actor, domain.ScopeRead); denied != nil {
			return denied
		}
		var readErr error
		out, readErr = listReviewPage(ctx, tx, q, actor.Principal, s.now(), limit)
		return readErr
	})
	if err != nil {
		return ReviewPage{}, err
	}
	return out, nil
}

func listReviewPage(ctx context.Context, tx ReadTx, q ListReviews, recipient domain.PrincipalID, now time.Time,
	limit int,
) (ReviewPage, error) {
	reviews, err := reviewPageRows(ctx, tx, q, recipient, limit+1)
	if err != nil {
		return ReviewPage{}, err
	}
	page := ReviewPage{More: len(reviews) > limit}
	for i := range reviews[:min(limit, len(reviews))] {
		r := &reviews[i]
		v := ReviewView{Review: *r, State: r.StatusAt(now)}
		if !r.Reminder.IsZero() {
			m, err := tx.Reminder(ctx, r.Workspace, r.Reminder)
			if err != nil {
				return ReviewPage{}, err
			}
			v.Alert = m.Record().State == domain.ReminderActive
		}
		check, err := reviewSourceCheck(ctx, tx, r)
		if err != nil {
			return ReviewPage{}, err
		}
		v.SourceCheck = check
		page.Reviews = append(page.Reviews, v)
	}
	return page, nil
}

func reviewPageRows(ctx context.Context, tx ReadTx, q ListReviews, recipient domain.PrincipalID,
	limit int,
) ([]domain.ReviewCondition, error) {
	if q.Task.IsZero() {
		return tx.Reviews(ctx, q.Workspace, recipient, q.After, limit)
	}
	r, found, err := tx.ReviewCondition(ctx, q.Workspace, q.Task, recipient)
	if err != nil || !found || r.ID.String() <= q.After.String() {
		return nil, err
	}
	return []domain.ReviewCondition{r}, nil
}

func readTaskAttention(ctx context.Context, tx ReadTx, e *TaskEntity, recipient domain.PrincipalID) error {
	task := e.Task
	reminders, err := tx.Reminders(ctx, task.WorkspaceID(), task.ID(), recipient)
	if err != nil {
		return err
	}
	e.Reminders = reminders
	if !task.Alertable() {
		return nil
	}
	return readReviewTime(ctx, tx, e, recipient)
}

func readReviewTime(ctx context.Context, tx ReadTx, e *TaskEntity, recipient domain.PrincipalID) error {
	task := e.Task
	r, found, err := tx.ReviewCondition(ctx, task.WorkspaceID(), task.ID(), recipient)
	if found && r.State == domain.ReviewWaiting {
		e.ReviewAt = r.ReviewAt
	}
	return err
}

func reviewTimesOf(ctx context.Context, tx ReadTx, ws domain.WorkspaceID, recipient domain.PrincipalID,
	tasks []domain.Task,
) (map[domain.TaskID]time.Time, error) {
	ids := make([]domain.TaskID, 0, len(tasks))
	for i := range tasks {
		if tasks[i].Alertable() {
			ids = append(ids, tasks[i].ID())
		}
	}
	return tx.ReviewTimes(ctx, ws, recipient, ids)
}
