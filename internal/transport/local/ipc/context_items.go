package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Methods for reading and recording facts and decisions.
const (
	MethodContextItemsGet    = "context_items.get"
	MethodContextItemsList   = "context_items.list"
	MethodContextItemsRecord = "context_items.record"
)

// MaxContextItemPage is the maximum number of context items in an answer.
const MaxContextItemPage = application.MaxContextItems

// ContextItemKind is a fact or a decision.
type ContextItemKind string

// Enum lists the kinds for the protocol schema.
func (ContextItemKind) Enum() []string {
	return names([]domain.ContextItemKind{domain.ContextFact, domain.ContextDecision})
}

// ContextItemState is the reviewed interpretation of a statement.
type ContextItemState string

// Enum lists the interpretation states for the protocol schema.
func (ContextItemState) Enum() []string {
	return names([]domain.ContextItemState{
		domain.ContextProposed, domain.ContextCurrent, domain.ContextDisputed, domain.ContextSuperseded, domain.ContextRetracted,
	})
}

// ContextVerification describes current support for a statement.
type ContextVerification string

// Enum lists the verification states for the protocol schema.
func (ContextVerification) Enum() []string {
	return names([]application.ContextVerification{
		application.ContextVerified, application.ContextVerificationDue, application.ContextVerificationUnknown,
	})
}

// ContextEvidenceRef pins an immutable material source revision.
type ContextEvidenceRef struct {
	EvidenceID string `json:"evidence_id" jsonschema:"format=uuid"`
	Revision   int64  `json:"revision" jsonschema:"minimum=1"`
}

// ContextStatement contains an interpretation and its evidence and validity.
type ContextStatement struct {
	KeepField      string               `json:"keep_field,omitzero"`
	TaskRevision   int64                `json:"task_revision,omitzero" jsonschema:"minimum=1"`
	Kind           ContextItemKind      `json:"kind"`
	State          ContextItemState     `json:"state"`
	Text           string               `json:"text" jsonschema:"minLength=1,maxLength=1000"`
	Reason         string               `json:"reason,omitzero" jsonschema:"maxLength=500"`
	EffectiveFrom  time.Time            `json:"effective_from,omitzero"`
	EffectiveUntil time.Time            `json:"effective_until,omitzero"`
	Evidence       []ContextEvidenceRef `json:"evidence,omitzero" jsonschema:"maxItems=12"`
}

// ContextItem is one immutable version of a fact or decision.
type ContextItem struct {
	ID         string           `json:"id" jsonschema:"format=uuid"`
	TaskID     string           `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID    string           `json:"group_id,omitzero" jsonschema:"format=uuid"`
	Revision   int64            `json:"revision" jsonschema:"minimum=1"`
	Statement  ContextStatement `json:"statement"`
	ObservedAt time.Time        `json:"observed_at"`
	RecordedAt time.Time        `json:"recorded_at"`
	RecordedBy string           `json:"recorded_by" jsonschema:"format=uuid"`
}

// ContextItemOf renders a stored item version.
func ContextItemOf(i domain.ContextItem) ContextItem {
	s := &i.Statement
	var refs []ContextEvidenceRef
	for _, ref := range s.Evidence {
		refs = append(refs, ContextEvidenceRef{EvidenceID: ref.Evidence.String(), Revision: int64(ref.Revision)})
	}
	return ContextItem{
		ID: i.ID.String(), TaskID: i.Target.Task().String(), GroupID: i.Target.Group().String(), Revision: int64(i.Revision),
		ObservedAt: i.ObservedAt, RecordedAt: i.RecordedAt, RecordedBy: i.RecordedBy.String(),
		Statement: ContextStatement{
			KeepField: s.KeepField, TaskRevision: int64(s.TaskRevision),
			Kind: ContextItemKind(s.Kind), State: ContextItemState(s.State), Text: s.Text, Reason: s.Reason,
			EffectiveFrom: s.EffectiveFrom, EffectiveUntil: s.EffectiveUntil,
			Evidence: refs,
		},
	}
}

// ContextItemView reports a version with its present verification.
type ContextItemView struct {
	Item          ContextItem         `json:"item"`
	Verification  ContextVerification `json:"verification"`
	OutsideWindow string              `json:"outside_window,omitzero"`
	VerifiedAt    time.Time           `json:"verified_at,omitzero"`
}

// ContextItemViewOf renders an item and verification for the client.
func ContextItemViewOf(v application.ContextItemView) ContextItemView {
	return ContextItemView{
		Item: ContextItemOf(v.Item), Verification: ContextVerification(v.Verification),
		VerifiedAt: v.VerifiedAt, OutsideWindow: v.OutsideWindow,
	}
}

// GetContextItemParams selects the current or a particular version.
type GetContextItemParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	ID          string `json:"id" jsonschema:"format=uuid"`
	Revision    int64  `json:"revision,omitzero" jsonschema:"minimum=1"`
}

// ListContextItemsParams selects a page within one target or evidence scope.
type ListContextItemsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID     string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	EvidenceID  string `json:"evidence_id,omitzero" jsonschema:"format=uuid"`
	AfterID     string `json:"after_id,omitzero" jsonschema:"format=uuid"`
	Limit       int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=20"`
}

// ListContextItemsResult reports one bounded page of item heads.
type ListContextItemsResult struct {
	Items []ContextItemView `json:"items" jsonschema:"maxItems=20"`
	More  bool              `json:"more"`
}

// RecordContextItemParams creates an item or appends a reviewed version.
type RecordContextItemParams struct {
	WorkspaceID      string           `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey   string           `json:"idempotency_key" jsonschema:"format=uuid"`
	ID               string           `json:"id,omitzero" jsonschema:"format=uuid"`
	TaskID           string           `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID          string           `json:"group_id,omitzero" jsonschema:"format=uuid"`
	ExpectedRevision int64            `json:"expected_revision,omitzero" jsonschema:"minimum=1"`
	Statement        ContextStatement `json:"statement"`
	ObservedAt       time.Time        `json:"observed_at,omitzero"`
}
