package domain

import (
	"strings"
	"time"
)

// ReviewState describes whether an open review still needs attention.
type ReviewState string

// The states of a review. Due is derived from an open review's time.
const (
	ReviewWaiting   ReviewState = "waiting"
	ReviewDue       ReviewState = "due"
	ReviewSatisfied ReviewState = "satisfied"
	ReviewCanceled  ReviewState = "canceled"
)

// ReviewPredicateKind names one deterministic source event the review expects.
type ReviewPredicateKind string

// Event predicates supported by reviews.
const (
	ReviewReply      ReviewPredicateKind = "reply"
	ReviewSourceDone ReviewPredicateKind = "source_done"
)

// ReviewPredicate matches one configured source, one thread or object and an
// optional exact actor. A nonzero predicate cannot search arbitrary sources.
type ReviewPredicate struct {
	Kind          ReviewPredicateKind
	Connection    SourceConnectionID
	Resource      string
	Thread        string
	ExternalID    string
	ExpectedActor string
}

// Check verifies the bounded source selector of the predicate.
func (p ReviewPredicate) Check() error {
	if p == (ReviewPredicate{}) {
		return nil
	}
	if p.Connection.IsZero() || strings.TrimSpace(p.Resource) == "" {
		return Invalid("predicate", ReasonRequired, "select one source connection and resource")
	}
	if err := JoinInvalid(checkBody("resource", p.Resource, 500), checkBody("thread", p.Thread, 500),
		checkBody("external_id", p.ExternalID, 500), checkBody("expected_actor", p.ExpectedActor, 320)); err != nil {
		return err
	}
	switch p.Kind {
	case ReviewReply:
		if strings.TrimSpace(p.Thread) != "" && p.ExternalID == "" {
			return nil
		}
	case ReviewSourceDone:
		if strings.TrimSpace(p.ExternalID) != "" && p.Thread == "" && p.ExpectedActor == "" {
			return nil
		}
	}
	return Invalid("predicate", ReasonInvalidValue, "select a reply in one thread or the done state of one source object")
}

// ReviewCondition records when one recipient will revisit a task, separate
// from the task deadline. It can be due even without a notification plan.
type ReviewCondition struct {
	ID         ReviewConditionID
	Workspace  WorkspaceID
	Task       TaskID
	Recipient  PrincipalID
	Revision   Revision
	State      ReviewState
	ReviewAt   time.Time
	TimeZone   string
	StartedAt  time.Time
	UpdatedAt  time.Time
	Predicate  ReviewPredicate
	Reminder   ReminderID
	ResolvedBy PrincipalID
	Evidence   EvidenceRef
}

// StatusAt reports due reviews without changing their stored intent.
func (r ReviewCondition) StatusAt(now time.Time) ReviewState {
	if r.State == ReviewWaiting && !now.Before(r.ReviewAt) {
		return ReviewDue
	}
	return r.State
}

// Check validates a review's references, time and resolution state.
func (r ReviewCondition) Check() error {
	if r.ID.IsZero() || r.Workspace.IsZero() || r.Task.IsZero() || r.Recipient.IsZero() || r.Revision < 1 {
		return Invalid("review", ReasonInvalidValue, "the review needs a task, recipient and revision")
	}
	if r.ReviewAt.IsZero() || r.StartedAt.IsZero() || r.UpdatedAt.Before(r.StartedAt) {
		return Invalid("review_at", ReasonInvalidValue, "the review and observation times must be valid")
	}
	if err := CheckZoneName(r.TimeZone); err != nil {
		return Invalid("time_zone", ReasonInvalidValue, err.Error())
	}
	return JoinInvalid(r.Predicate.Check(), r.checkResolution())
}

func (r ReviewCondition) checkResolution() error {
	if (r.Evidence.Evidence.IsZero() && r.Evidence.Revision != 0) || (!r.Evidence.Evidence.IsZero() && r.Evidence.Revision < 1) {
		return Invalid("evidence", ReasonInvalidValue, "the resolution evidence needs a revision")
	}
	switch r.State {
	case ReviewWaiting:
		if r.ResolvedBy.IsZero() && r.Evidence.Evidence.IsZero() {
			return nil
		}
	case ReviewSatisfied:
		if r.ResolvedBy.IsZero() != r.Evidence.Evidence.IsZero() {
			return nil
		}
	case ReviewCanceled:
		if !r.ResolvedBy.IsZero() && r.Evidence.Evidence.IsZero() {
			return nil
		}
	case ReviewDue:
		// The stored state remains waiting while the alert or review is due.
	}
	return Invalid("state", ReasonInvalidValue, "the stored review state and resolution disagree")
}
