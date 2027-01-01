package ipc

import (
	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/domain"
)

const (
	// MethodCollectItems lists the current checklist without calling a model.
	MethodCollectItems = "collect_items.list"
	// MethodTasksAssist requests bounded assistance on an already saved task.
	MethodTasksAssist = "tasks.assist"
	// MethodAssistanceGet lists the destination's exclusions and current inventory.
	MethodAssistanceGet = "assistance.get"
	// MethodAssistanceSet replaces the destination's exclusions.
	MethodAssistanceSet = "assistance.set"
)

// AssistanceParams identifies Inbox or a particular group.
type AssistanceParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	GroupID     string `json:"group_id,omitzero" jsonschema:"format=uuid"`
}

// SetAssistanceParams requires the exact policy revision, zero for the first edit.
type SetAssistanceParams struct {
	AssistanceParams
	IdempotencyKey string          `json:"idempotency_key" jsonschema:"format=uuid"`
	Expected       domain.Revision `json:"expected_revision" jsonschema:"minimum=0"`
	Excluded       []string        `json:"excluded" jsonschema:"maxItems=1024,uniqueItems=true"`
}

// CollectItemsParams identifies a saved note.
type CollectItemsParams struct {
	WorkspaceID string `json:"workspace_id" jsonschema:"format=uuid"`
	TaskID      string `json:"task_id" jsonschema:"format=uuid"`
}

// AssistParams requests remind or gather. Older native preferences can
// only narrow the current access policy.
type AssistParams struct {
	CollectItemsParams
	Mode           string   `json:"mode"`
	ExcludeSources []string `json:"exclude_sources,omitzero"`
}

// AssistResult describes the current checklist and the limits of coverage.
type AssistResult struct {
	Guide      application.CollectionGuide `json:"guide"`
	Scopes     []application.AssistScope   `json:"scopes"`
	Requested  int                         `json:"requested"`
	Incomplete bool                        `json:"incomplete"`
}
