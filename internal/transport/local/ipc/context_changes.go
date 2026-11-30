package ipc

import "time"

// Methods for explicitly reviewing the changes in one context.
const (
	MethodContextChanges  = "context.changes"
	MethodContextMarkSeen = "context.mark_seen"
)

// ContextChangesParams selects the next unseen changes of one task or group.
type ContextChangesParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id,omitzero" jsonschema:"format=uuid"`
	GroupID     string `json:"group_id,omitzero" jsonschema:"format=uuid"`
	After       int64  `json:"after,omitzero" jsonschema:"minimum=1"`
	Limit       int    `json:"limit,omitzero" jsonschema:"minimum=1,maximum=20"`
}

// ContextChange identifies one immutable interpretation exposed to the caller.
type ContextChange struct {
	ID        int64           `json:"change_id" jsonschema:"minimum=1"`
	ChangedAt time.Time       `json:"changed_at"`
	Statement ContextItemView `json:"statement"`
}

// ContextChangesResult is one page of unseen changes.
type ContextChangesResult struct {
	Changes []ContextChange `json:"changes" jsonschema:"maxItems=20"`
	More    bool            `json:"more"`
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
