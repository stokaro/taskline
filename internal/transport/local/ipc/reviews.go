package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// MaxReviewPage is the most review conditions one response can hold.
const MaxReviewPage = application.MaxReviewPage

// Methods for independent task reviews and their optional alerts.
const (
	MethodReviewsList    = "reviews.list"
	MethodReviewsSet     = "reviews.set"
	MethodReviewsResolve = "reviews.resolve"
)

// ReviewState is the condition's current lifecycle state.
type ReviewState string

// Enum lists the review states for the protocol schema.
func (ReviewState) Enum() []string {
	return names([]domain.ReviewState{domain.ReviewWaiting, domain.ReviewDue, domain.ReviewSatisfied, domain.ReviewCanceled})
}

// ReviewPredicateKind identifies one bounded expected source event.
type ReviewPredicateKind string

// Enum lists the review predicate kinds for the protocol schema.
func (ReviewPredicateKind) Enum() []string {
	return names([]domain.ReviewPredicateKind{domain.ReviewReply, domain.ReviewSourceDone})
}

// ReviewPredicate names one thread or source object to check.
type ReviewPredicate struct {
	Kind          ReviewPredicateKind `json:"kind"`
	ConnectionID  string              `json:"connection_id" jsonschema:"format=uuid"`
	Resource      string              `json:"resource" jsonschema:"maxLength=500"`
	Thread        string              `json:"thread,omitzero" jsonschema:"maxLength=500"`
	ExternalID    string              `json:"external_id,omitzero" jsonschema:"maxLength=500"`
	ExpectedActor string              `json:"expected_actor,omitzero" jsonschema:"maxLength=320"`
}

// ReviewCondition is the recipient's review of a task and its stable alert link.
type ReviewCondition struct {
	ID         string              `json:"id" jsonschema:"format=uuid"`
	TaskID     string              `json:"task_id" jsonschema:"format=uuid"`
	Revision   int64               `json:"revision" jsonschema:"minimum=1"`
	State      ReviewState         `json:"state"`
	ReviewAt   time.Time           `json:"review_at"`
	TimeZone   string              `json:"time_zone" jsonschema:"maxLength=128"`
	StartedAt  time.Time           `json:"started_at"`
	UpdatedAt  time.Time           `json:"updated_at"`
	Predicate  *ReviewPredicate    `json:"predicate,omitzero"`
	ReminderID string              `json:"reminder_id,omitzero" jsonschema:"format=uuid"`
	ResolvedBy string              `json:"resolved_by,omitzero" jsonschema:"format=uuid"`
	Evidence   *ContextEvidenceRef `json:"evidence,omitzero"`
}

// ReviewConditionOf renders the saved condition version.
func ReviewConditionOf(r domain.ReviewCondition) ReviewCondition {
	out := ReviewCondition{
		ID: r.ID.String(), TaskID: r.Task.String(), Revision: int64(r.Revision), State: ReviewState(r.State),
		ReviewAt: r.ReviewAt, TimeZone: r.TimeZone, StartedAt: r.StartedAt, UpdatedAt: r.UpdatedAt,
		ReminderID: r.Reminder.String(), ResolvedBy: r.ResolvedBy.String(),
	}
	if p := r.Predicate; p.Kind != "" {
		out.Predicate = &ReviewPredicate{
			Kind: ReviewPredicateKind(p.Kind), ConnectionID: p.Connection.String(), Resource: p.Resource,
			Thread: p.Thread, ExternalID: p.ExternalID, ExpectedActor: p.ExpectedActor,
		}
	}
	if ref := r.Evidence; !ref.Evidence.IsZero() {
		out.Evidence = &ContextEvidenceRef{EvidenceID: ref.Evidence.String(), Revision: int64(ref.Revision)}
	}
	return out
}

// ReviewSourceStatus describes coverage from a review's selected source.
type ReviewSourceStatus string

// Enum lists the source check states for the protocol schema.
func (ReviewSourceStatus) Enum() []string {
	return names([]application.ReviewSourceStatus{
		application.ReviewSourceDeferred, application.ReviewSourceQueued, application.ReviewSourceChecking,
		application.ReviewSourcePartial, application.ReviewSourceChecked, application.ReviewSourceUnavailable,
	})
}

// ReviewSourceCheck is the status and timing of a scoped attempt.
type ReviewSourceCheck struct {
	Status    ReviewSourceStatus `json:"status"`
	StartedAt time.Time          `json:"started_at,omitzero"`
	EndedAt   time.Time          `json:"ended_at,omitzero"`
}

// ReviewSourceCheckOf renders coverage if the review has a source to check.
func ReviewSourceCheckOf(check application.ReviewSourceCheck) *ReviewSourceCheck {
	if check.Status == "" {
		return nil
	}
	return &ReviewSourceCheck{Status: ReviewSourceStatus(check.Status), StartedAt: check.StartedAt, EndedAt: check.EndedAt}
}

// ListedReview reports whether the condition is due and its plan is enabled.
type ListedReview struct {
	Condition    ReviewCondition    `json:"condition"`
	CurrentState ReviewState        `json:"current_state"`
	AlertEnabled bool               `json:"alert_enabled"`
	SourceCheck  *ReviewSourceCheck `json:"source_check,omitzero"`
}

// ListReviewsParams selects the caller's reviews or the one for a task.
type ListReviewsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	AfterID     string `json:"after_id,omitzero" jsonschema:"format=uuid"`
	Limit       int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=20"`
}

// ListReviewsResult is a bounded page of review conditions.
type ListReviewsResult struct {
	Reviews []ListedReview `json:"reviews" jsonschema:"maxItems=20"`
	More    bool           `json:"more"`
}

// SetReviewParams schedules or updates the task's review at a shown revision.
type SetReviewParams struct {
	WorkspaceID      string           `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string           `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string           `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision int64            `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	ReviewAt         time.Time        `json:"review_at"`
	TimeZone         string           `json:"time_zone,omitzero" jsonschema:"maxLength=128"`
	Alert            bool             `json:"alert,omitzero"`
	Predicate        *ReviewPredicate `json:"predicate,omitzero"`
}

// ResolveReviewParams closes the follow-up without changing the task status.
type ResolveReviewParams struct {
	WorkspaceID      string      `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string      `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID           string      `json:"task_id" jsonschema:"format=uuid"`
	ExpectedRevision int64       `json:"expected_revision" jsonschema:"minimum=1"`
	State            ReviewState `json:"state"`
}
