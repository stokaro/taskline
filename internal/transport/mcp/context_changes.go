package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/application"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// Tools for reading and explicitly acknowledging one context's changes.
const (
	ToolContextChanges  = "context_changes"
	ToolContextFeedback = "context_feedback"
	ToolContextMarkSeen = "context_mark_seen"
)

const memberContextChangeIDs = "change_ids"

func contextChangesTool() *mcpsdk.Tool {
	input := targetArgs()
	input["held"] = described(typed("boolean"), "Show only deferred and suppressed changes.")
	input["after"] = described(integerArg(1), "Continue after the last change ID from the previous page.")
	input[memberLimit] = integerArg(1).with("maximum", application.MaxContextChanges)
	row := object(schema{
		"change_id": integer(1), "changed_at": timestamp(), memberContextStatement: contextItemViewSchema(),
		"source": contextEvidenceRefSchema(), "source_url": str().with("format", "uri"),
		"feedback": enum([]string{"defer", "suppress", "restore"}), "feedback_reason": str().with("maxLength", 200),
		"deferred_until": timestamp(),
	}, "change_id", "changed_at", memberContextStatement)
	return &mcpsdk.Tool{
		Name: ToolContextChanges, Title: "Read unseen context changes",
		Description: "Lists unseen factual and decision changes. Use context_mark_seen only for changes reviewed. " + targetRule,
		InputSchema: inputOf("context", input),
		OutputSchema: object(schema{
			"changes": array(row).with("maxItems", application.MaxContextChanges), memberMore: typed("boolean"),
			"coverage_incomplete": typed("boolean"), "gaps": contextGapsSchema(),
		}, "changes", memberMore, "coverage_incomplete"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func contextMarkSeenTool() *mcpsdk.Tool {
	input := targetArgs()
	ids := array(integerArg(1)).with("minItems", 1).with("maxItems", application.MaxContextChanges).with("uniqueItems", true)
	input[memberContextChangeIDs], input[memberKey] = ids, idempotencyArg()
	result := object(schema{
		memberKind: enum(ipc.ContextKind("").Enum()), "target_id": uuidString(), memberContextChangeIDs: ids,
		"marked": integer(0).with("maximum", application.MaxContextChanges),
	}, memberKind, "target_id", memberContextChangeIDs, "marked")
	return &mcpsdk.Tool{
		Name: ToolContextMarkSeen, Title: "Mark reviewed context changes as seen",
		Description:  "Acknowledges only the listed, previously exposed change IDs. " + targetRule,
		InputSchema:  inputOf("context", input, memberContextChangeIDs),
		OutputSchema: mutationOf(schema{"context_seen": result}),
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func runContextChanges(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.ContextChangesParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	p.WorkspaceID, p.TaskID, p.GroupID = b.workspaceOr(p.WorkspaceID), uuidArg(p.TaskID), uuidArg(p.GroupID)
	var out ipc.ContextChangesResult
	err := b.call(ctx, ipc.MethodContextChanges, p, &out)
	return out, err
}

func runContextMarkSeen(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.MarkContextSeenParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.IdempotencyKey = b.workspaceOr(p.WorkspaceID), key
	p.TaskID, p.GroupID = uuidArg(p.TaskID), uuidArg(p.GroupID)
	return b.mutate(ctx, ipc.MethodContextMarkSeen, key, p)
}

func contextFeedbackTool() *mcpsdk.Tool {
	input := targetArgs()
	ids := array(integerArg(1)).with("minItems", 1).with("maxItems", application.MaxContextChanges).with("uniqueItems", true)
	input[memberContextChangeIDs], input[memberKey] = ids, idempotencyArg()
	input["action"] = enum([]string{"defer", "suppress", "restore"})
	input["defer_seconds"] = integerArg(1).with("maximum", 2592000)
	input["reason"] = str().with("maxLength", 200)
	return &mcpsdk.Tool{
		Name: ToolContextFeedback, Title: "Manage the context review queue",
		Description:  "Defer by defer_seconds, suppress or restore previously exposed changes without marking them seen. " + targetRule,
		InputSchema:  inputOf("context", input, memberContextChangeIDs, "action"),
		OutputSchema: contextMarkSeenTool().OutputSchema,
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func runContextFeedback(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.ContextFeedbackParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.IdempotencyKey = b.workspaceOr(p.WorkspaceID), key
	p.TaskID, p.GroupID = uuidArg(p.TaskID), uuidArg(p.GroupID)
	return b.mutate(ctx, ipc.MethodContextFeedback, key, p)
}
