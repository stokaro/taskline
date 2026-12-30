package ipc

import (
	"time"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

// Methods for explicitly reviewing the changes in one context.
const (
	MethodContextChanges  = "context.changes"
	MethodContextFeedback = "context.feedback"
	MethodContextMarkSeen = "context.mark_seen"
)

// ContextChangesParams selects the next unseen changes of one task or group.
type ContextChangesParams struct {
	Held        bool   `json:"held,omitzero"`
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID     string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	After       int64  `json:"after,omitzero" jsonschema:"minimum=1"`
	Limit       int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=20"`
}

// ContextChange identifies one interpretation change or a new source revision.
type ContextChange struct {
	Feedback       string              `json:"feedback,omitzero"`
	FeedbackReason string              `json:"feedback_reason,omitzero" jsonschema:"maxLength=200"`
	DeferredUntil  time.Time           `json:"deferred_until,omitzero"`
	ID             int64               `json:"change_id" jsonschema:"minimum=1"`
	ChangedAt      time.Time           `json:"changed_at"`
	Statement      ContextItemView     `json:"statement"`
	Source         *ContextEvidenceRef `json:"source,omitzero"`
	SourceURL      string              `json:"source_url,omitzero" jsonschema:"format=uri"`
}

// ContextChangesResult is one page of unseen changes.
type ContextChangesResult struct {
	Gaps               []application.ContextGap `json:"gaps,omitzero" jsonschema:"maxItems=6"`
	Changes            []ContextChange          `json:"changes" jsonschema:"maxItems=20"`
	More               bool                     `json:"more"`
	CoverageIncomplete bool                     `json:"coverage_incomplete"`
}

// MarkContextSeenParams acknowledges exactly the exposed changes named.
type MarkContextSeenParams struct {
	WorkspaceID    string  `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string  `json:"idempotency_key" jsonschema:"format=uuid"`
	TaskID         string  `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID        string  `json:"group_id,omitzero" jsonschema:"format=uuid"`
	ChangeIDs      []int64 `json:"change_ids" jsonschema:"minItems=1,maxItems=20,uniqueItems=true"`
}

// ContextSeen reports the requested IDs and the number newly acknowledged.
type ContextSeen struct {
	Kind      ContextKind `json:"kind"`
	TargetID  string      `json:"target_id" jsonschema:"format=uuid"`
	ChangeIDs []int64     `json:"change_ids" jsonschema:"minItems=1,maxItems=20,uniqueItems=true"`
	Marked    int         `json:"marked" jsonschema:"minimum=0,maximum=20"`
}

// ContextFeedbackParams records a queue decision without acknowledgement.
type ContextFeedbackParams struct {
	MarkContextSeenParams
	Action       string `json:"action"`
	DeferSeconds int64  `json:"defer_seconds,omitzero" jsonschema:"minimum=1,maximum=2592000"`
	Reason       string `json:"reason,omitzero" jsonschema:"maxLength=200"`
}

// Per-principal attention policy methods.
const (
	MethodAttentionGet = "attention.get"
	MethodAttentionSet = "attention.set"
)

// GetAttentionParams selects the latest or a historical preference.
type GetAttentionParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	application.AttentionScope
	Revision domain.Revision `json:"revision,omitzero" jsonschema:"minimum=1"`
}

// GetAttentionResult omits the rule when none has been saved.
type GetAttentionResult struct {
	Configured bool                       `json:"configured"`
	Attention  *application.AttentionRule `json:"attention,omitzero"`
}

// SetAttentionParams applies a revision-checked edit.
type SetAttentionParams struct {
	WorkspaceID    string `json:"workspace_id" jsonschema:"format=uuid"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"format=uuid"`
	application.AttentionEdit
}
