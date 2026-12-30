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
	input["held"] = described(typed("boolean"), "Show only deferred, digest-only and suppressed changes.")
	input["after"] = described(integerArg(1), "Continue after the last change ID from the previous page.")
	input[memberLimit] = integerArg(1).with("maximum", application.MaxContextChanges)
	row := object(schema{
		"change_id": integer(1), "changed_at": timestamp(), memberContextStatement: contextItemViewSchema(),
		sourceSubject: contextEvidenceRefSchema(), "source_url": str().with("format", "uri"),
		"feedback": enum([]string{"defer", suppressChange, "restore", "digest"}), "feedback_reason": str().with("maxLength", 200),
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
	input["action"] = enum([]string{"defer", suppressChange, "restore"})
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

// Tools for the caller's own attention preferences.
const (
	sourceSubject        = "source"
	taskSubject          = "task"
	suppressChange       = "suppress"
	reviewQueue          = "review"
	ToolAttentionGet     = "attention_get"
	ToolAttentionSet     = "attention_set"
	memberSubject        = "subject_id"
	memberTreatment      = "treatment"
	memberAttentionScope = "scope"
)

func attentionArgs() schema {
	return schema{memberAttentionScope: enum([]string{taskSubject, "group", sourceSubject}), memberSubject: uuidString()}
}

func attentionTreatments() schema { return enum([]string{"surface", "digest", suppressChange}) }

func attentionReply() schema {
	props := attentionArgs()
	props["revision"], props[memberTreatment], props["reason"] = integer(1), attentionTreatments(), text(200)
	props["recorded_at"], props["until"] = timestamp(), timestamp()
	return schema{"attention": object(props, memberAttentionScope, memberSubject, "revision", memberTreatment, "recorded_at")}
}

func attentionGetTool() *mcpsdk.Tool {
	reply := attentionReply()
	reply["configured"] = typed("boolean")
	props := attentionArgs()
	props["revision"] = integerArg(1)
	return &mcpsdk.Tool{
		Name: ToolAttentionGet, Title: "Read a review preference",
		Description: "Read your current preference for one topic or source, or a previous revision. An absent preference uses defaults.",
		InputSchema: inputOf("preference", props, memberAttentionScope, memberSubject), OutputSchema: object(reply, "configured"),
		Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}
}

func attentionSetTool() *mcpsdk.Tool {
	props := attentionArgs()
	props["expected_revision"], props["restore_revision"], props[memberKey] = integerArg(0), integerArg(1), idempotencyArg()
	props[memberTreatment], props["reason"], props["until"] = attentionTreatments(), text(200), timestamp()
	return &mcpsdk.Tool{
		Name: ToolAttentionSet, Title: "Change a review preference",
		Description:  "Set a personal rule for routine updates. Use expected_revision 0 to create. To undo, provide only restore_revision.",
		InputSchema:  inputOf("preference", props, memberAttentionScope, memberSubject, "expected_revision"),
		OutputSchema: mutationOf(attentionReply()),
		Annotations:  &mcpsdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}
}

func runAttentionGet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.GetAttentionParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	p.WorkspaceID, p.ID = b.workspaceOr(p.WorkspaceID), uuidArg(p.ID)
	var out ipc.GetAttentionResult
	err := b.call(ctx, ipc.MethodAttentionGet, p, &out)
	return out, err
}

func runAttentionSet(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
	var p ipc.SetAttentionParams
	if err := decode(args, &p); err != nil {
		return nil, err
	}
	key, err := b.keyOr(p.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	p.WorkspaceID, p.ID, p.IdempotencyKey = b.workspaceOr(p.WorkspaceID), uuidArg(p.ID), key
	return b.mutate(ctx, ipc.MethodAttentionSet, key, p)
}
