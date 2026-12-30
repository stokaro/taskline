package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tool names for facts and decisions.
const (
	ToolContextItemsGet    = "context_items_get"
	ToolContextItemsList   = "context_items_list"
	ToolContextItemsRecord = "context_items_record"
)

const memberContextStatement = "statement"

func contextItemTools() []tool {
	return []tool{
		{attentionGetTool(), []string{ipc.MethodAttentionGet}, runAttentionGet},
		{attentionSetTool(), []string{ipc.MethodAttentionSet}, runAttentionSet},
		{contextChangesTool(), []string{ipc.MethodContextChanges}, runContextChanges},
		{contextFeedbackTool(), []string{ipc.MethodContextFeedback}, runContextFeedback},
		{contextMarkSeenTool(), []string{ipc.MethodContextMarkSeen}, runContextMarkSeen},
		{contextItemGetTool(), []string{ipc.MethodContextItemsGet}, runContextItemGet},
		{contextItemsListTool(), []string{ipc.MethodContextItemsList}, runContextItemsList},
		{contextItemRecordTool(), []string{ipc.MethodContextItemsRecord}, runContextItemRecord},
	}
}

func contextEvidenceRefSchema() schema {
	return object(schema{memberEvidence: uuidString(), memberRevision: integer(1)}, memberEvidence, memberRevision)
}

func contextStatementSchema() schema {
	return closed(schema{
		memberKind: enum(ipc.ContextItemKind("").Enum()), memberState: enum(ipc.ContextItemState("").Enum()),
		"text": text(1000).with("minLength", 1), "reason": text(500),
		"effective_from": timestamp(), "effective_until": timestamp(),
		"keep_field": enum([]string{"deadline", "assignee", "status"}), "task_revision": integer(1),
		memberEvidenceObject: array(contextEvidenceRefSchema()).with("maxItems", domain.MaxContextEvidence),
	}, memberKind, memberState, "text")
}

func contextItemSchema() schema {
	return object(schema{
		"id": uuidString(), memberTask: uuidString(), memberGroup: uuidString(), memberRevision: integer(1),
		memberContextStatement: contextStatementSchema(), "observed_at": timestamp(), "recorded_at": timestamp(), "recorded_by": uuidString(),
	}, "id", memberRevision, memberContextStatement, "observed_at", "recorded_at", "recorded_by")
}

func contextItemViewSchema() schema {
	return object(schema{
		"item": contextItemSchema(), "verification": enum(ipc.ContextVerification("").Enum()), "verified_at": timestamp(),
		"outside_window": enum([]string{"future", "expired"}),
	}, "item", "verification")
}

func contextItemGetTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolContextItemsGet, Title: "Read a fact or decision",
		Description:  "Reads the current or specified historical version and its present verification.",
		InputSchema:  inputOf("context item", schema{"id": uuidString(), memberRevision: integerArg(1)}, "id"),
		OutputSchema: contextItemViewSchema(),
		Annotations:  &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func contextItemsListTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolContextItemsList, Title: "List facts and decisions",
		Description: "Lists current versions in one workspace, task or group, or the items that cite one evidence object.",
		InputSchema: inputOf("context item", schema{
			memberTask: uuidString(), memberGroup: uuidString(), memberEvidence: uuidString(), memberAfter: uuidString(),
			memberLimit: integerArg(1).with("maximum", ipc.MaxContextItemPage),
		}),
		OutputSchema: object(schema{
			"items": array(contextItemViewSchema()).with("maxItems", ipc.MaxContextItemPage), memberMore: typed("boolean"),
		}, "items", "more"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func contextItemRecordTool() *mcpsdk.Tool {
	return &mcpsdk.Tool{
		Name: ToolContextItemsRecord, Title: "Record a reviewed fact or decision",
		Description: "Creates an immutable fact or decision version. Revising an item requires its ID, current revision " +
			"and original target. To retain a task field, cite one observed revision in a current decision with keep_field and task_revision.",
		InputSchema: inputOf("context item", schema{
			"id": uuidString(), memberTask: uuidString(), memberGroup: uuidString(), memberRevisionX: integerArg(1),
			memberContextStatement: contextStatementSchema(), "observed_at": timestamp(), memberKey: idempotencyArg(),
		}, memberContextStatement),
		OutputSchema: mutationOf(schema{"context_item": contextItemSchema()}),
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func runContextItemGet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.GetContextItemParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	p.WorkspaceID, p.ID = b.workspaceOr(p.WorkspaceID), uuidArg(p.ID)
	var out ipc.ContextItemView
	err := b.call(ctx, ipc.MethodContextItemsGet, p, &out)
	return out, err
}

func runContextItemsList(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.ListContextItemsParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	p.WorkspaceID, p.TaskID, p.GroupID = b.workspaceOr(p.WorkspaceID), uuidArg(p.TaskID), uuidArg(p.GroupID)
	p.EvidenceID, p.AfterID = uuidArg(p.EvidenceID), uuidArg(p.AfterID)
	var out ipc.ListContextItemsResult
	err := b.call(ctx, ipc.MethodContextItemsList, p, &out)
	return out, err
}

func runContextItemRecord(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.RecordContextItemParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.IdempotencyKey, p.ID = b.workspaceOr(p.WorkspaceID), key, uuidArg(p.ID)
	p.TaskID, p.GroupID = uuidArg(p.TaskID), uuidArg(p.GroupID)
	for i := range p.Statement.Evidence {
		p.Statement.Evidence[i].EvidenceID = uuidArg(p.Statement.Evidence[i].EvidenceID)
	}
	return b.mutate(ctx, ipc.MethodContextItemsRecord, key, p)
}
