package application_test

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

func (tx *memTx) ReviewCondition(_ context.Context, ws domain.WorkspaceID, task domain.TaskID, recipient domain.PrincipalID,
) (domain.ReviewCondition, bool, error) {
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Task == task && r.Recipient == recipient {
			return r, true, nil
		}
	}
	return domain.ReviewCondition{}, false, nil
}

func (tx *memTx) Reviews(_ context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, after domain.ReviewConditionID,
	limit int,
) ([]domain.ReviewCondition, error) {
	var reviews []domain.ReviewCondition
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Recipient == recipient && r.ID.String() > after.String() {
			reviews = append(reviews, r)
		}
	}
	slices.SortFunc(reviews, func(a, b domain.ReviewCondition) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return reviews[:min(limit, len(reviews))], nil
}

func (tx *memTx) ReviewsDue(_ context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID, now time.Time,
	limit int,
) ([]domain.ReviewCondition, error) {
	var reviews []domain.ReviewCondition
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Recipient == recipient && r.StatusAt(now) == domain.ReviewDue {
			reviews = append(reviews, r)
		}
	}
	slices.SortFunc(reviews, func(a, b domain.ReviewCondition) int {
		return cmp.Or(a.ReviewAt.Compare(b.ReviewAt), cmp.Compare(a.Task.String(), b.Task.String()))
	})
	return reviews[:min(limit, len(reviews))], nil
}

func (tx *memTx) ReviewTimes(_ context.Context, ws domain.WorkspaceID, recipient domain.PrincipalID,
	tasks []domain.TaskID,
) (map[domain.TaskID]time.Time, error) {
	out := map[domain.TaskID]time.Time{}
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Recipient == recipient && r.State == domain.ReviewWaiting && slices.Contains(tasks, r.Task) {
			out[r.Task] = r.ReviewAt
		}
	}
	return out, nil
}

func (tx *memTx) ReviewForReminder(_ context.Context, ws domain.WorkspaceID, reminder domain.ReminderID,
) (domain.ReviewCondition, bool, error) {
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Reminder == reminder {
			return r, true, nil
		}
	}
	return domain.ReviewCondition{}, false, nil
}

func (tx *memTx) SaveReview(ctx context.Context, r domain.ReviewCondition) error {
	held, found, err := tx.ReviewCondition(ctx, r.Workspace, r.Task, r.Recipient)
	if err != nil {
		return err
	}
	if (found && held.ID != r.ID) || r.Revision != held.Revision+1 {
		return application.ErrRevisionConflict
	}
	if tx.s.collection.reviews == nil {
		tx.s.collection.reviews = map[domain.ReviewConditionID]domain.ReviewCondition{}
	}
	tx.s.collection.reviews[r.ID] = r
	return nil
}

func (tx *memTx) MatchingReviews(_ context.Context, event application.ReviewObservation, limit int) ([]domain.ReviewCondition, error) {
	var out []domain.ReviewCondition
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace != event.Workspace || r.State != domain.ReviewWaiting || !r.StartedAt.Before(event.At) {
			continue
		}
		p := r.Predicate
		if p.ExpectedActor == "" {
			p.ExpectedActor = event.Predicate.ExpectedActor
		}
		if p == event.Predicate {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b domain.ReviewCondition) int { return cmp.Compare(a.ID.String(), b.ID.String()) })
	return out[:min(limit, len(out))], nil
}

func (tx *memTx) OpenReviewsOnTask(_ context.Context, ws domain.WorkspaceID, task domain.TaskID) ([]domain.ReviewCondition, error) {
	var out []domain.ReviewCondition
	for id := range tx.s.collection.reviews {
		r := tx.s.collection.reviews[id]
		if r.Workspace == ws && r.Task == task && r.State == domain.ReviewWaiting {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b domain.ReviewCondition) int { return cmp.Compare(a.Recipient.String(), b.Recipient.String()) })
	return out, nil
}
