package application

import (
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/go-extras/errx"

	"github.com/stokaro/taskline/internal/domain"
)

// ReviewEntity is the review version a mutation recorded.
type ReviewEntity struct{ Review domain.ReviewCondition }

func (r ReviewEntity) ref() Affected {
	return Affected{Kind: KindReview, ID: r.Review.ID.String(), Revision: r.Review.Revision}
}

func (r ReviewEntity) encode() ([]byte, error) {
	return json.Marshal(reviewDataOf(r.Review), json.Deterministic(true))
}

type reviewPredicateData struct {
	Kind       domain.ReviewPredicateKind `json:"kind,omitzero"`
	Connection string                     `json:"connection_id,omitzero"`
	Resource   string                     `json:"resource,omitzero"`
	Thread     string                     `json:"thread,omitzero"`
	Object     string                     `json:"external_id,omitzero"`
	Actor      string                     `json:"expected_actor,omitzero"`
}

func reviewPredicateOf(p domain.ReviewPredicate) reviewPredicateData {
	return reviewPredicateData{p.Kind, p.Connection.String(), p.Resource, p.Thread, p.ExternalID, p.ExpectedActor}
}

type reviewData struct {
	ID        string              `json:"id"`
	Workspace string              `json:"workspace_id"`
	Task      string              `json:"task_id"`
	Recipient string              `json:"recipient_id"`
	Revision  domain.Revision     `json:"revision"`
	State     domain.ReviewState  `json:"state"`
	At        time.Time           `json:"review_at"`
	Zone      string              `json:"time_zone"`
	Started   time.Time           `json:"started_at"`
	Updated   time.Time           `json:"updated_at"`
	Predicate reviewPredicateData `json:"predicate,omitzero"`
	Reminder  string              `json:"reminder_id,omitzero"`
	Resolver  string              `json:"resolved_by,omitzero"`
	Evidence  contextEvidenceData `json:"evidence,omitzero"`
}

func reviewDataOf(r domain.ReviewCondition) reviewData {
	return reviewData{
		ID: r.ID.String(), Workspace: r.Workspace.String(), Task: r.Task.String(), Recipient: r.Recipient.String(),
		Revision: r.Revision, State: r.State, At: r.ReviewAt, Zone: r.TimeZone, Started: r.StartedAt, Updated: r.UpdatedAt,
		Predicate: reviewPredicateOf(r.Predicate), Reminder: r.Reminder.String(), Resolver: r.ResolvedBy.String(),
		Evidence: contextEvidenceData{ID: r.Evidence.Evidence.String(), Revision: r.Evidence.Revision},
	}
}

func decodeReviewEntity(b []byte) (Entity, error) {
	var data reviewData
	if err := json.Unmarshal(b, &data, json.RejectUnknownMembers(true)); err != nil {
		return nil, errx.Classify(err, domain.ErrCorruptRecord)
	}
	r, err := data.review()
	if err != nil {
		return nil, errx.Classify(err, domain.ErrCorruptRecord)
	}
	return ReviewEntity{Review: r}, nil
}

func (data reviewData) review() (domain.ReviewCondition, error) {
	id, idErr := domain.ParseReviewConditionID(data.ID)
	ws, wsErr := domain.ParseWorkspaceID(data.Workspace)
	task, taskErr := domain.ParseTaskID(data.Task)
	recipient, recipientErr := domain.ParsePrincipalID(data.Recipient)
	reminder, reminderErr := optionalReviewID(data.Reminder, domain.ParseReminderID)
	resolver, resolverErr := optionalReviewID(data.Resolver, domain.ParsePrincipalID)
	evidence, evidenceErr := optionalReviewID(data.Evidence.ID, domain.ParseEvidenceID)
	connection, connectionErr := optionalReviewID(data.Predicate.Connection, domain.ParseSourceConnectionID)
	if err := errors.Join(idErr, wsErr, taskErr, recipientErr, reminderErr, resolverErr, evidenceErr, connectionErr); err != nil {
		return domain.ReviewCondition{}, err
	}
	r := domain.ReviewCondition{
		ID: id, Workspace: ws, Task: task, Recipient: recipient, Revision: data.Revision, State: data.State,
		ReviewAt: data.At, TimeZone: data.Zone, StartedAt: data.Started, UpdatedAt: data.Updated,
		Reminder: reminder, ResolvedBy: resolver, Evidence: domain.EvidenceRef{Evidence: evidence, Revision: data.Evidence.Revision},
		Predicate: domain.ReviewPredicate{
			Kind: data.Predicate.Kind, Connection: connection, Resource: data.Predicate.Resource,
			Thread: data.Predicate.Thread, ExternalID: data.Predicate.Object, ExpectedActor: data.Predicate.Actor,
		},
	}
	return r, r.Check()
}

func optionalReviewID[T any](raw string, parse func(string) (domain.ID[T], error)) (domain.ID[T], error) {
	if raw == "" {
		return domain.ID[T]{}, nil
	}
	return parse(raw)
}
